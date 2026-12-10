package tool

import (
	"errors"
	"fmt"
	"strings"

	"github.com/safedep/dry/usefulerror"

	"github.com/safedep/cli/internal/toolrelease"
)

func noManifestError(err error) error {
	return usefulerror.NewUsefulError().
		Wrap(err).
		WithCode(usefulerror.ErrNotFound).
		WithHumanError("No verified tool manifest is in the cache.").
		WithHelp("Run safedep tool manifest sync, then run this command again.")
}

func baseSuiteLabel(suite string) string {
	if suite == "" {
		return "none"
	}
	return suite
}

func checkCatalogTool(tool string) error {
	if errors.Is(toolrelease.CheckTool(tool), toolrelease.ErrUnknownTool) {
		return fmt.Errorf("%w %q: the CLI knows %s", toolrelease.ErrUnknownTool, tool, strings.Join(toolrelease.Tools(), ", "))
	}
	return nil
}
