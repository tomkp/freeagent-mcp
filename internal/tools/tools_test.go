package tools

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
)

func readOnly() config.Tools {
	o := config.AllTools()
	o.AllowWrites, o.AllowDeletes, o.AllowEmail = false, false, false
	return o
}

func TestGating(t *testing.T) {
	ro := toolNames(t, newEnv(t, readOnly()).session)
	for name, tool := range ro {
		if !tool.Annotations.ReadOnlyHint && name != "freeagent_start_auth" && name != "freeagent_complete_auth" {
			t.Errorf("%s is registered read-only but isn't marked read-only", name)
		}
		if hasProp(tool, "dry_run") {
			t.Errorf("%s takes dry_run in read-only mode", name)
		}
	}
	for _, name := range []string{"freeagent_create_invoice", "freeagent_delete_bill", "freeagent_email_invoice", "freeagent_explain_bank_transaction"} {
		if _, ok := ro[name]; ok {
			t.Errorf("%s is registered in read-only mode", name)
		}
	}

	writes := config.AllTools()
	writes.AllowDeletes, writes.AllowEmail = false, false
	w := toolNames(t, newEnv(t, writes).session)
	if _, ok := w["freeagent_create_invoice"]; !ok {
		t.Error("create_invoice missing with writes on")
	}
	for _, name := range []string{"freeagent_delete_invoice", "freeagent_email_invoice", "freeagent_delete_bank_transaction_explanation"} {
		if _, ok := w[name]; ok {
			t.Errorf("%s registered without its switch", name)
		}
	}
	if tool := w["freeagent_create_invoice"]; tool != nil {
		if !hasProp(tool, "dry_run") {
			t.Error("create_invoice has no dry_run")
		}
	}

	all := toolNames(t, newEnv(t).session)
	if tool := all["freeagent_delete_invoice"]; tool == nil || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
		t.Error("delete_invoice isn't marked destructive")
	}
	if tool := all["freeagent_email_invoice"]; tool == nil || !*tool.Annotations.OpenWorldHint {
		t.Error("email_invoice isn't marked open world")
	}

	only := config.AllTools()
	only.Toolsets = map[string]bool{"expenses": true}
	ex := toolNames(t, newEnv(t, only).session)
	if _, ok := ex["freeagent_download_attachment"]; !ok {
		t.Error("download_attachment missing with only the expenses toolset")
	}
	if _, ok := ex["freeagent_list_invoices"]; ok {
		t.Error("invoices registered with only the expenses toolset")
	}
}

func TestListContactsSummarisesAndPages(t *testing.T) {
	e := newEnv(t)
	var items []any
	for i := 1; i <= 120; i++ {
		items = append(items, map[string]any{"url": e.mock.Ref("contacts", i), "organisation_name": "Org " + string(rune('A'+i%26)), "account_balance": "10.5", "email": "x@example.com"})
	}
	e.mock.On("GET", "/contacts", fatest.Paged("contacts", items))

	out := e.call("freeagent_list_contacts", map[string]any{"view": "clients"})
	if out["total"].(float64) != 120 || out["returned"].(float64) != 50 || out["next_page"].(float64) != 2 {
		t.Fatalf("page: %v", out)
	}
	first := out["items"].([]any)[0].(map[string]any)
	if first["id"].(float64) != 1 || first["account_balance"].(float64) != 10.5 {
		t.Errorf("summary: %v", first)
	}
	if q := e.mock.Last("GET").Query; q.Get("view") != "clients" || q.Get("per_page") != "50" {
		t.Errorf("query: %v", q)
	}

	out = e.call("freeagent_list_contacts", map[string]any{"all": true, "limit": 110, "fields": []any{"id"}})
	if out["returned"].(float64) != 110 || len(out["items"].([]any)[0].(map[string]any)) != 1 {
		t.Fatalf("all: %v", out["returned"])
	}

	// Without a Link header, X-Total-Count still says there are more pages.
	paged := fatest.Paged("contacts", items)
	e.mock.On("GET", "/contacts", func(r fatest.Request, m []string) (int, any) {
		code, res := paged(r, m)
		res.(fatest.Response).Header.Del("Link")
		return code, res
	})
	out = e.call("freeagent_list_contacts", map[string]any{"all": true})
	if out["returned"].(float64) != 120 || out["total"].(float64) != 120 || out["truncated"] != nil {
		t.Fatalf("all without Link: returned %v, total %v, truncated %v", out["returned"], out["total"], out["truncated"])
	}
}

