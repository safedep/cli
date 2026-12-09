package account

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/huh"
)

// BillingDetails are the fields of the billing profile of a tenant. A trial
// and a subscription need the profile. The billing flags of the subscription
// commands fill the same fields.
type BillingDetails struct {
	Name    string
	Phone   string
	Country string
	State   string
	City    string
	Postal  string
	Line1   string
	Line2   string
	TaxID   string
}

// MissingBillingFlags returns the flag of each required field that is empty.
// The state is not required, because some countries have no states.
func MissingBillingFlags(d BillingDetails) []string {
	var missing []string
	for _, req := range []struct {
		flag string
		val  string
	}{
		{"--company", d.Name}, {"--phone", d.Phone}, {"--country", d.Country},
		{"--city", d.City}, {"--postal", d.Postal}, {"--line1", d.Line1},
	} {
		if strings.TrimSpace(req.val) == "" {
			missing = append(missing, req.flag)
		}
	}
	return missing
}

// PromptBillingDetails asks for each field that d does not hold yet.
func PromptBillingDetails(d BillingDetails) (BillingDetails, error) {
	fields := []struct {
		title    string
		desc     string
		val      *string
		required bool
	}{
		{"Company / name", "", &d.Name, true},
		{"Phone", "", &d.Phone, true},
		{"Country", "ISO 3166-1 alpha-2, e.g. US", &d.Country, true},
		{"State / region", "ISO 3166-2, e.g. CA. Leave empty if the country has no states", &d.State, false},
		{"City", "", &d.City, true},
		{"Postal code", "", &d.Postal, true},
		{"Address line 1", "", &d.Line1, true},
		{"Address line 2", "optional", &d.Line2, false},
		{"Tax ID", "optional", &d.TaxID, false},
	}
	for _, f := range fields {
		if strings.TrimSpace(*f.val) != "" {
			continue
		}
		input := huh.NewInput().Title(f.title).Value(f.val)
		if f.desc != "" {
			input = input.Description(f.desc)
		}
		if err := input.Run(); err != nil {
			return BillingDetails{}, fmt.Errorf("billing details prompt: %w", err)
		}
		*f.val = strings.TrimSpace(*f.val)
		if f.required && *f.val == "" {
			return BillingDetails{}, fmt.Errorf("%s is required", f.title)
		}
	}
	return d, nil
}
