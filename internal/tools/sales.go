package tools

// Sales documents: invoices, credit notes and estimates share most of their shape in
// FreeAgent (a contact, dated lines with VAT, transitions between statuses, a PDF and an
// email), so their tools are built from one description of each.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

// salesDoc describes one kind of sales document.
type salesDoc struct {
	toolset  string
	resource string // URL path and list key, such as "invoices"
	key      string // object key, such as "invoice"
	noun     string // "invoice"
	nounPl   string // "invoices"
	itemsKey string // "invoice_items"
	nested   string // query parameter that embeds items in list results
	idArg    string // "invoice_id"
	views    []string
	// transitions maps the status argument to the transition path, such as sent -> mark_as_sent.
	transitions map[string]string
	// emailTransitions are transitions that make FreeAgent email the customer.
	emailTransitions map[string]bool
	itemTypes        []string
}

var invoiceDoc = salesDoc{
	toolset: "invoices", resource: "invoices", key: "invoice", noun: "invoice", nounPl: "invoices",
	itemsKey: "invoice_items", nested: "nested_invoice_items", idArg: "invoice_id",
	views:            []string{"all", "recent_open_or_overdue", "open", "overdue", "open_or_overdue", "draft", "paid", "scheduled_to_email", "thank_you_emails", "reminder_emails", "last_3_months", "last_6_months", "last_12_months"},
	transitions:      map[string]string{"sent": "mark_as_sent", "draft": "mark_as_draft", "cancelled": "mark_as_cancelled", "scheduled": "mark_as_scheduled"},
	emailTransitions: map[string]bool{"scheduled": true},
	itemTypes:        []string{"Hours", "Days", "Weeks", "Months", "Years", "Products", "Services", "Training", "Expenses", "Comment", "Bills", "Discount", "Credit", "VAT", "Stock"},
}

var creditNoteDoc = salesDoc{
	toolset: "invoices", resource: "credit_notes", key: "credit_note", noun: "credit note", nounPl: "credit notes",
	itemsKey: "credit_note_items", nested: "nested_credit_note_items", idArg: "credit_note_id",
	views:       []string{"all", "recent_open_or_overdue", "open", "overdue", "open_or_overdue", "draft", "refunded", "last_3_months", "last_6_months", "last_12_months"},
	transitions: map[string]string{"sent": "mark_as_sent", "draft": "mark_as_draft"},
	itemTypes:   []string{"Hours", "Days", "Weeks", "Months", "Years", "Products", "Services", "Training", "Expenses", "Comment", "Bills", "Discount", "Credit", "VAT"},
}

var estimateDoc = salesDoc{
	toolset: "estimates", resource: "estimates", key: "estimate", noun: "estimate", nounPl: "estimates",
	itemsKey: "estimate_items", nested: "nested_estimate_items", idArg: "estimate_id",
	views:       []string{"all", "recent", "draft", "non_draft", "sent", "approved", "rejected", "invoiced"},
	transitions: map[string]string{"sent": "mark_as_sent", "draft": "mark_as_draft", "approved": "mark_as_approved", "rejected": "mark_as_rejected"},
	itemTypes:   []string{"Hours", "Days", "Weeks", "Months", "Years", "-no unit-", "Products", "Services", "Training", "Expenses", "Comments", "Bills", "Discount", "Credit"},
}

var salesTaxStatuses = []string{"TAXABLE", "EXEMPT", "OUT_OF_SCOPE"}
var ecStatuses = []string{"UK/Non-EC", "EC Goods", "EC Services", "Reverse Charge", "EC VAT MOSS"}

// SalesItem is one line of an invoice, credit note or estimate.
type SalesItem struct {
	ItemID         *int64   `json:"item_id,omitempty" jsonschema:"Only when updating: the ID of an existing line to change (see the get tool); leave out to add a new line"`
	Description    string   `json:"description,omitempty" jsonschema:"What was sold, for example Consulting services"`
	Price          *Money   `json:"price,omitempty" jsonschema:"Unit price excluding VAT, for example 450.00"`
	Quantity       Quantity `json:"quantity,omitempty" jsonschema:"Quantity, for example 5 days (default 1 for new lines)"`
	ItemType       string   `json:"item_type,omitempty" jsonschema:"Unit, such as Hours, Days, Products or Services (blank for no unit)"`
	SalesTaxRate   Rate     `json:"sales_tax_rate,omitempty" jsonschema:"VAT rate in percent, such as 20, 5 or 0"`
	SalesTaxStatus string   `json:"sales_tax_status,omitempty" jsonschema:"TAXABLE (default), EXEMPT or OUT_OF_SCOPE"`
	Category       string   `json:"category,omitempty" jsonschema:"Income category nominal code (default 001 Sales; see freeagent_list_categories group=income)"`
}

