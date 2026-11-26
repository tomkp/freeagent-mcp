package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime/multipart"
	"strings"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

// maskNumber keeps only the last four digits of an account or card number, which is all a
// summary needs to tell accounts apart; a full number would otherwise sit in the model's context.
func maskNumber(s string) string {
	s = strings.TrimSpace(s)
	var digits []rune
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
		}
	}
	switch {
	case s == "":
		return ""
	case len(digits) <= 4 && len(digits) == len([]rune(s)):
		return s
	case len(digits) < 4:
		return "****"
	}
	return "****" + string(digits[len(digits)-4:])
}

func summarizeBankAccount(b Obj) Obj {
	return fa.Compact(Obj{
		"id":                   fa.ID(b, "url"),
		"name":                 fa.Str(b, "name"),
		"type":                 fa.Str(b, "type"),
		"bank":                 fa.Str(b, "bank_name"),
		"currency":             fa.Str(b, "currency"),
		"current_balance":      fa.Money(b, "current_balance"),
		"latest_activity_date": fa.Str(b, "latest_activity_date"),
		"primary":              fa.Bool(b, "is_primary"),
		"personal":             fa.Bool(b, "is_personal"),
		"status":               fa.Str(b, "status"),
		"account_number":       maskNumber(fa.Str(b, "account_number")),
		"sort_code":            fa.Str(b, "sort_code"),
		"iban":                 maskNumber(fa.Str(b, "iban")),
	})
}

func summarizeExplanation(e Obj) Obj {
	return fa.Compact(Obj{
		"explanation_id":           fa.ID(e, "url"),
		"bank_transaction_id":      fa.ID(e, "bank_transaction"),
		"dated_on":                 fa.Str(e, "dated_on"),
		"type":                     fa.Str(e, "type"),
		"description":              fa.Str(e, "description"),
		"gross_value":              fa.Money(e, "gross_value"),
		"category":                 fa.RefID(e, "category"),
		"vat":                      nonZero(fa.Money(e, "sales_tax_value")),
		"sales_tax_rate":           fa.Get(e, "sales_tax_rate"),
		"paid_invoice_id":          fa.ID(e, "paid_invoice"),
		"paid_bill_id":             fa.ID(e, "paid_bill"),
		"paid_user_id":             fa.ID(e, "paid_user"),
		"transfer_bank_account_id": fa.ID(e, "transfer_bank_account"),
		"project_id":               fa.ID(e, "project"),
		"marked_for_review":        fa.Bool(e, "marked_for_review"),
		"locked":                   fa.Bool(e, "is_locked"),
		"attachment":               attachmentInfo(e),
	})
}

func summarizeBankTransaction(t Obj) Obj {
	out := fa.Compact(Obj{
		"id":               fa.ID(t, "url"),
		"bank_account_id":  fa.ID(t, "bank_account"),
		"dated_on":         fa.Str(t, "dated_on"),
		"amount":           fa.Money(t, "amount"),
		"description":      firstNonEmpty(fa.Str(t, "description"), fa.Str(t, "full_description")),
		"unexplained":      nonZero(fa.Money(t, "unexplained_amount")),
		"manual":           fa.Bool(t, "is_manual"),
		"matching_entries": nonZero(fa.Get(t, "matching_transactions_count")),
	})
	if full := fa.Str(t, "full_description"); full != "" && full != fa.Str(t, "description") {
		out["full_description"] = full
	}
	if exps := fa.List(t, "bank_transaction_explanations"); len(exps) > 0 {
		out["explanations"] = mapItems(exps, summarizeExplanation)
	}
	return out
}

type listBankAccountsArgs struct {
	View          string `json:"view,omitempty" jsonschema:"standard_bank_accounts, credit_card_accounts or paypal_accounts (default: all)"`
	IncludeHidden bool   `json:"include_hidden,omitempty" jsonschema:"Also list hidden (closed) accounts"`
	ListArgs
}

type bankAccountIDArgs struct {
	BankAccountID int64 `json:"bank_account_id" jsonschema:"Bank account ID (see freeagent_list_bank_accounts)"`
	Raw           bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged"`
}

