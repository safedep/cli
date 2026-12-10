package tool

import (
	"github.com/safedep/dry/usefulerror"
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
