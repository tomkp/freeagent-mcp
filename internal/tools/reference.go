package tools

import (
	"context"
	"fmt"
	"strings"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

// categoryGroups are the keys of GET /categories, with the group names used as arguments.
var categoryGroups = map[string]string{
	"income":         "income_categories",
	"cost_of_sales":  "cost_of_sales_categories",
	"admin_expenses": "admin_expenses_categories",
	"general":        "general_categories",
}

type listCategoriesArgs struct {
	Group       string `json:"group,omitempty" jsonschema:"Only this group: income, cost_of_sales, admin_expenses (overheads) or general (balance sheet: assets, liabilities, equity, VAT, users, bank accounts)"`
	SubAccounts bool   `json:"sub_accounts,omitempty" jsonschema:"List sub-accounts (such as 750-1 for each bank account, or 900-x for each user) in place of their parent"`
	ListArgs
}

type listUsersArgs struct {
	View string `json:"view,omitempty" jsonschema:"Which users: all (default), staff, active_staff, advisors or active_advisors"`
	ListArgs
}

func summarizeCategory(cat Obj, group string) Obj {
	return fa.Compact(Obj{
		"nominal_code":       fa.Str(cat, "nominal_code"),
		"description":        fa.Str(cat, "description"),
		"group":              group,
		"group_description":  fa.Str(cat, "group_description"),
		"allowable_for_tax":  fa.Get(cat, "allowable_for_tax"),
		"auto_sales_tax":     fa.Str(cat, "auto_sales_tax_rate"),
		"tax_reporting_name": fa.Str(cat, "tax_reporting_name"),
	})
}

func registerReference(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "reference", Name: "freeagent_list_categories", Title: "List accounting categories",
		Description: "List the company's accounting categories (its chart of accounts), grouped as income, cost_of_sales, admin_expenses and general. Each has a nominal_code, which is how other tools refer to a category (for example 285 Accommodation and Meals, or 001 Sales). " +
			"Use it to choose the category of a bill, expense or bank transaction explanation. auto_sales_tax is the VAT rate FreeAgent suggests for it.",
		Enums: map[string][]string{"group": {"income", "cost_of_sales", "admin_expenses", "general"}},
	}, func(ctx context.Context, a listCategoriesArgs) (any, error) {
		var res Obj
		q := fa.Query{}
		if a.SubAccounts {
			q["sub_accounts"] = "true"
		}
		if err := cl.Get(ctx, "/categories", q, &res); err != nil {
			return nil, err
		}
		var items []Obj
		for _, g := range []string{"income", "cost_of_sales", "admin_expenses", "general"} {
			if a.Group != "" && a.Group != g {
				continue
			}
			for _, cat := range fa.List(res, categoryGroups[g]) {
				items = append(items, summarizeCategory(cat, g))
			}
		}
		return a.result(items), nil
	})

	add(c, Def{
		Toolset: "reference", Name: "freeagent_get_category", Title: "Get accounting category",
		Description: "Get one accounting category by its nominal code (such as 285 or 750-1).",
	}, func(ctx context.Context, a struct {
		NominalCode string `json:"nominal_code" jsonschema:"The category's nominal code, such as 285"`
	}) (any, error) {
		if err := checkNominalCode(a.NominalCode); err != nil || a.NominalCode == "" {
			if err == nil {
				err = fmt.Errorf("give a nominal_code")
			}
			return nil, err
		}
		var res Obj
		if err := cl.Get(ctx, "/categories/"+strings.TrimSpace(a.NominalCode), nil, &res); err != nil {
			return nil, err
		}
		for g, key := range categoryGroups {
			if cat, ok := res[key].(Obj); ok {
				return summarizeCategory(cat, g), nil
			}
		}
		return res, nil
	})

	add(c, Def{
		Toolset: "reference", Name: "freeagent_list_users", Title: "List users",
		Description: "List the company's FreeAgent users (owners, directors, employees, accountants): ID, name, email, role and permission level. Expenses are claimed by a user, and money paid to or from a director is explained against one. Needs the Tax, Accounting & Users permission level.",
		Enums:       map[string][]string{"view": {"all", "staff", "active_staff", "advisors", "active_advisors"}},
	}, func(ctx context.Context, a listUsersArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/users", fa.Query{"view": a.View}, &res); err != nil {
			return nil, err
		}
		return a.result(mapItems(fa.List(res, "users"), func(u Obj) Obj { return describeUser(u) })), nil
	})
}