type listBankTransactionsArgs struct {
	BankAccountID int64  `json:"bank_account_id" jsonschema:"Bank account ID (see freeagent_list_bank_accounts)"`
	View          string `json:"view,omitempty" jsonschema:"all (default), unexplained (still to be explained), explained, manual, imported or marked_for_review (guessed by FreeAgent, awaiting approval)"`
	FromDate      Date   `json:"from_date,omitempty" jsonschema:"On or after (YYYY-MM-DD)"`
	ToDate        Date   `json:"to_date,omitempty" jsonschema:"On or before (YYYY-MM-DD)"`
	UpdatedSince  string `json:"updated_since,omitempty" jsonschema:"Only transactions changed since this date or time (ISO 8601)"`
	LastUploaded  bool   `json:"last_uploaded,omitempty" jsonschema:"Only transactions from the most recent statement upload"`
	PageArgs
	ListArgs
	Raw bool `json:"raw,omitempty" jsonschema:"Return the full objects from the API instead of compact summaries (larger)"`
}

type bankTransactionIDArgs struct {
	BankTransactionID int64 `json:"bank_transaction_id" jsonschema:"Bank transaction ID (see freeagent_list_bank_transactions)"`
	Raw               bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged"`
}

type listExplanationsArgs struct {
	BankAccountID int64  `json:"bank_account_id" jsonschema:"Bank account ID (see freeagent_list_bank_accounts)"`
	FromDate      Date   `json:"from_date,omitempty" jsonschema:"On or after (YYYY-MM-DD)"`
	ToDate        Date   `json:"to_date,omitempty" jsonschema:"On or before (YYYY-MM-DD)"`
	UpdatedSince  string `json:"updated_since,omitempty" jsonschema:"Only explanations changed since this date or time (ISO 8601)"`
	PageArgs
	ListArgs
}

// explanationFields are the fields shared by creating and updating an explanation.
type explanationFields struct {
	DatedOn               Date   `json:"dated_on,omitempty" jsonschema:"Date (YYYY-MM-DD; default: the transaction's date)"`
	GrossValue            *Money `json:"gross_value,omitempty" jsonschema:"Amount explained, negative for money out and positive for money in (default: the transaction's whole unexplained amount)"`
	Description           string `json:"description,omitempty" jsonschema:"What it was"`
	Category              string `json:"category,omitempty" jsonschema:"Category nominal code, such as 285 for a payment or 001 for a sale (see freeagent_list_categories)"`
	PaidInvoiceID         *int64 `json:"paid_invoice_id,omitempty" jsonschema:"Money in from a customer paying this invoice (see freeagent_list_invoices view=open_or_overdue)"`
	PaidBillID            *int64 `json:"paid_bill_id,omitempty" jsonschema:"Money out paying this supplier bill (see freeagent_list_bills view=open_or_overdue)"`
	TransferBankAccountID *int64 `json:"transfer_bank_account_id,omitempty" jsonschema:"A transfer to or from this other bank account"`
	PaidUserID            *int64 `json:"paid_user_id,omitempty" jsonschema:"Money paid to or received from this user, such as a director (see freeagent_list_users); with category for a specific type such as salary or dividends"`
	SalesTaxRate          Rate   `json:"sales_tax_rate,omitempty" jsonschema:"VAT rate in percent, such as 20, 5 or 0 (default: the category's usual rate)"`
	SalesTaxStatus        string `json:"sales_tax_status,omitempty" jsonschema:"TAXABLE, EXEMPT or OUT_OF_SCOPE"`
	ECStatus              string `json:"ec_status,omitempty" jsonschema:"UK/Non-EC (default), EC Goods, EC Services, Reverse Charge or EC VAT MOSS"`
	ReceiptReference      string `json:"receipt_reference,omitempty" jsonschema:"Receipt reference"`
	ProjectID             *int64 `json:"project_id,omitempty" jsonschema:"Project the payment relates to"`
	ForeignCurrencyValue  *Money `json:"foreign_currency_value,omitempty" jsonschema:"For a foreign-currency invoice or bill: the amount in that currency"`
}

