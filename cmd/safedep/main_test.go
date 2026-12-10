package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"

	errorv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/error/v1"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
)

func TestNormalizeRunError(t *testing.T) {
	t.Run("maps grpc unauthenticated to common login hint", func(t *testing.T) {
		err := status.Error(codes.Unauthenticated, "unexpected HTTP status code received from server: 401 (Unauthorized)")

		got := normalizeRunError(err)

		usefulErr, ok := usefulerror.AsUsefulError(got)
		require.True(t, ok)
		assert.Equal(t, usefulerror.ErrAuthenticationFailed, usefulErr.Code())
		assert.Equal(t, "Authentication required", usefulErr.HumanError())
		assert.Equal(t, "Run `safedep auth login` and retry.", usefulErr.Help())
		assert.Equal(t, codes.Unauthenticated, status.Code(got))
	})

	t.Run("preserves a typed grpc reason for the dry renderer", func(t *testing.T) {
		err := fmt.Errorf(
			"project scan create: %w",
			usefulerror.NewStatus(codes.FailedPrecondition, "service execution failed").
				WithReason(errorv1.ErrorReason_ERROR_REASON_PROJECT_NOT_SCANNABLE).
				Err(),
		)

		got := normalizeRunError(err)

		assert.Equal(t, err, got)
		assert.Equal(t, codes.FailedPrecondition, status.Code(got))
		reason, ok := usefulerror.ReasonOf(got)
		require.True(t, ok)
		assert.Equal(t, errorv1.ErrorReason_ERROR_REASON_PROJECT_NOT_SCANNABLE, reason)
	})

	t.Run("preserves a generic grpc error for the dry renderer", func(t *testing.T) {
		err := status.Error(codes.ResourceExhausted, "nested internal quota response")

		got := normalizeRunError(err)

		assert.Equal(t, err, got)
		assert.Equal(t, codes.ResourceExhausted, status.Code(got))
	})

	t.Run("preserves a package scan entitlement error for the dry renderer", func(t *testing.T) {
		rpcStatus, err := status.New(codes.ResourceExhausted, "service execution failed").WithDetails(
			&errdetails.ErrorInfo{
				Reason: usefulerror.ErrAppQuotaExceeded,
				Domain: usefulerror.DefaultErrorDomain,
				Metadata: map[string]string{
					"reason": usefulerror.ErrAppQuotaReasonFeatureNotAvailable,
				},
			},
		)
		require.NoError(t, err)

		err = fmt.Errorf(
			"package scan: submit: %w",
			rpcStatus.Err(),
		)

		got := normalizeRunError(err)

		assert.Equal(t, err, got)
		assert.Equal(t, codes.ResourceExhausted, status.Code(got))
	})

	t.Run("preserves a useful error reference URL for the dry renderer", func(t *testing.T) {
		err := usefulerror.NewUsefulError().
			WithHumanError("Project not scannable").
			WithCode("bad_request").
			WithHelp("Refresh the project source and retry.").
			WithReferenceURL("https://docs.safedep.io/errors/project-not-scannable")

		got := normalizeRunError(err)

		assert.Equal(t, err, got)
	})

	t.Run("keeps non grpc errors unchanged", func(t *testing.T) {
		err := errors.New("plain error")

		got := normalizeRunError(err)

		assert.Equal(t, err, got)
	})
}

// The install script reads exit code 3 as a refusal that changed nothing.
// The exit code of an editor that `policy edit` runs must not become the code of the CLI.
func TestExitCodeKeepsTheCodeOfARefusal(t *testing.T) {
	managed := &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"}
	untrusted := &cloudmode.UntrustedManagedSourceError{Err: errors.New("/etc/safedep/cloud.yml: owned by uid 1000")}
	refusal := &toolowner.ExistingInstallError{Copies: []toolowner.Copy{{Tool: "pmg", Path: "/usr/local/bin/pmg"}}}
	ownedByOther := &toolowner.OwnedByOtherError{Tool: "pmg", Copies: []toolowner.Copy{{Tool: "pmg", Path: "/usr/local/bin/pmg"}}}
	_, platformErr := toolrelease.Platform("plan9", "amd64")
	require.Error(t, platformErr)
	unknownTool := toolrelease.CheckTool("gryph")
	editor := exec.Command(os.Args[0], "-test.run=^TestHelperEditorExits3$") //nolint:gosec // the test binary runs itself as an editor that exits 3
	editor.Env = append(os.Environ(), "SAFEDEP_TEST_EDITOR_EXIT=1")
	editorErr := editor.Run()
	var exitErr *exec.ExitError
	require.ErrorAs(t, editorErr, &exitErr)
	require.Equal(t, 3, exitErr.ExitCode())

	tests := []struct {
		name string
		err  error
		want int
	}{
		{"managed endpoint refusal", managed, toolowner.ExitCodeRefused},
		{"wrapped managed endpoint refusal", fmt.Errorf("setup install: %w", managed), toolowner.ExitCodeRefused},
		{"untrusted managed source refusal", untrusted, toolowner.ExitCodeRefused},
		{"wrapped untrusted managed source refusal", fmt.Errorf("tool install: %w", untrusted), toolowner.ExitCodeRefused},
		{"owner refusal", refusal, toolowner.ExitCodeRefused},
		{"wrapped owner refusal", fmt.Errorf("tool install: %w", refusal), toolowner.ExitCodeRefused},
		{"release refusal", unknownTool, toolowner.ExitCodeRefused},
		{"wrapped refusal of a tool of another owner", fmt.Errorf("tool uninstall: %w", ownedByOther), toolowner.ExitCodeRefused},
		{"editor that exits 3", fmt.Errorf("policy edit: %w", editorErr), 1},
		{"platform failure", platformErr, 1},
		{"other error", errors.New("boom"), 1},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, exitCode(tc.err), tc.name)
	}
}

// TestHelperEditorExits3 is the editor process of the test above.
func TestHelperEditorExits3(t *testing.T) {
	if os.Getenv("SAFEDEP_TEST_EDITOR_EXIT") != "1" {
		t.Skip("runs only as the editor process of TestExitCodeKeepsTheCodeOfARefusal")
	}
	os.Exit(3)
}
