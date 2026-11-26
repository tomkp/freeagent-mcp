package tools

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

func summarizeAddress(o Obj) string {
	var parts []string
	for _, k := range []string{"address1", "address2", "address3", "town", "region", "postcode", "country"} {
		if s := fa.Str(o, k); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

func summarizeCompany(c Obj) Obj {
	return fa.Compact(Obj{
		"name":                       fa.Str(c, "name"),
		"type":                       fa.Str(c, "type"),
		"currency":                   fa.Str(c, "currency"),
		"company_registration":       fa.Str(c, "company_registration_number"),
		"business_type":              fa.Str(c, "business_type"),
		"business_category":          fa.Str(c, "business_category"),
		"sales_tax_name":             fa.Str(c, "sales_tax_name"),
		"sales_tax_registration":     fa.Str(c, "sales_tax_registration_number"),
		"sales_tax_registered_since": fa.Str(c, "sales_tax_effective_date"),
		"sales_tax_status":           fa.Str(c, "sales_tax_registration_status"),
		"vat_basis":                  fa.Str(c, "initial_vat_basis"),
		"vat_flat_rate":              fa.Bool(c, "initial_vat_flat_rate_scheme_registered"),
		"sales_tax_rates":            fa.Get(c, "sales_tax_rates"),
		"first_accounting_year_end":  fa.Str(c, "first_accounting_year_end"),
		"company_start_date":         fa.Str(c, "company_start_date"),
		"trading_start_date":         fa.Str(c, "trading_start_date"),
		"freeagent_start_date":       fa.Str(c, "freeagent_start_date"),
		"mileage_units":              fa.Str(c, "mileage_units"),
		"cis_contractor":             fa.Bool(c, "cis_contractor"),
		"cis_subcontractor":          fa.Bool(c, "cis_subcontractor"),
		"address":                    summarizeAddress(c),
		"contact_email":              fa.Str(c, "contact_email"),
		"website":                    fa.Str(c, "website"),
	})
}

func summarizeUser(u Obj) Obj {
	return fa.Compact(Obj{
		"id":               fa.ID(u, "url"),
		"name":             strings.TrimSpace(fa.Str(u, "first_name") + " " + fa.Str(u, "last_name")),
		"email":            fa.Str(u, "email"),
		"role":             fa.Str(u, "role"),
		"permission_level": fa.Get(u, "permission_level"),
	})
}

// permissionLevels names FreeAgent's permission levels, which decide what the API lets this login do.
var permissionLevels = []string{"No Access", "Time", "My Money", "Contacts & Projects", "Invoices, Estimates & Files", "Bills", "Banking", "Tax, Accounting & Users", "Full"}

type authCompleteArgs struct {
	RedirectedURL string `json:"redirected_url" jsonschema:"The full URL from the browser's address bar after clicking Approve (it contains code= and state=), or just the code"`
	State         string `json:"state,omitempty" jsonschema:"The state freeagent_start_auth returned; only needed when redirected_url is just the code"`
}

type rawArgs struct {
	Raw bool `json:"raw,omitempty" jsonschema:"Return the full object from the API instead of a compact summary (larger)"`
}

func registerAccount(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "account", Name: "freeagent_get_auth_status", Title: "FreeAgent login status",
		Description: "Show whether this server is logged in to FreeAgent: production or sandbox, where the tokens come from, when the access token expires and whether a refresh token is available. Never shows the tokens themselves.",
	}, func(ctx context.Context, _ NoArgs) (any, error) {
		return cl.Auth.Status(), nil
	})

	add(c, Def{
		Toolset: "account", Name: "freeagent_start_auth", Title: "Start FreeAgent login",
		Description: "Start logging this server in to a FreeAgent account (OAuth 2.0). Returns a URL for the user to open, log in and approve. After they click Approve, the browser is sent to the redirect URI; " +
			"if nothing is listening there the page fails to load, which is fine: ask the user to copy the full URL from the address bar and pass it to freeagent_complete_auth. " +
			"FreeAgent has no OAuth scopes: the server gets the permission level of the FreeAgent user who approves. Logging in replaces the current tokens, possibly with a different FreeAgent account.",
		ReadOnly: boolPtr(false), Destructive: boolPtr(false), Audited: true,
	}, func(ctx context.Context, _ NoArgs) (any, error) {
		login, err := cl.Auth.StartLogin()
		if err != nil {
			return nil, err
		}
		return Obj{
			"url": login.URL, "state": login.State, "redirect_uri": login.RedirectURI,
			"next_step": "Open the URL, log in to FreeAgent and click Approve. Then copy the whole address your browser ends up on (it contains code=...) and call freeagent_complete_auth with it within 15 minutes. The code can only be used once.",
		}, nil
	})

	add(c, Def{
		Toolset: "account", Name: "freeagent_complete_auth", Title: "Finish FreeAgent login",
		Description: "Finish a login started with freeagent_start_auth by exchanging the authorisation code for tokens, which are saved to the token file. Pass the full URL the browser was redirected to, or just the code together with the state freeagent_start_auth returned.",
		ReadOnly:    boolPtr(false), Destructive: boolPtr(false), Audited: true,
	}, func(ctx context.Context, a authCompleteArgs) (any, error) {
		res, err := cl.Auth.CompleteLogin(ctx, a.RedirectedURL, a.State)
		if err != nil {
			return nil, err
		}
		var me Obj
		if cl.Get(ctx, "/users/me", nil, &me) == nil {
			// Not fatal if this fails: the login itself worked.
			res["user"] = describeUser(fa.Get(me, "user"))
		}
		return res, nil
	})

	add(c, Def{
		Toolset: "account", Name: "freeagent_get_current_user", Title: "Get current user",
		Description: "Get the FreeAgent user this server is logged in as: name, email, role and permission level. The permission level decides what the API allows (for example Banking is needed for bank transactions, and Tax, Accounting & Users for accounting reports).",
	}, func(ctx context.Context, a rawArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/users/me", nil, &res); err != nil {
			return nil, err
		}
		if a.Raw {
			return res, nil
		}
		return describeUser(fa.Get(res, "user")), nil
	})

	add(c, Def{
		Toolset: "account", Name: "freeagent_get_company", Title: "Get company details",
		Description: "Get the company's details: name, type (for example UkLimitedCompany or UkSoleTrader), currency, registration number, VAT registration and rates, accounting year end, start dates and address. raw=true returns the API object.",
	}, func(ctx context.Context, a rawArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/company", nil, &res); err != nil {
			return nil, err
		}
		if a.Raw {
			return res, nil
		}
		co, _ := res["company"].(Obj)
		return summarizeCompany(co), nil
	})

	add(c, Def{
		Toolset: "account", Name: "freeagent_get_tax_timeline", Title: "Get tax timeline",
		Description: "List upcoming tax deadlines and payments from FreeAgent's tax timeline: VAT returns, corporation tax, self assessment, payroll and Companies House filings, with due dates and amounts where known. Needs the Tax, Accounting & Users permission level.",
	}, func(ctx context.Context, _ NoArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/company/tax_timeline", nil, &res); err != nil {
			return nil, err
		}
		items := fa.List(res, "timeline_items")
		out := make([]Obj, 0, len(items))
		for _, it := range items {
			out = append(out, fa.Compact(Obj{
				"description": fa.Str(it, "description"), "nature": fa.Str(it, "nature"), "dated_on": fa.Str(it, "dated_on"),
				"amount_due": fa.Money(it, "amount_due"), "personal": fa.Bool(it, "is_personal"),
			}))
		}
		return Obj{"items": out}, nil
	})

	add(c, Def{
		Toolset: "account", Name: "freeagent_get_overview", Title: "Business overview",
		Description: "A one-call snapshot of the business: company and VAT details, bank balances and how many transactions are waiting to be explained, money owed by customers (open and overdue invoices), money owed to suppliers (open and overdue bills) and profit and loss for the accounting year so far. A good first call for questions like \"how is my business doing?\". Parts the login's permission level doesn't allow are listed under errors.",
	}, func(ctx context.Context, _ NoArgs) (any, error) {
		if !cl.Auth.HasCredentials() {
			return nil, fa.ErrNotLoggedIn
		}
		var (
			wg                      sync.WaitGroup
			company, pl             Obj
			banks                   Obj
			invoices, bills         []Obj
			invTrunc, billTrunc     bool
			errCo, errBank, errInv  error
			errBill, errPL, errUnex error
		)
		wg.Add(5)
		go func() { defer wg.Done(); errCo = cl.Get(ctx, "/company", nil, &company) }()
		go func() { defer wg.Done(); errBank = cl.Get(ctx, "/bank_accounts", nil, &banks) }()
		go func() {
			defer wg.Done()
			invoices, invTrunc, errInv = fetchAll(ctx, cl, "/invoices", fa.Query{"view": "open_or_overdue"}, "invoices")
		}()
		go func() {
			defer wg.Done()
			bills, billTrunc, errBill = fetchAll(ctx, cl, "/bills", fa.Query{"view": "open_or_overdue"}, "bills")
		}()
		go func() { defer wg.Done(); errPL = cl.Get(ctx, "/accounting/profit_and_loss/summary", nil, &pl) }()
		wg.Wait()

		out := Obj{}
		if co, ok := company["company"].(Obj); ok {
			out["company"] = summarizeCompany(co)
		}
		if errBank == nil {
			var accounts []Obj
			totals := map[string]float64{}
			unexplained := 0
			for _, b := range fa.List(banks, "bank_accounts") {
				if fa.Str(b, "status") == "hidden" {
					continue
				}
				s := summarizeBankAccount(b)
				// How many transactions wait to be explained, from the paging header of a one-item page.
				var page Obj
				p, err := cl.GetPage(ctx, "/bank_transactions", fa.Query{"bank_account": fa.Str(b, "url"), "view": "unexplained", "per_page": 1}, &page)
				if err != nil {
					errUnex = err
				} else if p.Total >= 0 {
					s["unexplained_transactions"] = p.Total
					unexplained += p.Total
				}
				accounts = append(accounts, s)
				if f, ok := fa.Num(b, "current_balance"); ok && !fa.Bool(b, "is_personal") {
					totals[or(fa.Str(b, "currency"), "default")] += f
				}
			}
			for k, v := range totals {
				totals[k] = fa.Round(v)
			}
			out["bank_accounts"] = accounts
			out["total_business_balance"] = totals
			out["unexplained_transactions"] = unexplained
		}
		if errInv == nil {
			out["receivables"] = summarizeOpen(invoices, "contact_name", invTrunc)
		}
		if errBill == nil {
			out["payables"] = summarizeOpen(bills, "contact_name", billTrunc)
		}
		if s, ok := pl["profit_and_loss_summary"].(Obj); ok {
			out["profit_and_loss_year_to_date"] = summarizePL(s)
		}
		var errs []string
		for i, err := range []error{errCo, errBank, errInv, errBill, errPL, errUnex} {
			if err != nil {
				errs = append(errs, []string{"company", "bank accounts", "invoices", "bills", "profit and loss", "unexplained transactions"}[i]+": "+err.Error())
			}
		}
		if len(errs) >= 5 {
			return nil, errorList(errs)
		}
		if len(errs) > 0 {
			out["errors"] = errs
		}
		return out, nil
	})
}

