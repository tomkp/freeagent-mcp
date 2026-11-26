package tools

// Purchases: bills from suppliers, out-of-pocket expenses (including mileage) and the
// receipts attached to them.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

// ---------------------------------------------------------------- bills

// BillItem is one line of a bill.
type BillItem struct {
	ItemID               *int64 `json:"item_id,omitempty" jsonschema:"Only when updating: the ID of an existing line to change (see freeagent_get_bill); leave out to add a line"`
	Category             string `json:"category,omitempty" jsonschema:"Spending category nominal code, such as 285 (see freeagent_list_categories); required for new lines"`
	Description          string `json:"description,omitempty" jsonschema:"What was bought"`
	TotalValue           *Money `json:"total_value,omitempty" jsonschema:"Line total including VAT"`
	TotalValueExTax      *Money `json:"total_value_ex_tax,omitempty" jsonschema:"Line total excluding VAT (instead of total_value)"`
	SalesTaxRate         Rate   `json:"sales_tax_rate,omitempty" jsonschema:"VAT rate in percent, such as 20, 5 or 0 (default: the category's usual rate)"`
	SalesTaxStatus       string `json:"sales_tax_status,omitempty" jsonschema:"TAXABLE, EXEMPT or OUT_OF_SCOPE"`
	ManualSalesTaxAmount *Money `json:"manual_sales_tax_amount,omitempty" jsonschema:"The VAT amount on the receipt, when it differs from the rate's calculation"`
}

type listBillsArgs struct {
	View         string `json:"view,omitempty" jsonschema:"Which bills (default all); open_or_overdue is what you owe"`
	ContactID    *int64 `json:"contact_id,omitempty" jsonschema:"Only this supplier's bills (see freeagent_list_contacts view=suppliers)"`
	ProjectID    *int64 `json:"project_id,omitempty" jsonschema:"Only bills for this project"`
	FromDate     Date   `json:"from_date,omitempty" jsonschema:"Dated on or after (YYYY-MM-DD)"`
	ToDate       Date   `json:"to_date,omitempty" jsonschema:"Dated on or before (YYYY-MM-DD)"`
	UpdatedSince string `json:"updated_since,omitempty" jsonschema:"Only bills changed since this date or time (ISO 8601)"`
	WithItems    bool   `json:"with_items,omitempty" jsonschema:"Include each bill's lines"`
	PageArgs
	ListArgs
	Raw bool `json:"raw,omitempty" jsonschema:"Return the full objects from the API instead of compact summaries (larger)"`
}

type billIDArgs struct {
	BillID int64 `json:"bill_id" jsonschema:"Bill ID (see freeagent_list_bills)"`
	Raw    bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged"`
}

type billFields struct {
	Reference  string      `json:"reference,omitempty" jsonschema:"The supplier's invoice number or reference"`
	DatedOn    Date        `json:"dated_on,omitempty" jsonschema:"Date of the bill (YYYY-MM-DD)"`
	DueOn      Date        `json:"due_on,omitempty" jsonschema:"Due date (YYYY-MM-DD)"`
	Currency   string      `json:"currency,omitempty" jsonschema:"ISO currency code (default: the company's currency)"`
	Comments   *string     `json:"comments,omitempty" jsonschema:"Comments"`
	ProjectID  *int64      `json:"project_id,omitempty" jsonschema:"Project the cost belongs to"`
	ECStatus   string      `json:"ec_status,omitempty" jsonschema:"VAT treatment for purchases from abroad: UK/Non-EC (default), EC Goods, EC Services or Reverse Charge"`
	Items      []BillItem  `json:"items,omitempty" jsonschema:"Lines. On create, every line. On update, lines to add (no item_id) or change (with item_id); other lines are kept"`
	Attachment *Attachment `json:"attachment,omitempty" jsonschema:"A receipt or the supplier's invoice (PNG, JPEG, GIF or PDF, up to 5 MB); on update it replaces the current one"`
}