func (d salesDoc) itemBody(c *Context, it SalesItem, creating bool) (Obj, error) {
	if err := checkNominalCode(it.Category); err != nil {
		return nil, err
	}
	itemType := it.ItemType
	if d.key == "estimate" {
		switch itemType {
		case "":
			itemType = "-no unit-"
		case "Comment":
			itemType = "Comments"
		}
	} else if itemType == "Comments" {
		itemType = "Comment"
	}
	o := set(Obj{}, "description", it.Description, "price", it.Price, "quantity", it.Quantity,
		"sales_tax_rate", it.SalesTaxRate, "sales_tax_status", it.SalesTaxStatus, "category", c.categoryRef(it.Category))
	if creating || it.ItemType != "" {
		o["item_type"] = itemType
	}
	if creating || it.ItemID == nil {
		if it.Description == "" {
			return nil, errors.New("every new line needs a description")
		}
		if it.Price == nil && itemType != "Comment" && itemType != "Comments" {
			return nil, fmt.Errorf("the line %q needs a price", it.Description)
		}
		if it.Quantity == "" {
			o["quantity"] = "1"
		}
	}
	return o, nil
}

func summarizeSalesDoc(d salesDoc) func(Obj) Obj {
	return func(i Obj) Obj {
		currency := fa.Str(i, "currency")
		return fa.Compact(Obj{
			"id":          fa.ID(i, "url"),
			"reference":   fa.Str(i, "reference"),
			"contact":     fa.Str(i, "contact_name"),
			"contact_id":  fa.ID(i, "contact"),
			"project_id":  fa.ID(i, "project"),
			"dated_on":    fa.Str(i, "dated_on"),
			"due_on":      fa.Str(i, "due_on"),
			"status":      fa.Str(i, "status"),
			"long_status": fa.Str(i, "long_status"),
			"type":        fa.Str(i, "estimate_type"),
			"currency":    currency,
			"net":         fa.Money(i, "net_value"),
			"vat":         fa.Money(i, "sales_tax_value"),
			"total":       fa.Money(i, "total_value"),
			"paid":        nonZero(fa.Money(i, "paid_value")),
			"refunded":    nonZero(fa.Money(i, "refunded_value")),
			"due":         fa.Money(i, "due_value"),
			"paid_on":     fa.Str(i, "paid_on"),
			"invoice_id":  fa.ID(i, "invoice"),
		})
	}
}

func summarizeSalesDocFull(d salesDoc, i Obj) Obj {
	out := summarizeSalesDoc(d)(i)
	set(out, "payment_terms_days", fa.Get(i, "payment_terms_in_days"), "po_reference", fa.Str(i, "po_reference"),
		"comments", fa.Str(i, "comments"), "notes", fa.Str(i, "notes"), "ec_status", fa.Str(i, "ec_status"),
		"discount_percent", fa.Get(i, "discount_percent"), "client_contact_name", fa.Str(i, "client_contact_name"),
		"bank_account_id", fa.ID(i, "bank_account"), "written_off_date", fa.Str(i, "written_off_date"),
		"recurring_invoice_id", fa.ID(i, "recurring_invoice"), "payment_url", fa.Str(i, "payment_url"))
	if items := fa.List(i, d.itemsKey); len(items) > 0 {
		out["items"] = mapItems(items, func(it Obj) Obj {
			return fa.Compact(Obj{
				"item_id": fa.ID(it, "url"), "description": fa.Str(it, "description"), "quantity": fa.Get(it, "quantity"),
				"item_type": fa.Str(it, "item_type"), "price": fa.Money(it, "price"), "sales_tax_rate": fa.Get(it, "sales_tax_rate"),
				"sales_tax_status": fa.Str(it, "sales_tax_status"), "category": fa.RefID(it, "category"),
			})
		})
	}
	return fa.Compact(out)
}