func TestCreateInvoice(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/contacts/7", fatest.JSON(map[string]any{"contact": map[string]any{"url": e.mock.Ref("contacts", 7), "default_payment_terms_in_days": 14}}))
	out := e.call("freeagent_create_invoice", map[string]any{
		"contact_id": 7, "dated_on": "2026-11-01",
		"items": []any{map[string]any{"description": "Consulting", "price": 450, "quantity": 5, "item_type": "Days", "sales_tax_rate": 20}},
	})
	b := body(t, e.mock.Last("POST"), "invoice")
	if b["contact"] != e.mock.Ref("contacts", 7) || b["payment_terms_in_days"] != json.Number("14") || b["dated_on"] != "2026-11-01" {
		t.Errorf("body: %v", b)
	}
	item := b["invoice_items"].([]any)[0].(map[string]any)
	if item["price"] != "450" || item["quantity"] != "5" || item["item_type"] != "Days" || item["sales_tax_rate"] != "20" {
		t.Errorf("item: %v", item)
	}
	if out["contact_id"].(float64) != 7 {
		t.Errorf("result: %v", out)
	}

}

func TestEmailFlagsNeedEmailSwitch(t *testing.T) {
	o := config.AllTools()
	o.AllowEmail = false
	e := newEnv(t, o)
	msg := e.fail("freeagent_create_invoice", map[string]any{"contact_id": 7, "dated_on": "2026-11-01", "payment_terms_in_days": 30,
		"items": []any{map[string]any{"description": "x", "price": 1}}, "extra": map[string]any{"send_reminder_emails": true}})
	if !strings.Contains(msg, "FREEAGENT_ALLOW_EMAIL") {
		t.Errorf("msg: %s", msg)
	}
	msg = e.fail("freeagent_mark_invoice", map[string]any{"id": 1, "status": "scheduled"})
	if !strings.Contains(msg, "status") {
		t.Errorf("scheduled: %s", msg)
	}
	msg = e.fail("freeagent_update_invoice", map[string]any{"id": 1, "changes": map[string]any{"payment_methods": map[string]any{"gocardless_preauth": true}}})
	if !strings.Contains(msg, "Direct Debit") {
		t.Errorf("direct debit: %s", msg)
	}
	if e.mock.Count("POST", "/invoices") != 0 || e.mock.Count("PUT", "/invoices/1") != 0 {
		t.Error("a refused request was sent")
	}
	// With email off, the email tool doesn't exist.
	if _, ok := toolNames(t, e.session)["freeagent_email_invoice"]; ok {
		t.Error("email_invoice registered")
	}
}

func TestUpdateInvoiceIsPartialAndDeletesNeedSwitch(t *testing.T) {
	o := config.AllTools()
	o.AllowDeletes = false
	e := newEnv(t, o)
	e.mock.On("GET", "/invoices/5", fatest.JSON(map[string]any{"invoice": map[string]any{"url": e.mock.Ref("invoices", 5), "comments": "old", "status": "Draft"}}))
	e.call("freeagent_update_invoice", map[string]any{"id": 5, "comments": "new", "items": []any{map[string]any{"item_id": 3, "price": 99}}})
	b := body(t, e.mock.Last("PUT"), "invoice")
	if b["comments"] != "new" || len(b) != 2 {
		t.Errorf("body: %v", b)
	}
	item := b["invoice_items"].([]any)[0].(map[string]any)
	if item["id"] != json.Number("3") || item["price"] != "99" || item["description"] != nil || item["quantity"] != nil {
		t.Errorf("changed line: %v", item)
	}

	msg := e.fail("freeagent_update_invoice", map[string]any{"id": 5, "remove_item_ids": []any{3}})
	if !strings.Contains(msg, "FREEAGENT_ALLOW_DELETES") {
		t.Errorf("remove: %s", msg)
	}
	msg = e.fail("freeagent_update_invoice", map[string]any{"id": 5, "changes": map[string]any{"invoice_items": []any{map[string]any{"id": 3, "_destroy": 1}}}})
	if !strings.Contains(msg, "_destroy") {
		t.Errorf("_destroy: %s", msg)
	}
}

