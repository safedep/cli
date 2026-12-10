package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/app"
	clitui "github.com/safedep/cli/internal/tui"
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/tui/panel"
	"github.com/spf13/cobra"
)

// customerForm holds the billing-customer flag values shared by the
// customer, trial, and create commands.
type customerForm struct {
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

func addCustomerFlags(cmd *cobra.Command, f *customerForm) {
	fl := cmd.Flags()
	fl.StringVar(&f.Name, "company", "", "company or customer name")
	fl.StringVar(&f.Phone, "phone", "", "contact phone number")
	fl.StringVar(&f.Country, "country", "", "billing country (ISO 3166-1 alpha-2, e.g. US)")
	fl.StringVar(&f.State, "state", "", "billing state/region (ISO 3166-2, e.g. CA), empty if the country has no states")
	fl.StringVar(&f.City, "city", "", "billing city")
	fl.StringVar(&f.Postal, "postal", "", "billing postal code")
	fl.StringVar(&f.Line1, "line1", "", "billing address line 1")
	fl.StringVar(&f.Line2, "line2", "", "billing address line 2 (optional)")
	fl.StringVar(&f.TaxID, "tax-id", "", "tax ID (optional)")
}

// createCustomer creates the billing customer from the form. On a terminal
// it asks for the missing fields. Without a terminal the flags must hold
// every required field.
func createCustomer(ctx context.Context, svc account.CustomerCreator, f customerForm) (*account.Customer, error) {
	var prompt func(account.BillingDetails) (account.BillingDetails, error)
	if clitui.IsInteractive() {
		prompt = account.PromptBillingDetails
	}
	cust, err := account.CreateBillingProfile(ctx, svc, account.BillingDetails(f), prompt)
	var missing *account.MissingBillingError
	var refused *account.BillingRefusedError
	switch {
	case errors.As(err, &missing):
		return nil, fmt.Errorf("missing billing details: %s (or run interactively in a terminal)", strings.Join(missing.Flags, ", "))
	case errors.As(err, &refused):
		return nil, fmt.Errorf("billing provider rejected the customer: %s", refused.Refused.Message)
	case err != nil:
		return nil, err
	}
	return cust, nil
}

// ensureCustomer guarantees a billing customer exists, creating one from the
// form (interactive or flags) when absent. Shared by trial and create.
func ensureCustomer(ctx context.Context, svc customerSvc, f customerForm) error {
	_, exists, err := svc.GetCustomer(ctx)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if clitui.IsInteractive() {
		tui.Info("No billing profile yet - let's set one up (required to continue).")
	}
	if _, err := createCustomer(ctx, svc, f); err != nil {
		return err
	}
	tui.Success("Billing profile created.")
	return nil
}

type customerSvc interface {
	CustomerGetter
	account.CustomerCreator
}

func customerCmd(a *app.App) *cobra.Command {
	parent := &cobra.Command{
		Use:   "customer",
		Short: "Manage the billing customer profile",
		Long:  "Create and inspect the billing customer profile for the tenant account.",
	}
	parent.AddCommand(createCustomerCmd(a))
	parent.AddCommand(showCustomerCmd(a))
	return parent
}

func createCustomerCmd(a *app.App) *cobra.Command {
	var form customerForm
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create the billing customer profile",
		Long:  "Create the billing customer profile for the tenant account. Prompts interactively on a terminal; requires flags otherwise.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := a.ControlPlane()
			if err != nil {
				return err
			}
			svc := NewService(client.Connection())
			if _, exists, err := svc.GetCustomer(cmd.Context()); err != nil {
				return err
			} else if exists {
				return errors.New("a billing customer already exists for this account")
			}
			cust, err := createCustomer(cmd.Context(), svc, form)
			if err != nil {
				return err
			}
			return a.Output.Print(&customerResult{cust: cust})
		},
	}
	addCustomerFlags(cmd, &form)
	return cmd
}

func showCustomerCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Show the billing customer profile",
		Long:  "Show the billing customer profile linked to the tenant account.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := a.ControlPlane()
			if err != nil {
				return err
			}
			cust, exists, err := NewService(client.Connection()).GetCustomer(cmd.Context())
			if err != nil {
				return err
			}
			if !exists {
				return errors.New("no billing customer yet: create one with `safedep subscription customer create`")
			}
			return a.Output.Print(&customerResult{cust: cust})
		},
	}
}

type customerResult struct{ cust *account.Customer }

func (r *customerResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(map[string]any{
		"id": r.cust.ID, "name": r.cust.Name, "email": r.cust.Email, "phone": r.cust.Phone,
		"country": r.cust.Country, "state": r.cust.State, "city": r.cust.City,
		"postal_code": r.cust.Postal, "line1": r.cust.Line1, "line2": r.cust.Line2, "tax_id": r.cust.TaxID,
	}, "", "  ")
}

func (r *customerResult) RenderPlain() string {
	return strings.Join([]string{
		r.cust.Name, r.cust.Email, r.cust.Phone,
		fmt.Sprintf("%s, %s, %s", r.cust.City, statePostal(r.cust), r.cust.Country),
	}, "\t")
}

func (r *customerResult) RenderTable() string {
	return panel.New("Billing customer").
		Field("Name", r.cust.Name).
		Field("Email", r.cust.Email).
		Field("Phone", r.cust.Phone).
		Field("Address", fmt.Sprintf("%s, %s, %s, %s", r.cust.Line1, r.cust.City, statePostal(r.cust), r.cust.Country)).
		FieldIf(r.cust.TaxID != "", "Tax ID", r.cust.TaxID).
		Render()
}

// statePostal joins the state and the postal code. A country with no states
// has an empty state, and the address must not show an empty slot.
func statePostal(c *account.Customer) string {
	return strings.TrimSpace(c.State + " " + c.Postal)
}
