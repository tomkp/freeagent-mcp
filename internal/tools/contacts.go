package tools

import (
	"context"
	"errors"
	"strings"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

func contactName(c Obj) string {
	if s := fa.Str(c, "organisation_name"); s != "" {
		return s
	}
	return strings.TrimSpace(fa.Str(c, "first_name") + " " + fa.Str(c, "last_name"))
}

func summarizeContact(c Obj) Obj {
	person := strings.TrimSpace(fa.Str(c, "first_name") + " " + fa.Str(c, "last_name"))
	if person == contactName(c) {
		person = ""
	}
	return fa.Compact(Obj{
		"id":                 fa.ID(c, "url"),
		"name":               contactName(c),
		"contact_person":     person,
		"email":              fa.Str(c, "email"),
		"billing_email":      fa.Str(c, "billing_email"),
		"phone":              firstNonEmpty(fa.Str(c, "phone_number"), fa.Str(c, "mobile")),
		"status":             fa.Str(c, "status"),
		"account_balance":    fa.Money(c, "account_balance"),
		"payment_terms_days": fa.Get(c, "default_payment_terms_in_days"),
		"charge_sales_tax":   fa.Str(c, "charge_sales_tax"),
		"vat_number":         fa.Str(c, "sales_tax_registration_number"),
		"active_projects":    nonZero(fa.Get(c, "active_projects_count")),
		"address":            summarizeAddress(c),
	})
}

func nonZero(v any) any {
	if n, ok := fa.Num(Obj{"v": v}, "v"); ok && n == 0 {
		return nil
	}
	return v
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

type listContactsArgs struct {
	View         string `json:"view,omitempty" jsonschema:"Which contacts: active (default), all, clients, suppliers, open_clients (with unpaid invoices), open_suppliers (with unpaid bills), active_projects, completed_projects or hidden"`
	Sort         string `json:"sort,omitempty" jsonschema:"name (default), created_at or updated_at; prefix with - for descending"`
	UpdatedSince string `json:"updated_since,omitempty" jsonschema:"Only contacts changed since this date or time (ISO 8601)"`
	PageArgs
	ListArgs
	Raw bool `json:"raw,omitempty" jsonschema:"Return the full objects from the API instead of compact summaries (larger)"`
}

type contactIDArgs struct {
	ContactID int64 `json:"contact_id" jsonschema:"Contact ID (see freeagent_list_contacts)"`
}

type getContactArgs struct {
	ContactID int64 `json:"contact_id" jsonschema:"Contact ID (see freeagent_list_contacts)"`
	Raw       bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged"`
}

// contactFields are the fields shared by creating and updating a contact. Pointers, so an
// update can tell "leave alone" from "clear".
type contactFields struct {
	OrganisationName      *string `json:"organisation_name,omitempty" jsonschema:"Company or organisation name (give this, or first_name and last_name)"`
	FirstName             *string `json:"first_name,omitempty" jsonschema:"First name of the contact person"`
	LastName              *string `json:"last_name,omitempty" jsonschema:"Last name of the contact person"`
	Email                 *string `json:"email,omitempty" jsonschema:"Email address"`
	BillingEmail          *string `json:"billing_email,omitempty" jsonschema:"Email address invoices are sent to, if different"`
	PhoneNumber           *string `json:"phone_number,omitempty" jsonschema:"Phone number"`
	Mobile                *string `json:"mobile,omitempty" jsonschema:"Mobile number"`
	Address1              *string `json:"address1,omitempty" jsonschema:"Address line 1"`
	Address2              *string `json:"address2,omitempty" jsonschema:"Address line 2"`
	Address3              *string `json:"address3,omitempty" jsonschema:"Address line 3"`
	Town                  *string `json:"town,omitempty" jsonschema:"Town or city"`
	Region                *string `json:"region,omitempty" jsonschema:"County, state or region"`
	Postcode              *string `json:"postcode,omitempty" jsonschema:"Postcode"`
	Country               *string `json:"country,omitempty" jsonschema:"Country name, such as United Kingdom"`
	ChargeSalesTax        *string `json:"charge_sales_tax,omitempty" jsonschema:"Whether to charge VAT on invoices: Auto (default, decided by country), Always or Never"`
	VATNumber             *string `json:"sales_tax_registration_number,omitempty" jsonschema:"The contact's VAT registration number"`
	PaymentTermsDays      *int    `json:"default_payment_terms_in_days,omitempty" jsonschema:"Default payment terms for invoices, in days"`
	ContactNameOnInvoices *bool   `json:"contact_name_on_invoices,omitempty" jsonschema:"Show the contact person's name on invoices"`
	Locale                *string `json:"locale,omitempty" jsonschema:"Language of invoices, such as en, fr or de"`
	Status                *string `json:"status,omitempty" jsonschema:"Active or Hidden"`
}

func (f contactFields) body() Obj {
	return set(Obj{},
		"organisation_name", f.OrganisationName, "first_name", f.FirstName, "last_name", f.LastName,
		"email", f.Email, "billing_email", f.BillingEmail, "phone_number", f.PhoneNumber, "mobile", f.Mobile,
		"address1", f.Address1, "address2", f.Address2, "address3", f.Address3, "town", f.Town, "region", f.Region,
		"postcode", f.Postcode, "country", f.Country, "charge_sales_tax", f.ChargeSalesTax,
		"sales_tax_registration_number", f.VATNumber, "default_payment_terms_in_days", f.PaymentTermsDays,
		"contact_name_on_invoices", f.ContactNameOnInvoices, "locale", f.Locale, "status", f.Status)
}

type createContactArgs struct {
	contactFields
	Extra map[string]any `json:"extra,omitempty" jsonschema:"Additional raw contact fields, using FreeAgent's own field names (advanced). Merged last."`
}

type updateContactArgs struct {
	ContactID int64 `json:"contact_id" jsonschema:"Contact ID (see freeagent_list_contacts)"`
	contactFields
	Changes map[string]any `json:"changes,omitempty" jsonschema:"Raw contact fields to change, using FreeAgent's own field names (advanced)"`
}

type listNotesArgs struct {
	ContactID *int64 `json:"contact_id,omitempty" jsonschema:"Notes on this contact"`
	ProjectID *int64 `json:"project_id,omitempty" jsonschema:"Notes on this project"`
}

type addNoteArgs struct {
	ContactID *int64 `json:"contact_id,omitempty" jsonschema:"Add the note to this contact"`
	ProjectID *int64 `json:"project_id,omitempty" jsonschema:"Add the note to this project"`
	Note      string `json:"note" jsonschema:"The text of the note"`
}

var contactEnums = map[string][]string{"charge_sales_tax": {"Auto", "Always", "Never"}, "status": {"Active", "Hidden"}}

func (c *Context) noteParent(contactID, projectID *int64) (fa.Query, error) {
	switch {
	case contactID != nil && projectID != nil:
		return nil, errors.New("give contact_id or project_id, not both")
	case contactID != nil:
		return fa.Query{"contact": c.url("contacts", *contactID)}, nil
	case projectID != nil:
		return fa.Query{"project": c.url("projects", *projectID)}, nil
	}
	return nil, errors.New("give contact_id or project_id")
}

func registerContacts(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "contacts", Name: "freeagent_list_contacts", Title: "List contacts",
		Description: "List contacts: the customers you invoice and the suppliers you buy from (FreeAgent keeps both as contacts). Shows ID, name, email, account balance and payment terms. " +
			"Use view=clients or view=suppliers to narrow, and search to find one by name. Paged (up to 100 per page); use all=true to fetch every page.",
		Enums: map[string][]string{"view": {"active", "all", "clients", "suppliers", "open_clients", "open_suppliers", "active_projects", "completed_projects", "hidden"}},
	}, func(ctx context.Context, a listContactsArgs) (any, error) {
		mapFn := summarizeContact
		if a.Raw {
			mapFn = nil
		}
		q := fa.Query{"view": a.View, "sort": a.Sort, "updated_since": a.UpdatedSince}
		return fetchPaged(ctx, cl, "/contacts", q, "contacts", a.PageArgs, a.ListArgs, mapFn)
	})

	add(c, Def{
		Toolset: "contacts", Name: "freeagent_get_contact", Title: "Get contact",
		Description: "Get one contact (customer or supplier) with its address, email, VAT details, payment terms and account balance. raw=true returns the API object.",
	}, func(ctx context.Context, a getContactArgs) (any, error) {
		co, err := c.getRecord(ctx, path("/contacts/%d", a.ContactID), "contact")
		if err != nil || a.Raw {
			return co, err
		}
		return summarizeContact(co), nil
	})

	add(c, Def{
		Toolset: "contacts", Name: "freeagent_create_contact", Title: "Create contact",
		Description: "Create a contact (a customer or supplier). Give organisation_name, or first_name and last_name. Check it doesn't exist already with freeagent_list_contacts (search) first.",
		Gate:        Write, Enums: contactEnums,
	}, func(ctx context.Context, a createContactArgs) (any, error) {
		if err := c.checkFields(a.Extra); err != nil {
			return nil, err
		}
		body := merge(a.body(), a.Extra)
		if fa.Str(body, "organisation_name") == "" && (fa.Str(body, "first_name") == "" || fa.Str(body, "last_name") == "") {
			return nil, errors.New("give organisation_name, or first_name and last_name")
		}
		co, err := c.create(ctx, "/contacts", "contact", nil, body)
		if err != nil {
			return nil, err
		}
		return summarizeContact(co), nil
	})

	add(c, Def{
		Toolset: "contacts", Name: "freeagent_update_contact", Title: "Update contact",
		Description: "Change a contact. Only the fields you pass change; pass an empty string to clear a text field. Use status=Hidden to hide a contact you no longer use.",
		Gate:        Write, Idempotent: true, Enums: contactEnums,
	}, func(ctx context.Context, a updateContactArgs) (any, error) {
		if err := c.checkFields(a.Changes); err != nil {
			return nil, err
		}
		body := merge(a.body(), a.Changes)
		if len(body) == 0 {
			return nil, errors.New("nothing to change")
		}
		co, err := c.update(ctx, path("/contacts/%d", a.ContactID), "contact", body)
		if err != nil {
			return nil, err
		}
		return summarizeContact(co), nil
	})

	add(c, Def{
		Toolset: "contacts", Name: "freeagent_delete_contact", Title: "Delete contact",
		Description: "Delete a contact. FreeAgent refuses if the contact has invoices, bills or projects; hide it instead (freeagent_update_contact with status=Hidden).",
		Gate:        Delete,
	}, func(ctx context.Context, a contactIDArgs) (any, error) {
		if err := c.remove(ctx, path("/contacts/%d", a.ContactID)); err != nil {
			return nil, err
		}
		return Obj{"contact_id": a.ContactID, "deleted": true}, nil
	})

	add(c, Def{
		Toolset: "contacts", Name: "freeagent_list_notes", Title: "List notes",
		Description: "List the notes kept on a contact or a project.",
	}, func(ctx context.Context, a listNotesArgs) (any, error) {
		q, err := c.noteParent(a.ContactID, a.ProjectID)
		if err != nil {
			return nil, err
		}
		var res Obj
		if err := cl.Get(ctx, "/notes", q, &res); err != nil {
			return nil, err
		}
		return Obj{"items": mapItems(fa.List(res, "notes"), func(n Obj) Obj {
			return fa.Compact(Obj{"id": fa.ID(n, "url"), "note": fa.Str(n, "note"), "author": fa.Str(n, "author"), "created_at": fa.Str(n, "created_at")})
		})}, nil
	})

	add(c, Def{
		Toolset: "contacts", Name: "freeagent_add_note", Title: "Add note",
		Description: "Add a note to a contact or a project, for example a conversation or an agreed rate.",
		Gate:        Write,
	}, func(ctx context.Context, a addNoteArgs) (any, error) {
		q, err := c.noteParent(a.ContactID, a.ProjectID)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(a.Note) == "" {
			return nil, errors.New("the note is empty")
		}
		var res Obj
		if err := cl.Post(ctx, "/notes", q, Obj{"note": Obj{"note": a.Note}}, &res); err != nil {
			return nil, err
		}
		n, _ := res["note"].(Obj)
		return fa.Compact(Obj{"id": fa.ID(n, "url"), "note": fa.Str(n, "note"), "added": true}), nil
	})
}
