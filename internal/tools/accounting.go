package tools

// Accounting reports: profit and loss, balance sheet, trial balance, cash flow, the
// accounting ledger, journals, aged debtors and creditors, and tax returns.

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"time"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

func summarizePL(s Obj) Obj {
	out := fa.Compact(Obj{
		"from":                            fa.Str(s, "from"),
		"to":                              fa.Str(s, "to"),
		"income":                          fa.Money(s, "income"),
		"expenses":                        fa.Money(s, "expenses"),
		"operating_profit":                fa.Money(s, "operating_profit"),
		"retained_profit":                 fa.Money(s, "retained_profit"),
		"retained_profit_brought_forward": fa.Money(s, "retained_profit_brought_forward"),
		"retained_profit_carried_forward": fa.Money(s, "retained_profit_carried_forward"),
	})
	if less := fa.List(s, "less"); len(less) > 0 {
		out["deductions"] = mapItems(less, func(l Obj) Obj { return Obj{"title": fa.Str(l, "title"), "total": fa.Money(l, "total")} })
	}
	return out
}

// agedBuckets are the ranges of days overdue that aged debtors and creditors report.
var agedBuckets = []struct {
	name string
	max  int
}{{"not_yet_due", 0}, {"1_30_days", 30}, {"31_60_days", 60}, {"61_90_days", 90}, {"over_90_days", 1 << 30}}

// aged groups open invoices or bills by contact and by how many days overdue they are.
func aged(items []Obj, truncated bool) Obj {
	today, _ := time.Parse(time.DateOnly, time.Now().Format(time.DateOnly))
	type row struct {
		contact string
		id      any
		buckets map[string]float64
		total   float64
	}
	rows := map[string]*row{}
	totals := map[string]float64{}
	grand := 0.0
	currencies := map[string]bool{}
	for _, it := range items {
		due, _ := fa.Num(it, "due_value")
		if due == 0 {
			continue
		}
		currencies[fa.Str(it, "currency")] = true
		days := 0
		if d, err := time.Parse(time.DateOnly, fa.Str(it, "due_on")); err == nil {
			days = int(today.Sub(d).Hours() / 24)
		}
		bucket := agedBuckets[len(agedBuckets)-1].name
		for _, b := range agedBuckets {
			if days <= b.max {
				bucket = b.name
				break
			}
		}
		key := fa.Str(it, "contact")
		r := rows[key]
		if r == nil {
			r = &row{contact: fa.Str(it, "contact_name"), id: fa.ID(it, "contact"), buckets: map[string]float64{}}
			rows[key] = r
		}
		r.buckets[bucket] += due
		r.total += due
		totals[bucket] += due
		grand += due
	}
	var list []Obj
	for _, r := range rows {
		o := Obj{"contact": r.contact, "contact_id": r.id, "total": fa.Round(r.total)}
		for k, v := range r.buckets {
			o[k] = fa.Round(v)
		}
		list = append(list, o)
	}
	sort.Slice(list, func(i, j int) bool {
		a, _ := fa.Num(list[i], "total")
		b, _ := fa.Num(list[j], "total")
		return a > b
	})
	sum := Obj{"total": fa.Round(grand)}
	for _, b := range agedBuckets {
		sum[b.name] = fa.Round(totals[b.name])
	}
	out := Obj{"as_of": today.Format(time.DateOnly), "totals": sum, "by_contact": list}
	if len(currencies) > 1 {
		out["note"] = "These include amounts in more than one currency, added together as they are."
	}
	if truncated {
		out["truncated"] = true
	}
	return out
}

var periodEndRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func registerAccounting(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_get_profit_and_loss", Title: "Profit and loss",
		Description: "Get the profit and loss summary for a period: income, expenses, operating profit, deductions (such as corporation tax and dividends) and retained profit. With no dates, the current accounting year to date. The period must be 12 months or less, within one accounting year. Needs the Tax, Accounting & Users permission level.",
	}, func(ctx context.Context, a struct {
		FromDate         Date   `json:"from_date,omitempty" jsonschema:"First day (YYYY-MM-DD)"`
		ToDate           Date   `json:"to_date,omitempty" jsonschema:"Last day (YYYY-MM-DD)"`
		AccountingPeriod string `json:"accounting_period,omitempty" jsonschema:"Instead of dates: an accounting year such as 2024/25"`
	}) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/accounting/profit_and_loss/summary", fa.Query{"from_date": a.FromDate, "to_date": a.ToDate, "accounting_period": a.AccountingPeriod}, &res); err != nil {
			return nil, err
		}
		s, _ := res["profit_and_loss_summary"].(Obj)
		return summarizePL(s), nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_get_balance_sheet", Title: "Balance sheet",
		Description: "Get the balance sheet: capital assets, current assets (bank, debtors), current liabilities (creditors, VAT, tax), net current assets, total assets and owners' equity, in whole units. With no date, as at today. Needs the Tax, Accounting & Users permission level.",
	}, func(ctx context.Context, a struct {
		AsAtDate        Date `json:"as_at_date,omitempty" jsonschema:"Date (YYYY-MM-DD; default today)"`
		OpeningBalances bool `json:"opening_balances,omitempty" jsonschema:"Return the opening balances instead"`
	}) (any, error) {
		p := "/accounting/balance_sheet"
		q := fa.Query{"as_at_date": a.AsAtDate}
		if a.OpeningBalances {
			p, q = p+"/opening_balances", nil
		}
		var res Obj
		if err := cl.Get(ctx, p, q, &res); err != nil {
			return nil, err
		}
		if bs, ok := res["balance_sheet"]; ok {
			return bs, nil
		}
		return res, nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_get_trial_balance", Title: "Trial balance",
		Description: "Get the trial balance: the total of every accounting category (nominal code) for a period. With only to_date, the accounting period up to that date. Needs the Tax, Accounting & Users permission level.",
	}, func(ctx context.Context, a struct {
		FromDate        Date `json:"from_date,omitempty" jsonschema:"First day (YYYY-MM-DD)"`
		ToDate          Date `json:"to_date,omitempty" jsonschema:"Last day (YYYY-MM-DD)"`
		OpeningBalances bool `json:"opening_balances,omitempty" jsonschema:"Return the opening balances instead"`
		ListArgs
	}) (any, error) {
		p := "/accounting/trial_balance/summary"
		q := fa.Query{"from_date": a.FromDate, "to_date": a.ToDate}
		if a.OpeningBalances {
			p, q = p+"/opening_balances", nil
		}
		var res Obj
		if err := cl.Get(ctx, p, q, &res); err != nil {
			return nil, err
		}
		return a.result(mapItems(fa.List(res, "trial_balance_summary"), func(r Obj) Obj {
			return fa.Compact(Obj{
				"nominal_code": firstNonEmpty(fa.Str(r, "display_nominal_code"), fa.Str(r, "nominal_code")), "name": fa.Str(r, "name"),
				"total": fa.Money(r, "total"), "bank_account_id": fa.ID(r, "bank_account"), "user_id": fa.ID(r, "user"),
			})
		})), nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_get_cashflow", Title: "Cash flow",
		Description: "Get money in and out of the bank accounts month by month for a period, with totals and the net balance. Needs the Banking permission level.",
	}, func(ctx context.Context, a struct {
		FromDate Date `json:"from_date" jsonschema:"First day (YYYY-MM-DD)"`
		ToDate   Date `json:"to_date" jsonschema:"Last day (YYYY-MM-DD)"`
	}) (any, error) {
		if a.FromDate == "" || a.ToDate == "" {
			return nil, errors.New("give from_date and to_date")
		}
		var res Obj
		if err := cl.Get(ctx, "/cashflow", fa.Query{"from_date": a.FromDate, "to_date": a.ToDate}, &res); err != nil {
			return nil, err
		}
		return res["cashflow"], nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_list_accounting_transactions", Title: "List accounting transactions",
		Description: "List the ledger entries behind the accounts: date, category (nominal code), description and debit value (credits are negative), with a link to the record that created each. Filter by nominal_code to see one account, such as 285 or 750-1. The period must be 12 months or less, within one accounting year. Paged (up to 100 per page); use all=true to fetch every page.",
	}, func(ctx context.Context, a struct {
		FromDate    Date   `json:"from_date,omitempty" jsonschema:"First day (YYYY-MM-DD; default: start of the current accounting year)"`
		ToDate      Date   `json:"to_date,omitempty" jsonschema:"Last day (YYYY-MM-DD; default today)"`
		NominalCode string `json:"nominal_code,omitempty" jsonschema:"Only this category's entries"`
		PageArgs
		ListArgs
	}) (any, error) {
		if err := checkNominalCode(a.NominalCode); err != nil {
			return nil, err
		}
		q := fa.Query{"from_date": a.FromDate, "to_date": a.ToDate, "nominal_code": a.NominalCode}
		return fetchPaged(ctx, cl, "/accounting/transactions", q, "transactions", a.PageArgs, a.ListArgs, func(t Obj) Obj {
			return fa.Compact(Obj{
				"dated_on": fa.Str(t, "dated_on"), "nominal_code": fa.Str(t, "nominal_code"), "category": fa.Str(t, "category_name"),
				"description": fa.Str(t, "description"), "debit_value": fa.Money(t, "debit_value"), "source": fa.Str(t, "source_item_url"),
				"foreign_currency": fa.Get(t, "foreign_currency_data"),
			})
		})
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_list_journal_sets", Title: "List journal sets",
		Description: "List manual journals (journal sets), such as accountant's year-end adjustments, with their entries.",
	}, func(ctx context.Context, a struct {
		FromDate Date   `json:"from_date,omitempty" jsonschema:"Dated on or after (YYYY-MM-DD)"`
		ToDate   Date   `json:"to_date,omitempty" jsonschema:"Dated on or before (YYYY-MM-DD)"`
		Tag      string `json:"tag,omitempty" jsonschema:"Only journal sets with this tag"`
		ListArgs
	}) (any, error) {
		items, _, err := fetchAll(ctx, cl, "/journal_sets", fa.Query{"from_date": a.FromDate, "to_date": a.ToDate, "tag": a.Tag}, "journal_sets")
		if err != nil {
			return nil, err
		}
		return a.result(mapItems(items, func(j Obj) Obj {
			return fa.Compact(Obj{
				"id": fa.ID(j, "url"), "dated_on": fa.Str(j, "dated_on"), "description": fa.Str(j, "description"), "tag": fa.Str(j, "tag"),
				"entries": mapItems(fa.List(j, "journal_entries"), func(e Obj) Obj {
					return fa.Compact(Obj{"category": fa.RefID(e, "category"), "description": fa.Str(e, "description"), "debit_value": fa.Money(e, "debit_value"), "user_id": fa.ID(e, "user")})
				}),
			})
		})), nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_get_aged_debtors", Title: "Aged debtors",
		Description: "Who owes the business money and for how long: unpaid sales invoices grouped by customer and by days overdue (not yet due, 1-30, 31-60, 61-90, over 90). Built from open invoices.",
	}, func(ctx context.Context, _ NoArgs) (any, error) {
		items, truncated, err := fetchAll(ctx, cl, "/invoices", fa.Query{"view": "open_or_overdue"}, "invoices")
		if err != nil {
			return nil, err
		}
		return aged(items, truncated), nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_get_aged_creditors", Title: "Aged creditors",
		Description: "Who the business owes money to and for how long: unpaid bills grouped by supplier and by days overdue (not yet due, 1-30, 31-60, 61-90, over 90). Built from open bills.",
	}, func(ctx context.Context, _ NoArgs) (any, error) {
		items, truncated, err := fetchAll(ctx, cl, "/bills", fa.Query{"view": "open_or_overdue"}, "bills")
		if err != nil {
			return nil, err
		}
		return aged(items, truncated), nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_list_vat_returns", Title: "List VAT returns",
		Description: "List VAT returns: period, filing due date, filing status and the payment due or refund. Needs the Tax, Accounting & Users permission level.",
	}, func(ctx context.Context, a ListArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/vat_returns", nil, &res); err != nil {
			return nil, err
		}
		return a.result(mapItems(fa.List(res, "vat_returns"), func(v Obj) Obj {
			return fa.Compact(Obj{
				"period_starts_on": fa.Str(v, "period_starts_on"), "period_ends_on": fa.Str(v, "period_ends_on"),
				"filing_due_on": fa.Str(v, "filing_due_on"), "filing_status": fa.Str(v, "filing_status"), "filed_at": fa.Str(v, "filed_at"),
				"payments": mapItems(fa.List(v, "payments"), func(p Obj) Obj {
					return fa.Compact(Obj{"label": fa.Str(p, "label"), "due_on": fa.Str(p, "due_on"), "amount_due": fa.Money(p, "amount_due"), "status": fa.Str(p, "status")})
				}),
			})
		})), nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_get_vat_return", Title: "Get VAT return",
		Description: "Get one VAT return with its nine boxes (VAT due on sales, reclaimed on purchases, net VAT, total sales and purchases), filing status and payments.",
	}, func(ctx context.Context, a struct {
		PeriodEndsOn Date `json:"period_ends_on" jsonschema:"Last day of the VAT period (YYYY-MM-DD; see freeagent_list_vat_returns)"`
	}) (any, error) {
		if !periodEndRe.MatchString(a.PeriodEndsOn) {
			return nil, errors.New("period_ends_on must be a date (YYYY-MM-DD)")
		}
		var res Obj
		if err := cl.Get(ctx, "/vat_returns/"+a.PeriodEndsOn, nil, &res); err != nil {
			return nil, err
		}
		return res["vat_return"], nil
	})

	add(c, Def{
		Toolset: "accounting", Name: "freeagent_list_corporation_tax_returns", Title: "List corporation tax returns",
		Description: "List corporation tax returns (limited companies): period, amount due, payment and filing due dates and status. Needs the Tax, Accounting & Users permission level.",
	}, func(ctx context.Context, a ListArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/corporation_tax_returns", nil, &res); err != nil {
			return nil, err
		}
		return a.result(mapItems(fa.List(res, "corporation_tax_returns"), func(v Obj) Obj {
			return fa.Compact(Obj{
				"period_starts_on": fa.Str(v, "period_starts_on"), "period_ends_on": fa.Str(v, "period_ends_on"),
				"amount_due": fa.Money(v, "amount_due"), "payment_due_on": fa.Str(v, "payment_due_on"), "payment_status": fa.Str(v, "payment_status"),
				"filing_due_on": fa.Str(v, "filing_due_on"), "filing_status": fa.Str(v, "filing_status"),
			})
		})), nil
	})
}