type explainArgs struct {
	BankTransactionID *int64 `json:"bank_transaction_id,omitempty" jsonschema:"The transaction to explain (see freeagent_list_bank_transactions view=unexplained)"`
	BankAccountID     *int64 `json:"bank_account_id,omitempty" jsonschema:"Instead of bank_transaction_id: record a new manual transaction in this account together with its explanation (for accounts without a bank feed or statement)"`
	explanationFields
	Extra map[string]any `json:"extra,omitempty" jsonschema:"Additional raw explanation fields, using FreeAgent's own field names (advanced). Merged last."`
}

type updateExplanationArgs struct {
	ExplanationID int64 `json:"explanation_id" jsonschema:"Explanation ID (see freeagent_get_bank_transaction)"`
	explanationFields
	Changes map[string]any `json:"changes,omitempty" jsonschema:"Raw explanation fields to change, using FreeAgent's own field names (advanced)"`
}

// StatementLine is one transaction of an uploaded bank statement.
type StatementLine struct {
	DatedOn         Date   `json:"dated_on" jsonschema:"Date (YYYY-MM-DD)"`
	Amount          Money  `json:"amount" jsonschema:"Amount, negative for money out"`
	Description     string `json:"description,omitempty" jsonschema:"Description as on the statement"`
	FitID           string `json:"fitid,omitempty" jsonschema:"The bank's unique ID for the transaction, if known"`
	TransactionType string `json:"transaction_type,omitempty" jsonschema:"OFX type such as DEBIT, CREDIT, FEE, INT or OTHER (default OTHER)"`
}

type uploadStatementArgs struct {
	BankAccountID int64           `json:"bank_account_id" jsonschema:"Bank account ID (see freeagent_list_bank_accounts)"`
	Transactions  []StatementLine `json:"transactions,omitempty" jsonschema:"Statement lines to import. Upload a whole day's transactions together: FreeAgent skips lines that match an existing transaction on the same date with the same amount and description"`
	File          *Attachment     `json:"file,omitempty" jsonschema:"Instead of transactions: a statement file (OFX recommended; QIF and some CSV layouts also work)"`
}

func (c *Context) explanationBody(f explanationFields) (Obj, error) {
	if err := checkNominalCode(f.Category); err != nil {
		return nil, err
	}
	kinds := 0
	for _, on := range []bool{f.PaidInvoiceID != nil, f.PaidBillID != nil, f.TransferBankAccountID != nil} {
		if on {
			kinds++
		}
	}
	if kinds > 1 || (kinds == 1 && (f.Category != "" || f.PaidUserID != nil)) {
		return nil, errors.New("an explanation is one thing: a category, an invoice payment (paid_invoice_id), a bill payment (paid_bill_id), a transfer (transfer_bank_account_id) or a payment to or from a user (paid_user_id, optionally with a category); split the transaction into several explanations for more")
	}
	return set(Obj{}, "dated_on", f.DatedOn, "gross_value", f.GrossValue, "description", f.Description,
		"category", c.categoryRef(f.Category), "paid_invoice", c.ref("invoices", f.PaidInvoiceID), "paid_bill", c.ref("bills", f.PaidBillID),
		"transfer_bank_account", c.ref("bank_accounts", f.TransferBankAccountID), "paid_user", c.ref("users", f.PaidUserID),
		"sales_tax_rate", f.SalesTaxRate, "sales_tax_status", f.SalesTaxStatus, "ec_status", f.ECStatus,
		"receipt_reference", f.ReceiptReference, "project", c.ref("projects", f.ProjectID), "foreign_currency_value", f.ForeignCurrencyValue), nil
}

var explanationEnums = map[string][]string{"sales_tax_status": salesTaxStatuses, "ec_status": ecStatuses}