func TestDryRunUpdateShowsChanges(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/contacts/2", fatest.JSON(map[string]any{"contact": map[string]any{"url": e.mock.Ref("contacts", 2), "email": "old@example.com", "town": "Leeds"}}))
	out := e.call("freeagent_update_contact", map[string]any{"contact_id": 2, "email": "new@example.com", "town": "Leeds", "dry_run": true})
	if e.mock.Count("PUT", "/contacts/2") != 0 {
		t.Fatal("a dry run sent the update")
	}
	changes := out["changes"].(map[string]any)["changed"].(map[string]any)
	if len(changes) != 1 || changes["contact.email"] == nil {
		t.Fatalf("preview: %v", out)
	}
}

func TestExplainBankTransaction(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/bank_transactions/11", fatest.JSON(map[string]any{"bank_transaction": map[string]any{
		"url": e.mock.Ref("bank_transactions", 11), "dated_on": "2026-10-03", "amount": "-36.0", "unexplained_amount": "-36.0"}}))
	e.call("freeagent_explain_bank_transaction", map[string]any{"bank_transaction_id": 11, "category": "285", "description": "Lunch", "sales_tax_rate": 20})
	b := body(t, e.mock.Last("POST"), "bank_transaction_explanation")
	if b["bank_transaction"] != e.mock.Ref("bank_transactions", 11) || b["category"] != e.mock.Ref("categories", "285") ||
		b["gross_value"] != "-36.0" || b["dated_on"] != "2026-10-03" || b["sales_tax_rate"] != "20" {
		t.Errorf("body: %v", b)
	}

	e.call("freeagent_explain_bank_transaction", map[string]any{"bank_transaction_id": 11, "paid_invoice_id": 4, "gross_value": "-10"})
	b = body(t, e.mock.Last("POST"), "bank_transaction_explanation")
	if b["paid_invoice"] != e.mock.Ref("invoices", 4) || b["category"] != nil || b["gross_value"] != "-10" {
		t.Errorf("invoice receipt: %v", b)
	}

	msg := e.fail("freeagent_explain_bank_transaction", map[string]any{"bank_transaction_id": 11, "paid_invoice_id": 4, "category": "001"})
	if !strings.Contains(msg, "one thing") {
		t.Errorf("two kinds: %s", msg)
	}
	msg = e.fail("freeagent_explain_bank_transaction", map[string]any{"bank_transaction_id": 11})
	if !strings.Contains(msg, "category") {
		t.Errorf("no kind: %s", msg)
	}
}

func TestCreateExpenseSignsAmountAndAttachesReceipt(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/users/me", fatest.JSON(map[string]any{"user": map[string]any{"url": e.mock.Ref("users", 3)}}))
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG fake"))
	out := e.call("freeagent_create_expense", map[string]any{"dated_on": "2026-11-02", "category": "285", "description": "Train to Leeds", "amount": "42.50",
		"attachment": map[string]any{"filename": "ticket.png", "content_base64": "data:image/png;base64," + png}})
	b := body(t, e.mock.Last("POST"), "expense")
	if b["gross_value"] != "-42.50" || b["user"] != e.mock.Ref("users", 3) {
		t.Errorf("body: %v", b)
	}
	att := b["attachment"].(map[string]any)
	if att["data"] != png || att["content_type"] != "image/png" || att["file_name"] != "ticket.png" {
		t.Errorf("attachment: %v", att)
	}
	if out["amount"].(float64) != 42.5 || out["has_receipt"] != true {
		t.Errorf("result: %v", out)
	}

	msg := e.fail("freeagent_create_expense", map[string]any{"dated_on": "2026-11-02", "category": "285", "description": "x", "amount": 1,
		"attachment": map[string]any{"filename": "notes.docx", "content_base64": png}})
	if !strings.Contains(msg, "PNG, JPEG, GIF and PDF") {
		t.Errorf("type: %s", msg)
	}

	e.call("freeagent_create_expense", map[string]any{"user_id": 3, "dated_on": "2026-11-02", "category": "Mileage", "description": "Client visit", "mileage": 30, "vehicle_type": "Car"})
	b = body(t, e.mock.Last("POST"), "expense")
	if b["category"] != "Mileage" || b["mileage"] != "30" || b["gross_value"] != nil || b["reclaim_mileage"] != json.Number("1") {
		t.Errorf("mileage: %v", b)
	}
}