type createBillArgs struct {
	ContactID int64 `json:"contact_id" jsonschema:"The supplier (see freeagent_list_contacts view=suppliers; create one with freeagent_create_contact)"`
	billFields
	PaymentTermsDays *int           `json:"payment_terms_days,omitempty" jsonschema:"Used to work out due_on when it is omitted (default 30)"`
	Extra            map[string]any `json:"extra,omitempty" jsonschema:"Additional raw bill fields, using FreeAgent's own field names (advanced). Merged last."`
}

type updateBillArgs struct {
	BillID    int64  `json:"bill_id" jsonschema:"Bill ID (see freeagent_list_bills)"`
	ContactID *int64 `json:"contact_id,omitempty" jsonschema:"Move the bill to this supplier"`
	billFields
	RemoveItemIDs []int64        `json:"remove_item_ids,omitempty" jsonschema:"Lines to delete (needs FREEAGENT_ALLOW_DELETES=true)"`
	Changes       map[string]any `json:"changes,omitempty" jsonschema:"Raw bill fields to change, using FreeAgent's own field names (advanced)"`
}

func attachmentInfo(o Obj) any {
	if a, ok := o["attachment"].(Obj); ok {
		return fa.Compact(Obj{"attachment_id": fa.ID(a, "url"), "filename": fa.Str(a, "file_name"), "content_type": fa.Str(a, "content_type")})
	}
	if list := fa.List(o, "attachments"); len(list) > 0 {
		return mapItems(list, func(a Obj) Obj {
			return fa.Compact(Obj{"attachment_id": fa.ID(a, "url"), "filename": fa.Str(a, "file_name"), "content_type": fa.Str(a, "content_type")})
		})
	}
	return nil
}

func hasAttachment(o Obj) bool {
	return o["attachment"] != nil || len(fa.List(o, "attachments")) > 0
}

func summarizeBill(b Obj) Obj {
	var cats []string
	for _, it := range fa.List(b, "bill_items") {
		cats = append(cats, fa.RefID(it, "category"))
	}
	return fa.Compact(Obj{
		"id":          fa.ID(b, "url"),
		"reference":   fa.Str(b, "reference"),
		"contact":     fa.Str(b, "contact_name"),
		"contact_id":  fa.ID(b, "contact"),
		"dated_on":    fa.Str(b, "dated_on"),
		"due_on":      fa.Str(b, "due_on"),
		"status":      fa.Str(b, "status"),
		"currency":    fa.Str(b, "currency"),
		"total":       fa.Money(b, "total_value"),
		"vat":         fa.Money(b, "sales_tax_value"),
		"paid":        nonZero(fa.Money(b, "paid_value")),
		"due":         fa.Money(b, "due_value"),
		"paid_on":     fa.Str(b, "paid_on"),
		"categories":  uniqueStrings(cats),
		"has_receipt": hasAttachment(b),
		"project_id":  fa.ID(b, "project"),
	})
}

