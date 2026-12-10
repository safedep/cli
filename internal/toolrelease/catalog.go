// Package toolrelease fetches and verifies SafeDep tool releases. It trusts
// only the identity pins of the catalog, so a manifest cannot name a new signer.
package toolrelease

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/verifier"
)

// ErrUnknownTool is returned for a tool that the catalog does not name.
var ErrUnknownTool = errors.New("toolrelease: unknown tool")

// The catalog must hold each pin of products.yaml in safedep/packages. A
// change of a pin there needs a CLI release.
var catalog = map[string][]verifier.Pin{
	"safedep": {mustPin("safedep/cli", "1156040193", ".github/workflows/goreleaser.yml", "refs/tags/v*")},
	"pmg":     {mustPin("safedep/pmg", "951643407", ".github/workflows/goreleaser.yml", "refs/tags/v*")},
	// release.yml accepts only v2 tags, so a tag of vet v1 never matches it.
	"vet": {
		mustPin("safedep/vet", "583528771", ".github/workflows/release.yml", "refs/tags/v2.*"),
		mustPin("safedep/vet", "583528771", ".github/workflows/release-edge.yml", "refs/heads/v2"),
	},
}

func mustPin(repository, repositoryID, workflow, ref string) verifier.Pin {
	p, err := verifier.ParsePin(repository, repositoryID, workflow, ref)
	if err != nil {
		panic(fmt.Sprintf("toolrelease: catalog pin of %s: %v", repository, err))
	}
	return p
}

// Tools returns the names of the tools that the CLI installs, sorted.
func Tools() []string {
	names := make([]string, 0, len(catalog))
	for name := range catalog {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// CheckTool returns ErrUnknownTool for a tool that the catalog does not name.
func CheckTool(tool string) error {
	if _, ok := catalog[tool]; !ok {
		return refusal(fmt.Errorf("%w %q: the CLI installs %v", ErrUnknownTool, tool, Tools()))
	}
	return nil
}

// The manifest only selects among trusted pins.
func pinFor(tool string, a schema.ManifestArtifact) (verifier.Pin, error) {
	pins, ok := catalog[tool]
	if !ok {
		return verifier.Pin{}, fmt.Errorf("%w %q", ErrUnknownTool, tool)
	}
	i := slices.IndexFunc(pins, func(p verifier.Pin) bool {
		return p.Workflow == a.SourceWorkflow && p.RepositoryID == a.SourceRepositoryID
	})
	if i < 0 {
		return verifier.Pin{}, fmt.Errorf("toolrelease: %s: no catalog pin for workflow %s of repository id %s",
			tool, a.SourceWorkflow, a.SourceRepositoryID)
	}
	return pins[i], nil
}

// Platform returns the manifest platform of an OS and an architecture.
// Windows on Arm runs the x64 build.
func Platform(goos, goarch string) (string, error) {
	switch {
	case goos == "darwin":
		return "darwin/all", nil
	case goos == "linux" && (goarch == "amd64" || goarch == "arm64"):
		return "linux/" + goarch, nil
	case goos == "windows" && (goarch == "amd64" || goarch == "arm64"):
		return "windows/amd64", nil
	}
	return "", fmt.Errorf("toolrelease: no SafeDep tool release for %s/%s", goos, goarch)
}

func binaryName(tool, platform string) string {
	if platform == "windows/amd64" {
		return tool + ".exe"
	}
	return tool
}