func TestCreateBill(t *testing.T) {
	e := newEnv(t)
	e.call("freeagent_create_bill", map[string]any{"contact_id": 9, "reference": "INV-1", "dated_on": "2026-11-01",
		"items": []any{map[string]any{"category": "359", "description": "Hosting", "total_value": 96}}})
	b := body(t, e.mock.Last("POST"), "bill")
	if b["due_on"] != "2026-12-01" || b["input_total_values_inc_tax"] != true || b["contact"] != e.mock.Ref("contacts", 9) {
		t.Errorf("body: %v", b)
	}
	item := b["bill_items"].([]any)[0].(map[string]any)
	if item["category"] != e.mock.Ref("categories", "359") || item["total_value"] != "96" {
		t.Errorf("item: %v", item)
	}
	msg := e.fail("freeagent_create_bill", map[string]any{"contact_id": 9, "reference": "INV-1", "dated_on": "2026-11-01",
		"items": []any{map[string]any{"category": "359", "total_value": 96}, map[string]any{"category": "359", "total_value_ex_tax": 80}}})
	if !strings.Contains(msg, "mix") {
		t.Errorf("mix: %s", msg)
	}
}

func TestDownloadInvoicePDF(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/invoices/4/pdf", fatest.JSON(map[string]any{"pdf": map[string]any{"content": base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 test"))}}))
	res := e.raw("freeagent_download_invoice_pdf", map[string]any{"id": 4})
	if res.IsError || len(res.Content) != 2 {
		t.Fatalf("result: %s", text(res))
	}
	r, ok := res.Content[1].(*mcp.EmbeddedResource)
	if !ok || string(r.Resource.Blob) != "%PDF-1.4 test" || r.Resource.MIMEType != "application/pdf" {
		t.Fatalf("content: %#v", res.Content[1])
	}
}

func TestDownloadAttachment(t *testing.T) {
	e := newEnv(t)
	u := e.mock.AddFile("receipt.jpg", []byte("JPEGDATA"))
	e.mock.On("GET", "/attachments/8", fatest.JSON(map[string]any{"attachment": map[string]any{"url": e.mock.Ref("attachments", 8), "content_src": u, "content_type": "image/jpeg", "file_name": "receipt.jpg"}}))
	res := e.raw("freeagent_download_attachment", map[string]any{"attachment_id": 8})
	if res.IsError || len(res.Content) != 2 {
		t.Fatalf("result: %s", text(res))
	}
	img, ok := res.Content[1].(*mcp.ImageContent)
	if !ok || string(img.Data) != "JPEGDATA" || img.MIMEType != "image/jpeg" {
		t.Fatalf("content: %#v", res.Content[1])
	}
}

func TestAgedDebtors(t *testing.T) {
	e := newEnv(t)
	day := func(offset int) string { return time.Now().AddDate(0, 0, offset).Format(time.DateOnly) }
	e.mock.On("GET", "/invoices", fatest.Paged("invoices", []any{
		map[string]any{"url": e.mock.Ref("invoices", 1), "contact": e.mock.Ref("contacts", 1), "contact_name": "A Ltd", "due_on": day(5), "due_value": "100.0"},
		map[string]any{"url": e.mock.Ref("invoices", 2), "contact": e.mock.Ref("contacts", 1), "contact_name": "A Ltd", "due_on": day(-45), "due_value": "50.0"},
		map[string]any{"url": e.mock.Ref("invoices", 3), "contact": e.mock.Ref("contacts", 2), "contact_name": "B Ltd", "due_on": day(-120), "due_value": "200.0"},
	}))
	out := e.call("freeagent_get_aged_debtors", nil)
	totals := out["totals"].(map[string]any)
	if totals["total"].(float64) != 350 || totals["not_yet_due"].(float64) != 100 || totals["31_60_days"].(float64) != 50 || totals["over_90_days"].(float64) != 200 {
		t.Fatalf("totals: %v", totals)
	}
	if e.mock.Last("GET").Query.Get("view") != "open_or_overdue" {
		t.Error("didn't ask for open invoices")
	}
}