func summarizeBillFull(b Obj) Obj {
	out := summarizeBill(b)
	delete(out, "categories")
	set(out, "long_status", fa.Str(b, "long_status"), "net", fa.Money(b, "net_value"), "comments", fa.Str(b, "comments"),
		"ec_status", fa.Str(b, "ec_status"), "recurring", fa.Str(b, "recurring"), "attachment", attachmentInfo(b))
	out["items"] = mapItems(fa.List(b, "bill_items"), func(it Obj) Obj {
		return fa.Compact(Obj{
			"item_id": fa.ID(it, "url"), "category": fa.RefID(it, "category"), "description": fa.Str(it, "description"),
			"total": fa.Money(it, "total_value"), "total_ex_vat": fa.Money(it, "total_value_ex_tax"),
			"sales_tax_rate": fa.Get(it, "sales_tax_rate"), "vat": fa.Money(it, "sales_tax_value"), "sales_tax_status": fa.Str(it, "sales_tax_status"),
		})
	})
	return fa.Compact(out)
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// billBody builds the fields shared by creating and updating a bill.
func (c *Context) billBody(f billFields, creating bool) (Obj, error) {
	body := set(Obj{}, "reference", f.Reference, "dated_on", f.DatedOn, "due_on", f.DueOn, "currency", f.Currency,
		"comments", f.Comments, "project", c.ref("projects", f.ProjectID), "ec_status", f.ECStatus)
	var items []Obj
	incTax, exTax := false, false
	for _, it := range f.Items {
		if err := checkNominalCode(it.Category); err != nil {
			return nil, err
		}
		newLine := creating || it.ItemID == nil
		if newLine && it.Category == "" {
			return nil, errors.New("every new line needs a category (nominal code)")
		}
		if newLine && it.TotalValue == nil && it.TotalValueExTax == nil {
			return nil, errors.New("every new line needs total_value (including VAT) or total_value_ex_tax")
		}
		if it.TotalValue != nil && it.TotalValueExTax != nil {
			return nil, errors.New("give a line's total_value or total_value_ex_tax, not both")
		}
		incTax = incTax || it.TotalValue != nil
		exTax = exTax || it.TotalValueExTax != nil
		o := set(Obj{}, "category", c.categoryRef(it.Category), "description", it.Description, "total_value", it.TotalValue,
			"total_value_ex_tax", it.TotalValueExTax, "sales_tax_rate", it.SalesTaxRate, "sales_tax_status", it.SalesTaxStatus,
			"manual_sales_tax_amount", it.ManualSalesTaxAmount)
		if it.ItemID != nil && !creating {
			o["url"] = c.url("bill_items", *it.ItemID)
		}
		items = append(items, o)
	}
	if incTax && exTax {
		return nil, errors.New("give every line as total_value (including VAT) or every line as total_value_ex_tax, not a mix")
	}
	if incTax || exTax {
		body["input_total_values_inc_tax"] = incTax
	}
	if len(items) > 0 {
		body["bill_items"] = items
	}
	if f.Attachment != nil {
		att, err := f.Attachment.body(c)
		if err != nil {
			return nil, err
		}
		body["attachment"] = att
	}
	return body, nil
}

func registerBills(c *Context) {
	cl := c.Client
	views := []string{"all", "open", "overdue", "open_or_overdue", "paid", "recurring", "hire_purchase", "cis"}

	add(c, Def{
		Toolset: "bills", Name: "freeagent_list_bills", Title: "List bills",
		Description: "List bills (purchase invoices from suppliers): reference, supplier, dates, status, total, amount still due and whether a receipt is attached. Use view=open_or_overdue for what the business owes. Paged (up to 100 per page); use all=true to fetch every page.",
		Enums:       map[string][]string{"view": views},
	}, func(ctx context.Context, a listBillsArgs) (any, error) {
		q := fa.Query{"view": a.View, "contact": c.ref("contacts", a.ContactID), "project": c.ref("projects", a.ProjectID),
			"from_date": a.FromDate, "to_date": a.ToDate, "updated_since": a.UpdatedSince}
		mapFn := summarizeBill
		if a.WithItems {
			q["nested_bill_items"] = "true"
			mapFn = summarizeBillFull
		}
		if a.Raw {
			mapFn = nil
		}
		return fetchPaged(ctx, cl, "/bills", q, "bills", a.PageArgs, a.ListArgs, mapFn)
	})

	add(c, Def{
		Toolset: "bills", Name: "freeagent_get_bill", Title: "Get bill",
		Description: "Get one bill with its lines (category, amounts, VAT), status, amount due and attachment. Download the attachment with freeagent_download_attachment. raw=true returns the API object.",
	}, func(ctx context.Context, a billIDArgs) (any, error) {
		b, err := c.getRecord(ctx, path("/bills/%d", a.BillID), "bill")
		if err != nil || a.Raw {
			return b, err
		}
		return summarizeBillFull(b), nil
	})

	add(c, Def{
		Toolset: "bills", Name: "freeagent_create_bill", Title: "Create bill",
		Description: "Record a bill from a supplier: supplier, their reference, date, due date and lines (spending category, amount and VAT), optionally with the receipt or invoice attached. " +
			"Mark it paid afterwards by explaining the bank transaction that paid it (freeagent_explain_bank_transaction with paid_bill_id). " +
			"Look up the supplier (freeagent_list_contacts view=suppliers) and the category (freeagent_list_categories) first.",
		Gate:  Write,
		Enums: map[string][]string{"ec_status": ecStatuses[:4], "sales_tax_status": salesTaxStatuses},
	}, func(ctx context.Context, a createBillArgs) (any, error) {
		if len(a.Items) == 0 {
			return nil, errors.New("give at least one line in items")
		}
		if a.DatedOn == "" || a.Reference == "" {
			return nil, errors.New("give dated_on and reference (the supplier's invoice number; make one up, such as the date, if there isn't one)")
		}
		if err := c.checkFields(a.Extra); err != nil {
			return nil, err
		}
		for _, it := range a.Items {
			if it.ItemID != nil {
				return nil, errors.New("item_id is only for changing lines of an existing bill; leave it out when creating")
			}
		}
		if a.DueOn == "" {
			d, err := time.Parse(time.DateOnly, a.DatedOn)
			if err != nil {
				return nil, fmt.Errorf("dated_on %q is not a date (YYYY-MM-DD)", a.DatedOn)
			}
			days := 30
			if a.PaymentTermsDays != nil {
				days = *a.PaymentTermsDays
			}
			a.DueOn = d.AddDate(0, 0, days).Format(time.DateOnly)
		}
		body, err := c.billBody(a.billFields, true)
		if err != nil {
			return nil, err
		}
		body["contact"] = c.url("contacts", a.ContactID)
		b, err := c.create(ctx, "/bills", "bill", nil, merge(body, a.Extra))
		if err != nil {
			return nil, err
		}
		return summarizeBillFull(b), nil
	})

	add(c, Def{
		Toolset: "bills", Name: "freeagent_update_bill", Title: "Update bill",
		Description: "Change a bill. Only what you pass changes: items adds lines (no item_id) or changes them (with item_id), other lines are kept, and attachment adds or replaces the receipt.",
		Gate:        Write, Idempotent: true,
		Enums: map[string][]string{"ec_status": ecStatuses[:4], "sales_tax_status": salesTaxStatuses},
	}, func(ctx context.Context, a updateBillArgs) (any, error) {
		if len(a.RemoveItemIDs) > 0 && !c.AllowDeletes {
			return nil, errors.New("deleting lines needs FREEAGENT_ALLOW_DELETES=true")
		}
		if err := c.checkFields(a.Changes); err != nil {
			return nil, err
		}
		body, err := c.billBody(a.billFields, false)
		if err != nil {
			return nil, err
		}
		set(body, "contact", c.ref("contacts", a.ContactID))
		if len(a.RemoveItemIDs) > 0 {
			items, _ := body["bill_items"].([]Obj)
			for _, id := range a.RemoveItemIDs {
				items = append(items, Obj{"url": c.url("bill_items", id), "_destroy": 1})
			}
			body["bill_items"] = items
		}
		body = merge(body, a.Changes)
		if len(body) == 0 {
			return nil, errors.New("nothing to change")
		}
		b, err := c.update(ctx, path("/bills/%d", a.BillID), "bill", body)
		if err != nil {
			return nil, err
		}
		return summarizeBillFull(b), nil
	})

	add(c, Def{
		Toolset: "bills", Name: "freeagent_delete_bill", Title: "Delete bill",
		Description: "Delete a bill. Explanations of bank transactions that paid it must be removed first.",
		Gate:        Delete,
	}, func(ctx context.Context, a billIDArgs) (any, error) {
		if err := c.remove(ctx, path("/bills/%d", a.BillID)); err != nil {
			return nil, err
		}
		return Obj{"bill_id": a.BillID, "deleted": true}, nil
	})
}

// ---------------------------------------------------------------- expenses

type listExpensesArgs struct {
	View         string `json:"view,omitempty" jsonschema:"recent (default) or recurring"`
	FromDate     Date   `json:"from_date,omitempty" jsonschema:"Dated on or after (YYYY-MM-DD)"`
	ToDate       Date   `json:"to_date,omitempty" jsonschema:"Dated on or before (YYYY-MM-DD)"`
	UserID       *int64 `json:"user_id,omitempty" jsonschema:"Only this user's claims (filtered here; see freeagent_list_users)"`
	ProjectID    *int64 `json:"project_id,omitempty" jsonschema:"Only expenses for this project"`
	UpdatedSince string `json:"updated_since,omitempty" jsonschema:"Only expenses changed since this date or time (ISO 8601)"`
	PageArgs
	ListArgs
	Raw bool `json:"raw,omitempty" jsonschema:"Return the full objects from the API instead of compact summaries (larger)"`
}

type expenseIDArgs struct {
	ExpenseID int64 `json:"expense_id" jsonschema:"Expense ID (see freeagent_list_expenses)"`
	Raw       bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged"`
}

type expenseFields struct {
	DatedOn              Date        `json:"dated_on,omitempty" jsonschema:"Date of the expense (YYYY-MM-DD)"`
	Description          string      `json:"description,omitempty" jsonschema:"What it was for"`
	Category             string      `json:"category,omitempty" jsonschema:"Spending category nominal code, such as 285 (see freeagent_list_categories), or Mileage for a mileage claim"`
	Amount               *Money      `json:"amount,omitempty" jsonschema:"Amount spent including VAT, as a positive number (not for mileage)"`
	IsRefund             bool        `json:"is_refund,omitempty" jsonschema:"The claimant is paying money back (a refund) rather than claiming it"`
	Currency             string      `json:"currency,omitempty" jsonschema:"ISO currency code, when it was paid in a foreign currency"`
	SalesTaxRate         Rate        `json:"sales_tax_rate,omitempty" jsonschema:"VAT rate in percent, such as 20, 5 or 0 (default: the category's usual rate)"`
	SalesTaxStatus       string      `json:"sales_tax_status,omitempty" jsonschema:"TAXABLE, EXEMPT or OUT_OF_SCOPE"`
	ManualSalesTaxAmount *Money      `json:"manual_sales_tax_amount,omitempty" jsonschema:"The VAT amount on the receipt, when it differs from the rate's calculation (for foreign currency: in the company's currency)"`
	ECStatus             string      `json:"ec_status,omitempty" jsonschema:"UK/Non-EC (default), EC Goods, EC Services or Reverse Charge"`
	ReceiptReference     string      `json:"receipt_reference,omitempty" jsonschema:"Receipt number or reference"`
	ProjectID            *int64      `json:"project_id,omitempty" jsonschema:"Project the cost belongs to"`
	Mileage              *Quantity   `json:"mileage,omitempty" jsonschema:"Mileage claims: distance travelled, in the company's mileage units"`
	VehicleType          string      `json:"vehicle_type,omitempty" jsonschema:"Mileage claims: Car, Motorcycle or Bicycle"`
	EngineType           string      `json:"engine_type,omitempty" jsonschema:"Mileage claims for cars and motorcycles: Petrol (default), Diesel, LPG, Electric, Electric (Home charger) or Electric (Public charger)"`
	EngineSize           string      `json:"engine_size,omitempty" jsonschema:"Mileage claims for cars and motorcycles: engine size band (see freeagent_get_mileage_settings)"`
	ReclaimMileage       *bool       `json:"reclaim_mileage,omitempty" jsonschema:"Mileage claims: reclaim at HMRC's approved rate (default true)"`
	Attachment           *Attachment `json:"attachment,omitempty" jsonschema:"The receipt (PNG, JPEG, GIF or PDF, up to 5 MB); on update it replaces the current one"`
}

type createExpenseArgs struct {
	UserID *int64 `json:"user_id,omitempty" jsonschema:"Who paid and is claiming it (default: the logged-in user; see freeagent_list_users)"`
	expenseFields
	Extra map[string]any `json:"extra,omitempty" jsonschema:"Additional raw expense fields, using FreeAgent's own field names (advanced). Merged last."`
}

type updateExpenseArgs struct {
	ExpenseID int64  `json:"expense_id" jsonschema:"Expense ID (see freeagent_list_expenses)"`
	UserID    *int64 `json:"user_id,omitempty" jsonschema:"Move the claim to this user"`
	expenseFields
	Changes map[string]any `json:"changes,omitempty" jsonschema:"Raw expense fields to change, using FreeAgent's own field names (advanced)"`
}

func summarizeExpense(e Obj) Obj {
	category := fa.RefID(e, "category")
	if !strings.HasPrefix(fa.Str(e, "category"), "http") {
		category = fa.Str(e, "category") // "Mileage"
	}
	gross, hasGross := fa.Num(e, "gross_value")
	out := fa.Compact(Obj{
		"id":          fa.ID(e, "url"),
		"dated_on":    fa.Str(e, "dated_on"),
		"user_id":     fa.ID(e, "user"),
		"category":    category,
		"description": fa.Str(e, "description"),
		"currency":    fa.Str(e, "currency"),
		"mileage":     fa.Get(e, "mileage"),
		"vehicle":     fa.Str(e, "vehicle_type"),
		"has_receipt": hasAttachment(e),
		"rebilled":    fa.Str(e, "rebilled_on_invoice") != "",
		"project_id":  fa.ID(e, "project"),
		"recurring":   fa.Str(e, "recurring"),
	})
	if hasGross {
		// FreeAgent records money claimed by the user as a negative gross value.
		out["amount"] = fa.Round(-gross)
		if gross > 0 {
			out["refund"] = true
		}
	}
	if v, ok := fa.Num(e, "sales_tax_value"); ok && v != 0 {
		out["vat"] = fa.Round(-v)
	}
	return out
}

// expenseBody builds the fields shared by creating and updating an expense.
func (c *Context) expenseBody(f expenseFields) (Obj, error) {
	mileage := strings.EqualFold(f.Category, "mileage")
	if !mileage {
		if err := checkNominalCode(f.Category); err != nil {
			return nil, err
		}
	}
	body := set(Obj{}, "dated_on", f.DatedOn, "description", f.Description, "currency", f.Currency,
		"sales_tax_rate", f.SalesTaxRate, "sales_tax_status", f.SalesTaxStatus, "manual_sales_tax_amount", f.ManualSalesTaxAmount,
		"ec_status", f.ECStatus, "receipt_reference", f.ReceiptReference, "project", c.ref("projects", f.ProjectID))
	switch {
	case mileage:
		body["category"] = "Mileage"
	case f.Category != "":
		body["category"] = c.categoryRef(f.Category)
	}
	if f.Amount != nil {
		if mileage {
			return nil, errors.New("mileage claims are worked out from mileage, vehicle_type and engine; leave amount out")
		}
		amt := strings.TrimPrefix(string(*f.Amount), "-")
		if !f.IsRefund {
			amt = "-" + amt // FreeAgent records money claimed by the user as negative
		}
		body["gross_value"] = amt
	}
	if mileage || f.Mileage != nil || f.VehicleType != "" {
		set(body, "mileage", f.Mileage, "vehicle_type", f.VehicleType, "engine_type", f.EngineType, "engine_size", f.EngineSize)
		if f.ReclaimMileage != nil {
			body["reclaim_mileage"] = map[bool]int{true: 1, false: 0}[*f.ReclaimMileage]
		}
	}
	if f.Attachment != nil {
		att, err := f.Attachment.body(c)
		if err != nil {
			return nil, err
		}
		body["attachment"] = att
	}
	return body, nil
}

var expenseEnums = map[string][]string{
	"view": {"recent", "recurring"}, "ec_status": ecStatuses[:4], "sales_tax_status": salesTaxStatuses,
	"vehicle_type": {"Car", "Motorcycle", "Bicycle"},
	"engine_type":  {"Petrol", "Diesel", "LPG", "Electric", "Electric (Home charger)", "Electric (Public charger)"},
}

func registerExpenses(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "expenses", Name: "freeagent_list_expenses", Title: "List expenses",
		Description: "List out-of-pocket expenses: costs a director or employee paid personally and claims back, including mileage. amount is what was spent (positive), and has_receipt shows whether a receipt is attached. " +
			"Supplier bills are separate (freeagent_list_bills), as is spending straight from a business bank account (explained bank transactions). Paged (up to 100 per page); use all=true to fetch every page.",
		Enums: map[string][]string{"view": {"recent", "recurring"}},
	}, func(ctx context.Context, a listExpensesArgs) (any, error) {
		q := fa.Query{"view": a.View, "from_date": a.FromDate, "to_date": a.ToDate, "project": c.ref("projects", a.ProjectID), "updated_since": a.UpdatedSince}
		mapFn := summarizeExpense
		if a.Raw {
			mapFn = nil
		}
		if a.UserID == nil {
			return fetchPaged(ctx, cl, "/expenses", q, "expenses", a.PageArgs, a.ListArgs, mapFn)
		}
		user := c.url("users", *a.UserID)
		pa := a.PageArgs
		pa.All = true
		pa.MaxItems = fetchCap(a.Limit, true)
		res, all, err := fetchPages(ctx, cl, "/expenses", q, "expenses", pa)
		if err != nil {
			return nil, err
		}
		var items []Obj
		for _, e := range all {
			if fa.Str(e, "user") == user {
				if mapFn != nil {
					e = mapFn(e)
				}
				items = append(items, e)
			}
		}
		out := a.result(items)
		if res["truncated"] != nil {
			out["note"] = res["note"]
		}
		return out, nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "freeagent_get_expense", Title: "Get expense",
		Description: "Get one expense claim, including VAT, mileage details and its receipt (download it with freeagent_download_attachment). raw=true returns the API object.",
	}, func(ctx context.Context, a expenseIDArgs) (any, error) {
		e, err := c.getRecord(ctx, path("/expenses/%d", a.ExpenseID), "expense")
		if err != nil || a.Raw {
			return e, err
		}
		out := summarizeExpense(e)
		set(out, "receipt_reference", fa.Str(e, "receipt_reference"), "sales_tax_rate", fa.Get(e, "sales_tax_rate"),
			"sales_tax_status", fa.Str(e, "sales_tax_status"), "ec_status", fa.Str(e, "ec_status"), "engine_type", fa.Str(e, "engine_type"),
			"engine_size", fa.Str(e, "engine_size"), "attachment", attachmentInfo(e))
		return fa.Compact(out), nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "freeagent_create_expense", Title: "Create expense",
		Description: "Record an out-of-pocket expense that someone paid personally and is claiming back: date, description, spending category, amount spent (positive) and VAT, optionally with the receipt. " +
			"For mileage, set category=Mileage with mileage and vehicle_type instead of amount. Don't use this for supplier bills (freeagent_create_bill) or for spending from a business bank account (explain the bank transaction instead).",
		Gate:  Write,
		Enums: expenseEnums,
	}, func(ctx context.Context, a createExpenseArgs) (any, error) {
		if a.DatedOn == "" || a.Category == "" || a.Description == "" {
			return nil, errors.New("give dated_on, category and description")
		}
		mileage := strings.EqualFold(a.Category, "mileage")
		if mileage && (a.Mileage == nil || a.VehicleType == "") {
			return nil, errors.New("mileage claims need mileage and vehicle_type")
		}
		if !mileage && a.Amount == nil {
			return nil, errors.New("give amount (what was spent, including VAT)")
		}
		if err := c.checkFields(a.Extra); err != nil {
			return nil, err
		}
		body, err := c.expenseBody(a.expenseFields)
		if err != nil {
			return nil, err
		}
		if mileage && a.ReclaimMileage == nil {
			body["reclaim_mileage"] = 1
		}
		if a.UserID != nil {
			body["user"] = c.url("users", *a.UserID)
		} else {
			var me Obj
			if err := cl.Get(ctx, "/users/me", nil, &me); err != nil {
				return nil, fmt.Errorf("could not look up the logged-in user to claim the expense (pass user_id): %w", err)
			}
			body["user"] = fa.Str(me, "user", "url")
		}
		e, err := c.create(ctx, "/expenses", "expense", nil, merge(body, a.Extra))
		if err != nil {
			return nil, err
		}
		return summarizeExpense(e), nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "freeagent_update_expense", Title: "Update expense",
		Description: "Change an expense claim. Only the fields you pass change; attachment adds or replaces the receipt.",
		Gate:        Write, Idempotent: true,
		Enums: expenseEnums,
	}, func(ctx context.Context, a updateExpenseArgs) (any, error) {
		if err := c.checkFields(a.Changes); err != nil {
			return nil, err
		}
		body, err := c.expenseBody(a.expenseFields)
		if err != nil {
			return nil, err
		}
		set(body, "user", c.ref("users", a.UserID))
		body = merge(body, a.Changes)
		if len(body) == 0 {
			return nil, errors.New("nothing to change")
		}
		e, err := c.update(ctx, path("/expenses/%d", a.ExpenseID), "expense", body)
		if err != nil {
			return nil, err
		}
		return summarizeExpense(e), nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "freeagent_delete_expense", Title: "Delete expense",
		Description: "Delete an expense claim.",
		Gate:        Delete,
	}, func(ctx context.Context, a expenseIDArgs) (any, error) {
		if err := c.remove(ctx, path("/expenses/%d", a.ExpenseID)); err != nil {
			return nil, err
		}
		return Obj{"expense_id": a.ExpenseID, "deleted": true}, nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "freeagent_get_mileage_settings", Title: "Get mileage settings",
		Description: "Get FreeAgent's mileage rates and the engine types and sizes allowed for each period, for filling in mileage claims.",
	}, func(ctx context.Context, _ NoArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/expenses/mileage_settings", nil, &res); err != nil {
			return nil, err
		}
		return res["mileage_settings"], nil
	})
}

