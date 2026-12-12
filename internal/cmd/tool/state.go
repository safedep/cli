package tool

import (
	"github.com/safedep/dry/usefulerror"
)

func noManifestError(err error) error {
	return usefulerror.NewUsefulError().
		Wrap(err).
		WithCode(usefulerror.ErrNotFound).
		WithHumanError("No tool manifest is cached.").
		WithHelp("Run safedep tool manifest sync, then try again.")
}

func baseSuiteLabel(suite string) string {
	if suite == "" {
		return "none"
	}
	return suite
}