type salesListArgs struct {
	View         string `json:"view,omitempty" jsonschema:"Which records (default all); see the enum"`
	ContactID    *int64 `json:"contact_id,omitempty" jsonschema:"Only this contact's records (see freeagent_list_contacts)"`
	ProjectID    *int64 `json:"project_id,omitempty" jsonschema:"Only this project's records"`
	FromDate     Date   `json:"from_date,omitempty" jsonschema:"Dated on or after (YYYY-MM-DD); estimates only, for others use view=last_N_months"`
	ToDate       Date   `json:"to_date,omitempty" jsonschema:"Dated on or before (YYYY-MM-DD); estimates only"`
	UpdatedSince string `json:"updated_since,omitempty" jsonschema:"Only records changed since this date or time (ISO 8601)"`
	Sort         string `json:"sort,omitempty" jsonschema:"created_at (default) or updated_at; prefix with - for descending"`
	WithItems    bool   `json:"with_items,omitempty" jsonschema:"Include each record's lines (implies raw output for the lines)"`
	PageArgs
	ListArgs
	Raw bool `json:"raw,omitempty" jsonschema:"Return the full objects from the API instead of compact summaries (larger)"`
}

type salesIDArgs struct {
	ID  int64 `json:"id" jsonschema:"The record's ID (see the list tool); not its reference"`
	Raw bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged"`
}

type salesFields struct {
	DatedOn           Date        `json:"dated_on,omitempty" jsonschema:"Date (YYYY-MM-DD)"`
	DueOn             Date        `json:"due_on,omitempty" jsonschema:"Due date (YYYY-MM-DD); worked out from the payment terms when omitted"`
	PaymentTermsDays  *int        `json:"payment_terms_in_days,omitempty" jsonschema:"Payment terms in days (0 means due on receipt)"`
	Reference         string      `json:"reference,omitempty" jsonschema:"Reference: required for estimates; invoices and credit notes default to the next number in FreeAgent's sequence"`
	Currency          string      `json:"currency,omitempty" jsonschema:"ISO currency code, such as GBP, EUR or USD (default: the company's currency)"`
	ProjectID         *int64      `json:"project_id,omitempty" jsonschema:"Project this relates to (see freeagent_list_projects)"`
	Comments          *string     `json:"comments,omitempty" jsonschema:"Additional text printed on the document (for estimates, the notes)"`
	POReference       *string     `json:"po_reference,omitempty" jsonschema:"The customer's purchase order reference"`
	DiscountPercent   *Money      `json:"discount_percent,omitempty" jsonschema:"Discount in percent"`
	ClientContactName *string     `json:"client_contact_name,omitempty" jsonschema:"Name of the person at the customer it is addressed to"`
	ECStatus          string      `json:"ec_status,omitempty" jsonschema:"VAT treatment for sales abroad: UK/Non-EC (default), EC Goods, EC Services, Reverse Charge or EC VAT MOSS"`
	PlaceOfSupply     string      `json:"place_of_supply,omitempty" jsonschema:"Country of supply, for EC VAT MOSS"`
	BankAccountID     *int64      `json:"bank_account_id,omitempty" jsonschema:"Bank account whose details are shown for payment (see freeagent_list_bank_accounts)"`
	Items             []SalesItem `json:"items,omitempty" jsonschema:"Lines. On create, every line. On update, lines to add (no item_id) or change (with item_id); other lines are kept"`
}

type createSalesArgs struct {
	ContactID int64 `json:"contact_id" jsonschema:"The customer (see freeagent_list_contacts; create one with freeagent_create_contact)"`
	salesFields
	EstimateType string         `json:"estimate_type,omitempty" jsonschema:"Estimates only: Estimate (default), Quote or Proposal"`
	Extra        map[string]any `json:"extra,omitempty" jsonschema:"Additional raw fields, using FreeAgent's own field names (advanced). Merged last."`
}

type updateSalesArgs struct {
	ID        int64  `json:"id" jsonschema:"The record's ID (see the list tool)"`
	ContactID *int64 `json:"contact_id,omitempty" jsonschema:"Move it to this customer"`
	salesFields
	RemoveItemIDs []int64        `json:"remove_item_ids,omitempty" jsonschema:"Lines to delete (needs FREEAGENT_ALLOW_DELETES=true)"`
	Changes       map[string]any `json:"changes,omitempty" jsonschema:"Raw fields to change, using FreeAgent's own field names (advanced)"`
}