func TestOverviewCollectsPartialErrors(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/company", fatest.JSON(map[string]any{"company": map[string]any{"name": "Example Ltd", "currency": "GBP"}}))
	e.mock.On("GET", "/bank_accounts", fatest.JSON(map[string]any{"bank_accounts": []any{
		map[string]any{"url": e.mock.Ref("bank_accounts", 1), "name": "Current", "currency": "GBP", "current_balance": "1000.50", "account_number": "12345678"},
	}}))
	e.mock.On("GET", "/bank_transactions", fatest.Paged("bank_transactions", []any{map[string]any{}, map[string]any{}, map[string]any{}}))
	e.mock.On("GET", "/invoices", fatest.Paged("invoices", nil))
	e.mock.On("GET", "/bills", fatest.Paged("bills", nil))
	e.mock.On("GET", "/accounting/profit_and_loss/summary", func(fatest.Request, []string) (int, any) {
		return 403, map[string]any{"errors": map[string]any{"error": map[string]any{"message": "Access denied"}}}
	})
	out := e.call("freeagent_get_overview", nil)
	if out["company"].(map[string]any)["name"] != "Example Ltd" || out["unexplained_transactions"].(float64) != 3 {
		t.Fatalf("overview: %v", out)
	}
	acct := out["bank_accounts"].([]any)[0].(map[string]any)
	if acct["account_number"] != "****5678" {
		t.Errorf("account number not masked: %v", acct)
	}
	if errs := out["errors"].([]any); len(errs) != 1 || !strings.Contains(errs[0].(string), "profit and loss") {
		t.Errorf("errors: %v", out["errors"])
	}
}

func TestRawRequest(t *testing.T) {
	o := config.AllTools()
	o.AllowDeletes, o.AllowEmail = false, false
	o.Toolsets["raw"] = true
	e := newEnv(t, o)
	e.mock.On("GET", "/stock_items", fatest.JSON(map[string]any{"stock_items": []any{}}))
	e.call("freeagent_api_request", map[string]any{"path": "/v2/stock_items"})

	for p, want := range map[string]string{
		"/invoices/../users": "canonical",
		"/invoices/1.json":   "canonical",
		"/invoices/1x":       "canonical",
		"invoices":           "canonical",
		"/invoices/%2e%2e/x": "canonical",
	} {
		if msg := e.fail("freeagent_api_request", map[string]any{"path": p}); !strings.Contains(msg, want) {
			t.Errorf("%s: %s", p, msg)
		}
	}
	cases := []struct {
		method, path string
		body         any
		want         string
	}{
		{"DELETE", "/invoices/1", nil, "delete access"},
		{"POST", "/invoices/1/send_email", map[string]any{}, "email"},
		{"PUT", "/invoices/1/transitions/mark_as_scheduled", nil, "email"},
		{"POST", "/invoices/1/direct_debit", nil, "refused"},
		{"POST", "/users", map[string]any{"user": map[string]any{}}, "refused"},
		{"PUT", "/vat_returns/2026-03-31/mark_as_filed", nil, "refused"},
		{"PUT", "/invoices/1", map[string]any{"invoice": map[string]any{"send_thank_you_emails": true}}, "send_thank_you_emails"},
		{"PUT", "/bills/1", map[string]any{"bill": map[string]any{"bill_items": []any{map[string]any{"url": "x", "_destroy": 1}}}}, "_destroy"},
	}
	for _, c := range cases {
		args := map[string]any{"method": c.method, "path": c.path}
		if c.body != nil {
			args["body"] = c.body
		}
		if msg := e.fail("freeagent_api_request", args); !strings.Contains(msg, c.want) {
			t.Errorf("%s %s: %s", c.method, c.path, msg)
		}
	}
	for _, r := range e.mock.Requests() {
		if r.Method != "GET" {
			t.Errorf("a refused request was sent: %s %s", r.Method, r.Path)
		}
	}
	e.call("freeagent_api_request", map[string]any{"method": "PUT", "path": "/invoices/1", "body": map[string]any{"invoice": map[string]any{"comments": "x"}}})
	if e.mock.Count("PUT", "/invoices/1") != 1 {
		t.Error("an allowed write wasn't sent")
	}
}

func TestRawReadOnlyWithoutWrites(t *testing.T) {
	o := readOnly()
	o.Toolsets["raw"] = true
	e := newEnv(t, o)
	if msg := e.fail("freeagent_api_request", map[string]any{"method": "POST", "path": "/contacts", "body": map[string]any{}}); !strings.Contains(msg, "write access is disabled") {
		t.Errorf("msg: %s", msg)
	}
}