// ---------------------------------------------------------------- attachments

type downloadAttachmentArgs struct {
	AttachmentID int64  `json:"attachment_id" jsonschema:"Attachment ID (from the attachment of a bill, expense or bank transaction explanation)"`
	SaveTo       string `json:"save_to,omitempty" jsonschema:"Also save the file in the server's FREEAGENT_FILES_DIR: a directory (the file keeps its name) or a file path, absolute or relative to it. Existing files are never overwritten. Only works when the server sets FREEAGENT_FILES_DIR"`
}

// registerAttachments adds the attachment tools to the first enabled toolset that has attachments.
func registerAttachments(c *Context) {
	cl := c.Client
	toolset := ""
	for _, ts := range []string{"bills", "expenses", "banking"} {
		if c.Toolsets[ts] {
			toolset = ts
			break
		}
	}
	if toolset == "" {
		return
	}

	add(c, Def{
		Toolset: toolset, Name: "freeagent_download_attachment", Title: "Download attachment",
		Description: "Download a receipt or other file attached to a bill, expense or bank transaction explanation. Images come back inline so you can read them; PDFs as an embedded resource. Use save_to to also write it to disk (when the server sets FREEAGENT_FILES_DIR).",
		ReadOnly:    c.downloadReadOnly(),
	}, func(ctx context.Context, a downloadAttachmentArgs) (any, error) {
		att, err := c.getRecord(ctx, path("/attachments/%d", a.AttachmentID), "attachment")
		if err != nil {
			return nil, err
		}
		f, err := cl.DownloadSigned(ctx, fa.Str(att, "content_src"))
		if err != nil {
			return nil, err
		}
		if ct := fa.Str(att, "content_type"); ct != "" {
			f.ContentType = ct
		}
		name := or(fa.Str(att, "file_name"), fmt.Sprintf("attachment-%d", a.AttachmentID))
		return fileResult(c, f, name, fmt.Sprintf("freeagent://attachments/%d", a.AttachmentID), a.SaveTo)
	})

	add(c, Def{
		Toolset: toolset, Name: "freeagent_delete_attachment", Title: "Delete attachment",
		Description: "Delete a file attached to a bill, expense or bank transaction explanation.",
		Gate:        Delete,
	}, func(ctx context.Context, a struct {
		AttachmentID int64 `json:"attachment_id" jsonschema:"Attachment ID"`
	}) (any, error) {
		if err := c.remove(ctx, path("/attachments/%d", a.AttachmentID)); err != nil {
			return nil, err
		}
		return Obj{"attachment_id": a.AttachmentID, "deleted": true}, nil
	})
}