type markSalesArgs struct {
	ID     int64  `json:"id" jsonschema:"The record's ID (see the list tool)"`
	Status string `json:"status" jsonschema:"The status to move it to"`
}

type emailSalesArgs struct {
	ID          int64  `json:"id" jsonschema:"The record's ID (see the list tool)"`
	To          string `json:"to,omitempty" jsonschema:"Recipient email address(es), comma-separated (default: the contact's billing or main email)"`
	From        string `json:"from,omitempty" jsonschema:"Sender: the email address of a FreeAgent user, optionally as Name <email> (default: FreeAgent's default sender)"`
	Subject     string `json:"subject,omitempty" jsonschema:"Email subject"`
	Body        string `json:"body,omitempty" jsonschema:"Email message; FreeAgent attaches the PDF and adds a link"`
	UseTemplate bool   `json:"use_template,omitempty" jsonschema:"Use the email template set up in FreeAgent instead of subject and body"`
	CopyToSelf  *bool  `json:"email_to_sender,omitempty" jsonschema:"Also send a copy to the sender (FreeAgent's default is true)"`
}

type downloadSalesPDFArgs struct {
	ID     int64  `json:"id" jsonschema:"The record's ID (see the list tool)"`
	SaveTo string `json:"save_to,omitempty" jsonschema:"Also save the file in the server's FREEAGENT_FILES_DIR: a directory (the file keeps its name) or a file path, absolute or relative to it. Existing files are never overwritten. Only works when the server sets FREEAGENT_FILES_DIR"`
}

// body builds the fields shared by create and update.
func (d salesDoc) body(c *Context, f salesFields, creating bool) (Obj, error) {
	body := set(Obj{}, "dated_on", f.DatedOn, "due_on", f.DueOn, "payment_terms_in_days", f.PaymentTermsDays,
		"reference", f.Reference, "currency", f.Currency, "project", c.ref("projects", f.ProjectID),
		"po_reference", f.POReference, "discount_percent", f.DiscountPercent, "client_contact_name", f.ClientContactName,
		"ec_status", f.ECStatus, "place_of_supply", f.PlaceOfSupply)
	if f.Comments != nil {
		if d.key == "estimate" {
			body["notes"] = *f.Comments
		} else {
			body["comments"] = *f.Comments
		}
	}
	if f.BankAccountID != nil && d.key != "estimate" {
		body["bank_account"] = c.ref("bank_accounts", f.BankAccountID)
	}
	if d.key != "estimate" || creating {
		var items []Obj
		for _, it := range f.Items {
			o, err := d.itemBody(c, it, creating)
			if err != nil {
				return nil, err
			}
			if it.ItemID != nil && !creating {
				o["id"] = *it.ItemID
			}
			items = append(items, o)
		}
		if len(items) > 0 {
			body[d.itemsKey] = items
		}
	}
	return body, nil
}