func TestAuditLog(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "audit.jsonl")
	o := config.AllTools()
	o.AuditLog = log
	e := newEnv(t, o)
	e.call("freeagent_create_contact", map[string]any{"organisation_name": "Example Ltd"})
	e.call("freeagent_create_contact", map[string]any{"organisation_name": "Preview Ltd", "dry_run": true})
	e.mock.On("GET", "/categories", fatest.JSON(map[string]any{}))
	e.call("freeagent_list_categories", nil) // reads aren't logged
	f, err := os.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var entries []map[string]any
	s := bufio.NewScanner(f)
	for s.Scan() {
		var m map[string]any
		if err := json.Unmarshal(s.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, m)
	}
	if len(entries) != 2 || entries[0]["tool"] != "freeagent_create_contact" || entries[0]["dry_run"] != false || entries[1]["dry_run"] != true {
		t.Fatalf("entries: %v", entries)
	}
	reqs := entries[0]["requests"].([]any)
	if len(reqs) != 1 || reqs[0].(map[string]any)["status"].(float64) != 201 {
		t.Errorf("requests: %v", reqs)
	}
}

func TestEstimateItemsUseTheirOwnEndpoints(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/estimates/3", fatest.JSON(map[string]any{"estimate": map[string]any{"url": e.mock.Ref("estimates", 3), "status": "Draft"}}))
	e.call("freeagent_update_estimate", map[string]any{"id": 3, "items": []any{map[string]any{"description": "Extra day", "price": 400}}, "remove_item_ids": []any{8}})
	post := e.mock.Last("POST")
	if post == nil || post.Path != "/estimate_items" {
		t.Fatalf("post: %v", post)
	}
	b := post.Body.(map[string]any)
	if b["estimate"] != e.mock.Ref("estimates", 3) || b["estimate_item"].(map[string]any)["item_type"] != nil && b["estimate_item"].(map[string]any)["description"] != "Extra day" {
		t.Errorf("body: %v", b)
	}
	if e.mock.Count("DELETE", "/estimate_items/8") != 1 {
		t.Error("line not deleted")
	}
}

func TestMoneyValidation(t *testing.T) {
	e := newEnv(t)
	msg := e.fail("freeagent_create_bill", map[string]any{"contact_id": 9, "reference": "R", "dated_on": "2026-11-01",
		"items": []any{map[string]any{"category": "359", "total_value": "12.345"}}})
	if !strings.Contains(msg, "12.345") {
		t.Errorf("msg: %s", msg)
	}
	if e.mock.Count("POST", "/bills") != 0 {
		t.Error("sent")
	}
}

func TestCategoriesKeepLeadingZeros(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/categories", fatest.JSON(map[string]any{
		"income_categories":         []any{map[string]any{"url": e.mock.Ref("categories", "001"), "nominal_code": "001", "description": "Sales"}},
		"admin_expenses_categories": []any{map[string]any{"url": e.mock.Ref("categories", "285"), "nominal_code": "285", "description": "Accommodation and Meals", "allowable_for_tax": true}},
	}))
	out := e.call("freeagent_list_categories", map[string]any{"group": "income"})
	items := out["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["nominal_code"] != "001" {
		t.Fatalf("items: %v", items)
	}
}

func TestPrompts(t *testing.T) {
	e := newEnv(t)
	res, err := e.session.ListPrompts(t.Context(), nil)
	if err != nil || len(res.Prompts) != len(PromptNames()) {
		t.Fatalf("%v %v", err, res)
	}
	got, err := e.session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "record_receipt", Arguments: map[string]string{"details": "train ticket £42"}})
	if err != nil || !strings.Contains(got.Messages[0].Content.(*mcp.TextContent).Text, "train ticket £42") {
		t.Fatalf("%v %v", err, got)
	}
	// Every tool a prompt mentions exists.
	all := toolNames(t, e.session)
	for _, p := range prompts {
		for _, word := range strings.FieldsFunc(p.text(map[string]string{}), func(r rune) bool { return !(r == '_' || r >= 'a' && r <= 'z') }) {
			if strings.HasPrefix(word, "freeagent_") {
				if _, ok := all[word]; !ok {
					t.Errorf("prompt %s mentions unknown tool %s", p.name, word)
				}
			}
		}
	}
}