func describeUser(u any) Obj {
	m, _ := u.(Obj)
	out := summarizeUser(m)
	if n, ok := fa.Num(m, "permission_level"); ok && int(n) >= 0 && int(n) < len(permissionLevels) {
		out["permission"] = permissionLevels[int(n)]
	}
	return out
}

// summarizeOpen totals open invoices or bills (due_value), split into overdue and not yet
// due, with the overdue ones listed oldest first.
func summarizeOpen(items []Obj, nameKey string, truncated bool) Obj {
	today := time.Now().Format(time.DateOnly)
	var due, overdue float64
	var overdueItems []Obj
	byCurrency := map[string]float64{}
	for _, it := range items {
		v, _ := fa.Num(it, "due_value")
		if cur := fa.Str(it, "currency"); cur != "" {
			byCurrency[cur] += v
		}
		due += v
		if d := fa.Str(it, "due_on"); d != "" && d < today {
			overdue += v
			overdueItems = append(overdueItems, fa.Compact(Obj{
				"id": fa.ID(it, "url"), "reference": fa.Str(it, "reference"), "contact": fa.Str(it, nameKey),
				"due_on": d, "due_value": fa.Money(it, "due_value"), "currency": fa.Str(it, "currency"),
			}))
		}
	}
	sort.SliceStable(overdueItems, func(i, j int) bool { return fa.Str(overdueItems[i], "due_on") < fa.Str(overdueItems[j], "due_on") })
	out := Obj{"count": len(items), "total_due": fa.Round(due), "overdue_count": len(overdueItems), "overdue_total": fa.Round(overdue)}
	if len(byCurrency) > 1 {
		for k, v := range byCurrency {
			byCurrency[k] = fa.Round(v)
		}
		out["by_currency"] = byCurrency
		out["note"] = "Totals add amounts in different currencies; see by_currency."
	}
	if len(overdueItems) > 10 {
		overdueItems = overdueItems[:10]
		out["overdue_oldest"] = overdueItems
	} else if len(overdueItems) > 0 {
		out["overdue"] = overdueItems
	}
	if truncated {
		out["truncated"] = true
	}
	return out
}

type errorList []string

func (e errorList) Error() string { return strings.Join(e, "\n") }