func registerSalesDoc(c *Context, d salesDoc, extra string) {
	cl := c.Client
	prefix := "freeagent_"
	single := strings.ReplaceAll(d.noun, " ", "_")
	plural := strings.ReplaceAll(d.nounPl, " ", "_")
	recordPath := func(id int64) string { return path("/%s/%d", d.resource, id) }
	summarize := summarizeSalesDoc(d)

	add(c, Def{
		Toolset: d.toolset, Name: prefix + "list_" + plural, Title: "List " + d.nounPl,
		Description: fmt.Sprintf("List %s: reference, customer, dates, status and amounts (net, VAT, total and still due). Filter by view (for example open_or_overdue or draft), customer or project. Paged (up to 100 per page); use all=true to fetch every page.%s", d.nounPl, extra),
		Enums:       map[string][]string{"view": d.views},
	}, func(ctx context.Context, a salesListArgs) (any, error) {
		q := fa.Query{"view": a.View, "contact": c.ref("contacts", a.ContactID), "project": c.ref("projects", a.ProjectID),
			"updated_since": a.UpdatedSince, "sort": a.Sort}
		if d.key == "estimate" {
			q["from_date"], q["to_date"] = a.FromDate, a.ToDate
		} else if a.FromDate != "" || a.ToDate != "" {
			return nil, fmt.Errorf("FreeAgent can't filter %s by date; use view=last_3_months (or last_6_months, last_12_months) and search", d.nounPl)
		}
		mapFn := summarize
		if a.WithItems {
			q[d.nested] = "true"
			mapFn = func(i Obj) Obj { return summarizeSalesDocFull(d, i) }
		}
		if a.Raw {
			mapFn = nil
		}
		return fetchPaged(ctx, cl, "/"+d.resource, q, d.resource, a.PageArgs, a.ListArgs, mapFn)
	})

	add(c, Def{
		Toolset: d.toolset, Name: prefix + "get_" + single, Title: "Get " + d.noun,
		Description: fmt.Sprintf("Get one %s with its lines, VAT, payment terms and status. raw=true returns the API object.", d.noun),
	}, func(ctx context.Context, a salesIDArgs) (any, error) {
		o, err := c.getRecord(ctx, recordPath(a.ID), d.key)
		if err != nil || a.Raw {
			return o, err
		}
		return summarizeSalesDocFull(d, o), nil
	})

	createDesc := fmt.Sprintf("Create a draft %s for a customer: date, lines (description, unit price excluding VAT, quantity, unit and VAT rate) and payment terms. ", d.noun)
	switch d.key {
	case "invoice":
		createDesc += "It stays a draft until marked as sent (freeagent_mark_invoice status=sent), which posts it to the accounts. Look up the customer (freeagent_list_contacts) and check the company's VAT registration (freeagent_get_company) first."
	case "credit_note":
		createDesc += "Lines are credits, so give negative prices (for example -100.00 to credit 100.00). It stays a draft until marked as sent."
	case "estimate":
		createDesc += "It stays a draft until marked as sent; once approved it can be turned into an invoice with freeagent_convert_estimate_to_invoice."
	}
	add(c, Def{
		Toolset: d.toolset, Name: prefix + "create_" + single, Title: "Create " + d.noun,
		Description: createDesc,
		Gate:        Write,
		Enums: map[string][]string{"ec_status": ecStatuses, "estimate_type": {"Estimate", "Quote", "Proposal"},
			"item_type": d.itemTypes, "sales_tax_status": salesTaxStatuses},
	}, func(ctx context.Context, a createSalesArgs) (any, error) {
		if len(a.Items) == 0 {
			return nil, errors.New("give at least one line in items")
		}
		if a.DatedOn == "" {
			return nil, errors.New("give dated_on")
		}
		if err := c.checkFields(a.Extra); err != nil {
			return nil, err
		}
		for _, it := range a.Items {
			if it.ItemID != nil {
				return nil, errors.New("item_id is only for changing lines of an existing record; leave it out when creating")
			}
		}
		body, err := d.body(c, a.salesFields, true)
		if err != nil {
			return nil, err
		}
		body["contact"] = c.url("contacts", a.ContactID)
		if d.key == "estimate" {
			// FreeAgent requires these for estimates.
			if a.Reference == "" {
				// FreeAgent numbers invoices itself, but an estimate's reference is required.
				return nil, errors.New("estimates need a reference, such as EST-001 (see freeagent_list_estimates for the last one used)")
			}
			body["status"] = "Draft"
			body["estimate_type"] = or(a.EstimateType, "Estimate")
			if _, ok := body["currency"]; !ok {
				var co Obj
				if err := cl.Get(ctx, "/company", nil, &co); err == nil {
					body["currency"] = or(fa.Str(co, "company", "currency"), "GBP")
				}
			}
		} else if a.PaymentTermsDays == nil {
			// Required: use the customer's default terms, or 30 days.
			terms := any(30)
			var ct Obj
			if err := cl.Get(ctx, path("/contacts/%d", a.ContactID), nil, &ct); err == nil {
				if v := fa.Get(ct, "contact", "default_payment_terms_in_days"); v != nil {
					terms = v
				}
			}
			body["payment_terms_in_days"] = terms
		}
		created, err := c.create(ctx, "/"+d.resource, d.key, nil, merge(body, a.Extra))
		if err != nil {
			return nil, err
		}
		return summarizeSalesDocFull(d, created), nil
	})

	updateDesc := fmt.Sprintf("Change a %s. Only what you pass changes: items adds lines (no item_id) or changes them (with item_id), and other lines are kept. ", d.noun)
	if d.key == "estimate" {
		updateDesc = "Change an estimate. Only what you pass changes: items adds lines (no item_id) or changes them (with item_id), and other lines are kept. "
	}
	updateDesc += "FreeAgent may refuse changes to a document that has been sent or paid; mark it as draft first if needed."
	add(c, Def{
		Toolset: d.toolset, Name: prefix + "update_" + single, Title: "Update " + d.noun,
		Description: updateDesc,
		Gate:        Write, Idempotent: true,
		Enums: map[string][]string{"ec_status": ecStatuses, "item_type": d.itemTypes, "sales_tax_status": salesTaxStatuses},
	}, func(ctx context.Context, a updateSalesArgs) (any, error) {
		if len(a.RemoveItemIDs) > 0 && !c.AllowDeletes {
			return nil, errors.New("deleting lines needs FREEAGENT_ALLOW_DELETES=true")
		}
		if err := c.checkFields(a.Changes); err != nil {
			return nil, err
		}
		body, err := d.body(c, a.salesFields, false)
		if err != nil {
			return nil, err
		}
		set(body, "contact", c.ref("contacts", a.ContactID))
		if d.key != "estimate" {
			items, _ := body[d.itemsKey].([]Obj)
			for _, id := range a.RemoveItemIDs {
				items = append(items, Obj{"id": id, "_destroy": 1})
			}
			if len(items) > 0 {
				body[d.itemsKey] = items
			}
		}
		body = merge(body, a.Changes)
		estimateItems := d.key == "estimate" && (len(a.Items) > 0 || len(a.RemoveItemIDs) > 0)
		if len(body) == 0 && !estimateItems {
			return nil, errors.New("nothing to change")
		}
		var updated Obj
		if len(body) > 0 {
			if updated, err = c.update(ctx, recordPath(a.ID), d.key, body); err != nil && (!estimateItems || !isDryRunErr(err)) {
				return nil, err
			}
			// In a dry run the line changes are previewed too, so the user sees all of them.
		}
		if estimateItems {
			// Estimate lines have their own endpoints.
			for _, it := range a.Items {
				o, err := d.itemBody(c, it, false)
				if err != nil {
					return nil, err
				}
				if it.ItemID != nil {
					err = cl.Put(ctx, path("/estimate_items/%d", *it.ItemID), nil, Obj{"estimate_item": o}, nil)
				} else {
					err = cl.Post(ctx, "/estimate_items", nil, Obj{"estimate": c.url("estimates", a.ID), "estimate_item": o}, nil)
				}
				if err != nil && !isDryRunErr(err) {
					return nil, err
				}
			}
			for _, id := range a.RemoveItemIDs {
				if err := cl.Delete(ctx, path("/estimate_items/%d", id), nil, nil); err != nil && !isDryRunErr(err) {
					return nil, err
				}
			}
			if updated, err = c.getRecord(ctx, recordPath(a.ID), d.key); err != nil {
				return Obj{"id": a.ID, "updated": true}, nil
			}
		}
		return summarizeSalesDocFull(d, updated), nil
	})

	statuses := make([]string, 0, len(d.transitions))
	for _, s := range []string{"sent", "draft", "approved", "rejected", "cancelled", "scheduled"} {
		if _, ok := d.transitions[s]; ok && (!d.emailTransitions[s] || c.AllowEmail) {
			statuses = append(statuses, s)
		}
	}
	markDesc := fmt.Sprintf("Change a %s's status: %s. ", d.noun, strings.Join(statuses, ", "))
	switch d.key {
	case "invoice":
		markDesc += "sent marks a draft as sent and posts it to the accounts (it does not email anyone" + c.ifTool("freeagent_email_invoice", "; use freeagent_email_invoice for that") + "), and also re-opens a cancelled invoice. draft takes it back to draft. cancelled writes off an unpaid, overdue invoice as a bad debt."
		if c.AllowEmail {
			markDesc += " scheduled has FreeAgent email it to the customer on its date (confirm with the user first)."
		}
	case "estimate":
		markDesc += "Use approved or rejected to record the customer's answer."
	default:
		markDesc += "sent marks it as sent and posts it to the accounts (no email is sent); draft takes it back to draft."
	}
	add(c, Def{
		Toolset: d.toolset, Name: prefix + "mark_" + single, Title: "Change " + d.noun + " status",
		Description: markDesc,
		Gate:        Write, Destructive: boolPtr(d.key == "invoice"),
		Enums: map[string][]string{"status": statuses},
	}, func(ctx context.Context, a markSalesArgs) (any, error) {
		t, ok := d.transitions[a.Status]
		if !ok {
			return nil, fmt.Errorf("status must be one of %s", strings.Join(statuses, ", "))
		}
		if d.emailTransitions[a.Status] && !c.AllowEmail {
			return nil, fmt.Errorf("status %s makes FreeAgent email the customer, which needs FREEAGENT_ALLOW_EMAIL=true", a.Status)
		}
		if err := cl.Put(ctx, path("/%s/%d/transitions/%s", d.resource, a.ID, t), nil, nil, nil); err != nil {
			return nil, err
		}
		o, err := c.getRecord(ctx, recordPath(a.ID), d.key)
		if err != nil {
			return Obj{"id": a.ID, "transition": t, "done": true}, nil
		}
		return summarizeSalesDocFull(d, o), nil
	})

	add(c, Def{
		Toolset: d.toolset, Name: prefix + "email_" + single, Title: "Email " + d.noun + " to customer",
		Description: fmt.Sprintf("Email a %s (with its PDF) to the customer from FreeAgent. This sends a real email: confirm the recipients, subject and message with the user first. FreeAgent marks a draft as sent when it is emailed.", d.noun),
		Gate:        Email, Destructive: boolPtr(false), OpenWorld: true,
	}, func(ctx context.Context, a emailSalesArgs) (any, error) {
		email := Obj{}
		if a.UseTemplate {
			email["use_template"] = true
		} else if a.Subject == "" || a.Body == "" {
			return nil, errors.New("give subject and body, or use_template=true to use FreeAgent's email template")
		}
		to := a.To
		if to == "" {
			doc, err := c.getRecord(ctx, recordPath(a.ID), d.key)
			if err != nil {
				return nil, err
			}
			var ct Obj
			if err := cl.Get(ctx, "/contacts/"+fa.RefID(doc, "contact"), nil, &ct); err != nil {
				return nil, err
			}
			to = firstNonEmpty(fa.Str(ct, "contact", "billing_email"), fa.Str(ct, "contact", "email"))
			if to == "" {
				return nil, errors.New("the customer has no email address in FreeAgent; pass to")
			}
		}
		set(email, "to", to, "from", a.From, "subject", a.Subject, "body", a.Body, "email_to_sender", a.CopyToSelf)
		if err := cl.Post(ctx, path("/%s/%d/send_email", d.resource, a.ID), nil, Obj{d.key: Obj{"email": email}}, nil); err != nil {
			return nil, err
		}
		return Obj{"id": a.ID, "sent_to": to, "sent": true}, nil
	})

	add(c, Def{
		Toolset: d.toolset, Name: prefix + "download_" + single + "_pdf", Title: "Download " + d.noun + " PDF",
		Description: fmt.Sprintf("Download a %s as a PDF, as FreeAgent renders it for the customer. Returned as an embedded resource; use save_to to also write it to disk (when the server sets FREEAGENT_FILES_DIR).", d.noun),
		ReadOnly:    c.downloadReadOnly(),
	}, func(ctx context.Context, a downloadSalesPDFArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, path("/%s/%d/pdf", d.resource, a.ID), nil, &res); err != nil {
			return nil, err
		}
		data, err := base64.StdEncoding.DecodeString(spaceRe.ReplaceAllString(fa.Str(res, "pdf", "content"), ""))
		if err != nil || len(data) == 0 {
			return nil, errors.New("FreeAgent returned no PDF content")
		}
		name := fmt.Sprintf("%s-%d.pdf", strings.ReplaceAll(d.key, "_", "-"), a.ID)
		return fileResult(c, &fa.File{Data: data, ContentType: "application/pdf"}, name, fmt.Sprintf("freeagent://%s/%d/pdf", d.resource, a.ID), a.SaveTo)
	})

	deleteDesc := fmt.Sprintf("Delete a %s. ", d.noun)
	if d.key == "invoice" {
		deleteDesc += "Usually only drafts should be deleted; correct a sent invoice with a credit note instead."
	}
	add(c, Def{
		Toolset: d.toolset, Name: prefix + "delete_" + single, Title: "Delete " + d.noun,
		Description: deleteDesc,
		Gate:        Delete,
	}, func(ctx context.Context, a salesIDArgs) (any, error) {
		if err := c.remove(ctx, recordPath(a.ID)); err != nil {
			return nil, err
		}
		return Obj{"id": a.ID, "deleted": true}, nil
	})
}