func registerBanking(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "banking", Name: "freeagent_list_bank_accounts", Title: "List bank accounts",
		Description: "List bank, credit card and PayPal accounts: ID, name, type, currency, current balance and latest activity. Account numbers are masked. Needs the Banking permission level.",
		Enums:       map[string][]string{"view": {"standard_bank_accounts", "credit_card_accounts", "paypal_accounts"}},
	}, func(ctx context.Context, a listBankAccountsArgs) (any, error) {
		var res Obj
		if err := cl.Get(ctx, "/bank_accounts", fa.Query{"view": a.View}, &res); err != nil {
			return nil, err
		}
		var items []Obj
		for _, b := range fa.List(res, "bank_accounts") {
			if fa.Str(b, "status") == "hidden" && !a.IncludeHidden {
				continue
			}
			items = append(items, summarizeBankAccount(b))
		}
		return a.result(items), nil
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_get_bank_account", Title: "Get bank account",
		Description: "Get one bank account with its balance and details. raw=true returns the API object, including the full account number.",
	}, func(ctx context.Context, a bankAccountIDArgs) (any, error) {
		b, err := c.getRecord(ctx, path("/bank_accounts/%d", a.BankAccountID), "bank_account")
		if err != nil || a.Raw {
			return b, err
		}
		out := summarizeBankAccount(b)
		set(out, "opening_balance", fa.Money(b, "opening_balance"), "bic", fa.Str(b, "bic"))
		return out, nil
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_list_bank_transactions", Title: "List bank transactions",
		Description: "List a bank account's transactions (from its feed, uploaded statements or entered by hand): date, amount (negative is money out), description, how much is still unexplained and the explanations. " +
			"Use view=unexplained to find what needs explaining (categorising or matching to invoices and bills). Paged (up to 100 per page); use all=true to fetch every page.",
		Enums: map[string][]string{"view": {"all", "unexplained", "explained", "manual", "imported", "marked_for_review"}},
	}, func(ctx context.Context, a listBankTransactionsArgs) (any, error) {
		q := fa.Query{"bank_account": c.url("bank_accounts", a.BankAccountID), "view": a.View, "from_date": a.FromDate, "to_date": a.ToDate, "updated_since": a.UpdatedSince}
		if a.LastUploaded {
			q["last_uploaded"] = "true"
		}
		mapFn := summarizeBankTransaction
		if a.Raw {
			mapFn = nil
		}
		return fetchPaged(ctx, cl, "/bank_transactions", q, "bank_transactions", a.PageArgs, a.ListArgs, mapFn)
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_get_bank_transaction", Title: "Get bank transaction",
		Description: "Get one bank transaction with its explanations (category, VAT, matched invoice or bill, transfer). raw=true returns the API object.",
	}, func(ctx context.Context, a bankTransactionIDArgs) (any, error) {
		t, err := c.getRecord(ctx, path("/bank_transactions/%d", a.BankTransactionID), "bank_transaction")
		if err != nil || a.Raw {
			return t, err
		}
		return summarizeBankTransaction(t), nil
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_list_bank_transaction_explanations", Title: "List bank transaction explanations",
		Description: "List how a bank account's transactions were explained: type (payment, invoice receipt, bill payment, transfer...), category, VAT and linked invoice, bill or user. Useful for spending by category. Paged (up to 100 per page); use all=true to fetch every page.",
	}, func(ctx context.Context, a listExplanationsArgs) (any, error) {
		q := fa.Query{"bank_account": c.url("bank_accounts", a.BankAccountID), "from_date": a.FromDate, "to_date": a.ToDate, "updated_since": a.UpdatedSince}
		return fetchPaged(ctx, cl, "/bank_transaction_explanations", q, "bank_transaction_explanations", a.PageArgs, a.ListArgs, summarizeExplanation)
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_explain_bank_transaction", Title: "Explain bank transaction",
		Description: "Explain a bank transaction, which is how FreeAgent categorises spending and income and marks invoices and bills as paid. Give exactly one of: " +
			"category (a payment or receipt, with description and VAT), paid_invoice_id (a customer paying an invoice), paid_bill_id (paying a supplier bill), transfer_bank_account_id (a transfer between your accounts) or paid_user_id (money to or from a director or employee, optionally with a category). " +
			"gross_value defaults to the transaction's whole unexplained amount; give a smaller one to split it across several explanations. " +
			"With bank_account_id instead of bank_transaction_id, a manual transaction is recorded too (for example a cash payment, or an invoice paid into an account without a feed). Confirm the explanation with the user first.",
		Gate:  Write,
		Enums: explanationEnums,
	}, func(ctx context.Context, a explainArgs) (any, error) {
		if (a.BankTransactionID == nil) == (a.BankAccountID == nil) {
			return nil, errors.New("give bank_transaction_id (to explain an existing transaction) or bank_account_id (to record a new one), not both")
		}
		if a.Category == "" && a.PaidInvoiceID == nil && a.PaidBillID == nil && a.TransferBankAccountID == nil && a.PaidUserID == nil {
			return nil, errors.New("say what the transaction was: category, paid_invoice_id, paid_bill_id, transfer_bank_account_id or paid_user_id")
		}
		if err := c.checkFields(a.Extra); err != nil {
			return nil, err
		}
		body, err := c.explanationBody(a.explanationFields)
		if err != nil {
			return nil, err
		}
		if a.BankTransactionID != nil {
			t, err := c.getRecord(ctx, path("/bank_transactions/%d", *a.BankTransactionID), "bank_transaction")
			if err != nil {
				return nil, err
			}
			body["bank_transaction"] = c.url("bank_transactions", *a.BankTransactionID)
			if a.DatedOn == "" {
				body["dated_on"] = fa.Str(t, "dated_on")
			}
			if a.GrossValue == nil {
				unexplained, ok := fa.Num(t, "unexplained_amount")
				if !ok || unexplained == 0 {
					return nil, errors.New("this transaction has nothing left to explain; change its explanations with freeagent_update_bank_transaction_explanation")
				}
				body["gross_value"] = fa.Str(t, "unexplained_amount")
			}
		} else {
			if a.DatedOn == "" || a.GrossValue == nil {
				return nil, errors.New("recording a new transaction needs dated_on and gross_value (negative for money out)")
			}
			body["bank_account"] = c.url("bank_accounts", *a.BankAccountID)
		}
		e, err := c.create(ctx, "/bank_transaction_explanations", "bank_transaction_explanation", nil, merge(body, a.Extra))
		if err != nil {
			return nil, err
		}
		return summarizeExplanation(e), nil
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_update_bank_transaction_explanation", Title: "Update bank transaction explanation",
		Description: "Change how a bank transaction is explained, such as its category, VAT, description or amount. Only the fields you pass change. Explanations in a filed VAT return or locked period can't be changed.",
		Gate:        Write, Idempotent: true,
		Enums: explanationEnums,
	}, func(ctx context.Context, a updateExplanationArgs) (any, error) {
		if err := c.checkFields(a.Changes); err != nil {
			return nil, err
		}
		body, err := c.explanationBody(a.explanationFields)
		if err != nil {
			return nil, err
		}
		body = merge(body, a.Changes)
		if len(body) == 0 {
			return nil, errors.New("nothing to change")
		}
		e, err := c.update(ctx, path("/bank_transaction_explanations/%d", a.ExplanationID), "bank_transaction_explanation", body)
		if err != nil {
			return nil, err
		}
		return summarizeExplanation(e), nil
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_delete_bank_transaction_explanation", Title: "Delete bank transaction explanation",
		Description: "Remove an explanation, leaving that part of the bank transaction unexplained again (and an invoice or bill it paid unpaid again).",
		Gate:        Delete,
	}, func(ctx context.Context, a struct {
		ExplanationID int64 `json:"explanation_id" jsonschema:"Explanation ID (see freeagent_get_bank_transaction)"`
	}) (any, error) {
		if err := c.remove(ctx, path("/bank_transaction_explanations/%d", a.ExplanationID)); err != nil {
			return nil, err
		}
		return Obj{"explanation_id": a.ExplanationID, "deleted": true}, nil
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_delete_bank_transaction", Title: "Delete bank transaction",
		Description: "Delete a bank transaction, for example a duplicate from a statement uploaded twice. FreeAgent only allows this for transactions that are not explained.",
		Gate:        Delete,
	}, func(ctx context.Context, a struct {
		BankTransactionID int64 `json:"bank_transaction_id" jsonschema:"Bank transaction ID (see freeagent_list_bank_transactions)"`
	}) (any, error) {
		if err := c.remove(ctx, path("/bank_transactions/%d", a.BankTransactionID)); err != nil {
			return nil, err
		}
		return Obj{"bank_transaction_id": a.BankTransactionID, "deleted": true}, nil
	})

	add(c, Def{
		Toolset: "banking", Name: "freeagent_upload_bank_statement", Title: "Upload bank statement",
		Description: "Import transactions into a bank account that has no bank feed: either a list of transactions or a statement file (OFX recommended, QIF or CSV). FreeAgent skips lines that duplicate existing transactions (same date, amount and description). " +
			"The import isn't confirmed by the response: check with freeagent_list_bank_transactions last_uploaded=true afterwards.",
		Gate: Write,
	}, func(ctx context.Context, a uploadStatementArgs) (any, error) {
		q := fa.Query{"bank_account": c.url("bank_accounts", a.BankAccountID)}
		switch {
		case (len(a.Transactions) > 0) == (a.File != nil):
			return nil, errors.New("give transactions or file, not both")
		case a.File != nil:
			data, err := a.File.bytes(c)
			if err != nil {
				return nil, err
			}
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			// The boundary comes from the file, not chance, so the request the user confirms
			// is byte for byte the one sent.
			sum := sha256.Sum256(data)
			if err := w.SetBoundary("freeagent-mcp-" + hex.EncodeToString(sum[:20])); err != nil {
				return nil, err
			}
			part, err := w.CreateFormFile("statement", or(a.File.FileName, "statement.ofx"))
			if err != nil {
				return nil, err
			}
			if _, err := part.Write(data); err != nil {
				return nil, err
			}
			if err := w.Close(); err != nil {
				return nil, err
			}
			body := &fa.RawBody{ContentType: w.FormDataContentType(), Data: buf.Bytes(), Describe: Obj{"statement": fmt.Sprintf("[file %s, %d bytes]", a.File.FileName, len(data))}}
			if err := cl.Post(ctx, "/bank_transactions/statement", q, body, nil); err != nil {
				return nil, err
			}
			return Obj{"uploaded": true, "file": a.File.FileName, "next_step": "Check the import with freeagent_list_bank_transactions last_uploaded=true."}, nil
		}
		lines := make([]Obj, 0, len(a.Transactions))
		for _, t := range a.Transactions {
			if t.DatedOn == "" {
				return nil, errors.New("every transaction needs dated_on")
			}
			lines = append(lines, set(Obj{"dated_on": t.DatedOn, "amount": t.Amount}, "description", t.Description, "fitid", t.FitID, "transaction_type", t.TransactionType))
		}
		if err := cl.Post(ctx, "/bank_transactions/statement", q, Obj{"statement": lines}, nil); err != nil {
			return nil, err
		}
		return Obj{"uploaded": true, "transactions": len(lines), "next_step": "Check the import with freeagent_list_bank_transactions last_uploaded=true."}, nil
	})
}

// bytes returns the file's contents, from file_path or content_base64, for uploads that
// aren't attachments (such as statements).
func (a Attachment) bytes(c *Context) ([]byte, error) {
	switch {
	case a.FilePath != "":
		return c.readLocalFile(a.FilePath)
	case a.ContentBase64 != "":
		b64 := a.ContentBase64
		if m := dataURIRe.FindStringSubmatch(b64); m != nil {
			b64 = m[2]
		}
		b64 = spaceRe.ReplaceAllString(b64, "")
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			if data, err = base64.RawStdEncoding.DecodeString(b64); err != nil {
				return nil, fmt.Errorf("the content of %s is not valid base64", a.FileName)
			}
		}
		if len(data) > maxLocalFileBytes {
			return nil, fmt.Errorf("%s is larger than 10 MB", a.FileName)
		}
		return data, nil
	}
	return nil, fmt.Errorf("give content_base64 or file_path for %s", a.FileName)
}