func TestDescriptionsMentionOnlyRealTools(t *testing.T) {
	for _, o := range []config.Tools{readOnly(), config.AllTools()} {
		e := newEnv(t, o)
		all := toolNames(t, e.session)
		for name, tool := range all {
			for _, word := range strings.FieldsFunc(tool.Description, func(r rune) bool { return !(r == '_' || r >= 'a' && r <= 'z') }) {
				if strings.HasPrefix(word, "freeagent_") && all[word] == nil && word != "freeagent_start_auth" {
					t.Errorf("%s mentions %s, which isn't registered (writes=%v)", name, word, o.AllowWrites)
				}
			}
		}
	}
}

func hasProp(tool *mcp.Tool, name string) bool {
	schema, _ := tool.InputSchema.(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	_, ok := props[name]
	return ok
}

var _ = fa.Obj{}

func TestCreateEstimateNeedsReference(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/company", fatest.JSON(map[string]any{"company": map[string]any{"currency": "GBP"}}))
	args := map[string]any{"contact_id": 7, "dated_on": "2026-11-01", "items": []any{map[string]any{"description": "Design", "price": 500}}}
	if msg := e.fail("freeagent_create_estimate", args); !strings.Contains(msg, "reference") {
		t.Errorf("msg: %s", msg)
	}
	args["reference"] = "EST-001"
	e.call("freeagent_create_estimate", args)
	b := body(t, e.mock.Last("POST"), "estimate")
	if b["reference"] != "EST-001" || b["currency"] != "GBP" || b["status"] != "Draft" || b["estimate_type"] != "Estimate" {
		t.Errorf("body: %v", b)
	}
}

func TestEmailAddressesAreNotDates(t *testing.T) {
	e := newEnv(t)
	out := e.call("freeagent_email_invoice", map[string]any{"id": 1, "to": "a@example.com", "from": "Me <me@example.com>", "subject": "Invoice", "body": "Attached."})
	email, _ := body(t, e.mock.Last("POST"), "invoice")["email"].(map[string]any)
	if email["to"] != "a@example.com" || email["from"] != "Me <me@example.com>" || out["sent_to"] != "a@example.com" {
		t.Errorf("email: %v, result: %v", email, out)
	}
}

func TestAbsentOptionalQuantitiesAreNotSent(t *testing.T) {
	e := newEnv(t)
	e.mock.On("GET", "/company", fatest.JSON(map[string]any{"company": map[string]any{"currency": "GBP"}}))
	e.call("freeagent_create_project", map[string]any{"contact_id": 1, "name": "Website"})
	if b := body(t, e.mock.Last("POST"), "project"); b["hours_per_day"] != nil || len(b) != 5 {
		t.Errorf("create project body: %v", b)
	}
	e.call("freeagent_update_timeslip", map[string]any{"timeslip_id": 4, "comment": "x"})
	if b := body(t, e.mock.Last("PUT"), "timeslip"); len(b) != 1 || b["comment"] != "x" {
		t.Errorf("update timeslip body: %v", b)
	}
	if msg := e.fail("freeagent_update_timeslip", map[string]any{"timeslip_id": 4}); !strings.Contains(msg, "nothing to change") {
		t.Errorf("msg: %s", msg)
	}
	e.call("freeagent_update_expense", map[string]any{"expense_id": 6, "vehicle_type": "Car"})
	if b := body(t, e.mock.Last("PUT"), "expense"); len(b) != 1 || b["vehicle_type"] != "Car" {
		t.Errorf("update expense body: %v", b)
	}
}

func TestResolveVersion(t *testing.T) {
	for _, c := range []struct{ linked, module, want string }{
		{"1.2.3", "v9.9.9", "1.2.3"},
		{devVersion, "v1.4.0", "1.4.0"},
		{devVersion, "", devVersion},
		{devVersion, "(devel)", devVersion},
	} {
		if got := resolveVersion(c.linked, c.module); got != c.want {
			t.Errorf("resolveVersion(%q, %q) = %q, want %q", c.linked, c.module, got, c.want)
		}
	}
}

func TestAuthStatusSaysWhenThereIsANewerRelease(t *testing.T) {
	o := readOnly()
	e := newEnv(t, o)
	if out := e.call("freeagent_get_auth_status", nil); out["version"] != Version || out["update_available"] != nil {
		t.Errorf("without a notice: %v", out)
	}
	o.UpdateNotice = func() string { return "freeagent-mcp 9.9.9 has been released" }
	if out := newEnv(t, o).call("freeagent_get_auth_status", nil); out["update_available"] != "freeagent-mcp 9.9.9 has been released" {
		t.Errorf("with a notice: %v", out)
	}
}