// isDryRunErr reports whether err is a request a dry run stopped, so a tool can carry on
// to preview its next steps.
func isDryRunErr(err error) bool {
	var d *fa.DryRunError
	return errors.As(err, &d)
}

func registerInvoices(c *Context) {
	cl := c.Client
	registerSalesDoc(c, invoiceDoc, " To find what customers owe, use view=open_or_overdue.")
	registerSalesDoc(c, creditNoteDoc, "")

	add(c, Def{
		Toolset: "invoices", Name: "freeagent_duplicate_invoice", Title: "Duplicate invoice",
		Description: "Copy an invoice as a new draft dated today with the next reference, for example to bill the same work again. Change it afterwards with freeagent_update_invoice.",
		Gate:        Write,
	}, func(ctx context.Context, a struct {
		ID int64 `json:"id" jsonschema:"The invoice to copy (see freeagent_list_invoices)"`
	}) (any, error) {
		var res Obj
		if err := cl.Post(ctx, path("/invoices/%d/duplicate", a.ID), nil, nil, &res); err != nil {
			return nil, err
		}
		inv, _ := res["invoice"].(Obj)
		return summarizeSalesDocFull(invoiceDoc, inv), nil
	})

	add(c, Def{
		Toolset: "invoices", Name: "freeagent_list_recurring_invoices", Title: "List recurring invoices",
		Description: "List recurring invoice profiles: customer, frequency, next date, end date, status and amounts.",
		Enums:       map[string][]string{"view": {"draft", "active", "inactive"}},
	}, func(ctx context.Context, a struct {
		View      string `json:"view,omitempty" jsonschema:"draft, active or inactive"`
		ContactID *int64 `json:"contact_id,omitempty" jsonschema:"Only this customer's profiles"`
		ListArgs
	}) (any, error) {
		items, _, err := fetchAll(ctx, cl, "/recurring_invoices", fa.Query{"view": a.View, "contact": c.ref("contacts", a.ContactID)}, "recurring_invoices")
		if err != nil {
			return nil, err
		}
		return a.result(mapItems(items, func(r Obj) Obj {
			return fa.Compact(Obj{
				"id": fa.ID(r, "url"), "reference": fa.Str(r, "reference"), "contact": fa.Str(r, "contact_name"), "contact_id": fa.ID(r, "contact"),
				"frequency": fa.Str(r, "frequency"), "status": fa.Str(r, "recurring_status"), "next_recurs_on": fa.Str(r, "next_recurs_on"),
				"ends_on": fa.Str(r, "recurring_end_date"), "currency": fa.Str(r, "currency"), "net": fa.Money(r, "net_value"),
				"vat": fa.Money(r, "sales_tax_value"), "total": fa.Money(r, "total_value"), "payment_terms_days": fa.Get(r, "payment_terms_in_days"),
			})
		})), nil
	})
}

func registerEstimates(c *Context) {
	cl := c.Client
	registerSalesDoc(c, estimateDoc, "")

	add(c, Def{
		Toolset: "estimates", Name: "freeagent_convert_estimate_to_invoice", Title: "Convert estimate to invoice",
		Description: "Turn an estimate into a draft invoice with the same lines. The estimate is marked Invoiced. Review the invoice with freeagent_get_invoice afterwards.",
		Gate:        Write,
	}, func(ctx context.Context, a struct {
		ID int64 `json:"id" jsonschema:"The estimate (see freeagent_list_estimates)"`
	}) (any, error) {
		var res Obj
		if err := cl.Put(ctx, path("/estimates/%d/transitions/convert_to_invoice", a.ID), nil, nil, &res); err != nil {
			return nil, err
		}
		est, _ := res["estimate"].(Obj)
		if est == nil {
			if est, err := c.getRecord(ctx, path("/estimates/%d", a.ID), "estimate"); err == nil {
				return summarizeSalesDocFull(estimateDoc, est), nil
			}
			return Obj{"id": a.ID, "converted": true}, nil
		}
		return summarizeSalesDocFull(estimateDoc, est), nil
	})
}
