package orchestrator

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain lets the test binary act as the program that a test runs, so the
// tests need no program of the OS.
func TestMain(m *testing.M) {
	switch os.Getenv("ORCHESTRATOR_HELPER") {
	case "":
		os.Exit(m.Run())
	case "env":
		_, _ = io.WriteString(os.Stdout, os.Getenv("ORCHESTRATOR_VALUE")+"|"+os.Getenv("ORCHESTRATOR_KEPT"))
	case "fail":
		_, _ = io.WriteString(os.Stdout, "partial")
		_, _ = io.WriteString(os.Stderr, "it broke\n")
		os.Exit(7)
	case "echo":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "hang":
		time.Sleep(time.Hour)
	case "flood":
		_, _ = io.WriteString(os.Stdout, strings.Repeat("x", outputLimit+1024))
	}
	os.Exit(0)
}

func helper(mode string, env ...string) Command {
	return Command{Path: os.Args[0], Env: append([]string{"ORCHESTRATOR_HELPER=" + mode}, env...)}
}

// The setup of a tool puts the user link folder first on PATH. A pair in
// Env must replace the inherited value and keep every other variable.
func TestRunReplacesAnInheritedVariableAndKeepsTheRest(t *testing.T) {
	t.Setenv("ORCHESTRATOR_VALUE", "inherited")
	t.Setenv("ORCHESTRATOR_KEPT", "kept")

	res, err := Exec{}.Run(context.Background(), helper("env", "ORCHESTRATOR_VALUE=replaced"))

	require.NoError(t, err)
	assert.Equal(t, "replaced|kept", string(res.Stdout))
}

// A caller reads the output of a tool that exits 1 to report its checks,
// so a failed exit keeps the output and names the code.
func TestRunReportsTheExitCodeAndKeepsTheOutput(t *testing.T) {
	res, err := Exec{}.Run(context.Background(), helper("fail"))

	var exitErr *ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 7, exitErr.ExitCode)
	assert.Equal(t, "it broke", exitErr.Stderr)
	assert.Equal(t, "partial", string(res.Stdout))
}

// crontab reads the new table from its input.
func TestRunPassesStdin(t *testing.T) {
	c := helper("echo")
	c.Stdin = []byte("line\n")

	res, err := Exec{}.Run(context.Background(), c)

	require.NoError(t, err)
	assert.Equal(t, "line\n", string(res.Stdout))
}

// A tool that writes without end must not fill the memory of the CLI.
func TestRunKeepsAtMostTheOutputLimit(t *testing.T) {
	res, err := Exec{}.Run(context.Background(), helper("flood"))

	require.NoError(t, err)
	assert.Equal(t, outputLimit, len(res.Stdout))
	assert.True(t, res.Truncated, "a caller that writes the output back must see that its end is missing")

	res, err = Exec{}.Run(context.Background(), helper("echo"))
	require.NoError(t, err)
	assert.False(t, res.Truncated)
}

// An undo runs under the lock of the tool cache. A tool that hangs must
// not hold the lock for ever.
func TestRunStopsACommandAfterTheTimeout(t *testing.T) {
	start := time.Now()

	_, err := Exec{Timeout: 200 * time.Millisecond}.Run(context.Background(), helper("hang"))

	require.ErrorIs(t, err, context.DeadlineExceeded)
	var exitErr *ExitError
	assert.False(t, errors.As(err, &exitErr))
	assert.Less(t, time.Since(start), 10*time.Second)
}

// A scheduler program can be missing, for example crontab on a minimal
// Linux. The caller tells that case from a failure.
func TestRunReportsAMissingProgram(t *testing.T) {
	_, err := Exec{}.Run(context.Background(), Command{Path: "safedep-no-such-program"})

	var exitErr *ExitError
	assert.False(t, errors.As(err, &exitErr))
	assert.ErrorIs(t, err, exec.ErrNotFound)
}
