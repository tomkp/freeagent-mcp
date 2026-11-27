// Command sandbox-check exercises freeagent-mcp's tools against a real FreeAgent account
// and reports what works. It runs the tools in-process through an MCP client, exactly as
// an assistant would call them.
//
//	go run ./cmd/sandbox-check            read-only checks (safe on any account)
//	go run ./cmd/sandbox-check -writes    also create, change and delete test records (sandbox only)
//
// Settings come from the environment, or from .env.sandbox when it exists (see -env-file).
// A JSON report of every call is written to sandbox-check-report.json.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/tools"
)

// A 1x1 PNG, used as a receipt.
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

type entry struct {
	Step     string         `json:"step"`
	Tool     string         `json:"tool"`
	Args     map[string]any `json:"args,omitempty"`
	Status   string         `json:"status"` // pass, fail, skip
	Note     string         `json:"note,omitempty"`
	Result   string         `json:"result,omitempty"`
	Duration string         `json:"duration"`
}

type runner struct {
	ctx     context.Context
	session *mcp.ClientSession
	log     []entry
	pass    int
	fail    int
	skip    int
	verbose bool
}

// call runs a tool and records the outcome. It returns the decoded result (nil on failure).
func (r *runner) call(step, tool string, args map[string]any, check func(map[string]any) string) map[string]any {
	start := time.Now()
	e := entry{Step: step, Tool: tool, Args: args}
	res, err := r.session.CallTool(r.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	e.Duration = time.Since(start).Round(time.Millisecond).String()
	var out map[string]any
	switch {
	case err != nil:
		e.Status, e.Note = "fail", err.Error()
	case res.IsError:
		e.Status, e.Note = "fail", firstText(res)
	default:
		text := firstText(res)
		e.Result = text
		if json.Unmarshal([]byte(text), &out) != nil {
			out = map[string]any{"_text": text}
		}
		e.Status = "pass"
		if check != nil {
			if problem := check(out); problem != "" {
				e.Status, e.Note = "fail", problem
				out = nil
			}
		}
	}
	r.record(e)
	if e.Status != "pass" {
		return nil
	}
	return out
}

// refuse runs a tool that must be refused with an error containing want.
func (r *runner) refuse(step, tool string, args map[string]any, want string) {
	start := time.Now()
	e := entry{Step: step, Tool: tool, Args: args, Status: "pass", Note: "refused as expected"}
	res, err := r.session.CallTool(r.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	e.Duration = time.Since(start).Round(time.Millisecond).String()
	switch {
	case err != nil:
		e.Status, e.Note = "fail", err.Error()
	case !res.IsError:
		e.Status, e.Note, e.Result = "fail", "was not refused", firstText(res)
	case !strings.Contains(firstText(res), want):
		e.Status, e.Note = "fail", "refused for another reason: "+firstText(res)
	}
	r.record(e)
}

func (r *runner) skipStep(step, tool, why string) {
	r.record(entry{Step: step, Tool: tool, Status: "skip", Note: why, Duration: "0s"})
}

func (r *runner) record(e entry) {
	r.log = append(r.log, e)
	mark := map[string]string{"pass": "✓", "fail": "✗", "skip": "–"}[e.Status]
	switch e.Status {
	case "pass":
		r.pass++
	case "fail":
		r.fail++
	default:
		r.skip++
	}
	line := fmt.Sprintf("%s %-42s %s", mark, e.Step, e.Tool)
	if e.Note != "" {
		note := strings.ReplaceAll(e.Note, "\n", " ")
		if len(note) > 220 && !r.verbose {
			note = note[:220] + "…"
		}
		line += "\n    " + note
	}
	fmt.Println(line)
}

func firstText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			return t.Text
		}
	}
	return ""
}

// id reads a numeric id field from a result.
func id(o map[string]any, key string) any {
	if o == nil {
		return nil
	}
	if v, ok := o[key].(float64); ok {
		return int64(v)
	}
	return nil
}

func items(o map[string]any) []map[string]any {
	var out []map[string]any
	list, _ := o["items"].([]any)
	for _, it := range list {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func loadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			os.Setenv(k, v)
		}
	}
	return s.Err()
}

func main() {
	writes := flag.Bool("writes", false, "also create, change and delete test records (sandbox only)")
	keep := flag.Bool("keep", false, "with -writes: leave the test records in place instead of deleting them")
	envFile := flag.String("env-file", ".env.sandbox", "file of KEY=VALUE settings to load (ignored if missing)")
	report := flag.String("report", "sandbox-check-report.json", "where to write the JSON report")
	verbose := flag.Bool("v", false, "print full error messages")
	flag.Parse()

	if err := loadEnvFile(*envFile); err == nil {
		fmt.Printf("Loaded settings from %s\n", *envFile)
	}
	os.Setenv("MCP_TRANSPORT", "stdio")
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		fatal(err)
	}
	sandbox := cfg.FreeAgent.APIURL == config.SandboxAPIURL
	if *writes && !sandbox {
		fatal(fmt.Errorf("-writes only runs against the sandbox (set FREEAGENT_SANDBOX=true); this is configured for %s", cfg.FreeAgent.APIURL))
	}
	cfg.FreeAgent.UserAgent = "freeagent-mcp-sandbox-check/" + tools.Version
	client, err := freeagent.New(cfg.FreeAgent)
	if err != nil {
		fatal(err)
	}
	if !client.Auth.HasCredentials() {
		fatal(fmt.Errorf("not logged in. Run: go run ./cmd/freeagent-mcp login (with the same settings), then try again"))
	}

	opts := config.AllTools()
	opts.AllowWrites, opts.AllowDeletes = *writes, *writes
	opts.AllowEmail = false // never email anyone from a test
	opts.APIURL = cfg.FreeAgent.APIURL
	server := tools.NewServer(client, opts, nil)
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "sandbox-check", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		fatal(err)
	}
	defer session.Close()

	env := "PRODUCTION (read-only checks)"
	if sandbox {
		env = "sandbox"
	}
	fmt.Printf("Checking freeagent-mcp against %s: %s\n\n", env, cfg.FreeAgent.APIURL)
	r := &runner{ctx: ctx, session: session, verbose: *verbose}
	started := time.Now()
	ids := readChecks(r)
	if *writes {
		fmt.Println()
		writeChecks(r, ids, !*keep)
	}

	fmt.Printf("\n%d passed, %d failed, %d skipped in %s\n", r.pass, r.fail, r.skip, time.Since(started).Round(time.Second))
	b, _ := json.MarshalIndent(r.log, "", "  ")
	if err := os.WriteFile(*report, b, 0o600); err == nil {
		fmt.Printf("Full report: %s\n", *report)
	}
	if r.fail > 0 {
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "sandbox-check:", err)
	os.Exit(2)
}

// found holds what the read-only checks discovered, for the write checks.
type found struct {
	bankAccountID any
	userID        any
	// category is an admin expenses nominal code that exists in this company.
	category string
	// vat reports whether the company is VAT registered, so lines get a VAT rate.
	vat bool
}

func readChecks(r *runner) found {
	var f found
	today := time.Now()
	from := today.AddDate(0, -3, 0).Format(time.DateOnly)
	to := today.Format(time.DateOnly)

	fmt.Println("Read-only checks")
	r.call("auth status", "freeagent_get_auth_status", nil, func(o map[string]any) string {
		if o["authenticated"] != true {
			return fmt.Sprintf("not authenticated: %v", o["error"])
		}
		return ""
	})
	if me := r.call("current user", "freeagent_get_current_user", nil, nil); me != nil {
		f.userID = id(me, "id")
		fmt.Printf("    logged in as %v (%v)\n", me["name"], me["permission"])
	}
	if co := r.call("company", "freeagent_get_company", nil, func(o map[string]any) string {
		if o["name"] == nil {
			return "no company name"
		}
		return ""
	}); co != nil {
		f.vat = co["sales_tax_registration"] != nil
		fmt.Printf("    company %v (%v, %v, VAT registered: %v)\n", co["name"], co["type"], co["currency"], f.vat)
	}
	if cats := r.call("categories", "freeagent_list_categories", map[string]any{"group": "admin_expenses"}, func(o map[string]any) string {
		if len(items(o)) == 0 {
			return "no admin expense categories"
		}
		return ""
	}); cats != nil {
		f.category = fmt.Sprint(items(cats)[0]["nominal_code"])
		for _, c := range items(cats) {
			if c["nominal_code"] == "285" { // Accommodation and Meals, in every UK company
				f.category = "285"
			}
		}
		r.call("category "+f.category, "freeagent_get_category", map[string]any{"nominal_code": f.category}, nil)
	}
	r.call("users", "freeagent_list_users", nil, nil)
	r.call("contacts", "freeagent_list_contacts", map[string]any{"view": "all", "per_page": 5}, nil)
	r.call("contacts, all pages", "freeagent_list_contacts", map[string]any{"all": true, "limit": 250, "fields": []any{"id", "name"}}, nil)
	r.call("invoices", "freeagent_list_invoices", map[string]any{"per_page": 5}, nil)
	r.call("open invoices with lines", "freeagent_list_invoices", map[string]any{"view": "open_or_overdue", "with_items": true, "per_page": 5}, nil)
	r.call("credit notes", "freeagent_list_credit_notes", map[string]any{"per_page": 5}, nil)
	r.call("estimates", "freeagent_list_estimates", map[string]any{"per_page": 5}, nil)
	r.call("recurring invoices", "freeagent_list_recurring_invoices", nil, nil)
	r.call("bills", "freeagent_list_bills", map[string]any{"from_date": from, "to_date": to, "per_page": 5}, nil)
	r.call("expenses", "freeagent_list_expenses", map[string]any{"from_date": from, "to_date": to, "per_page": 5}, nil)
	r.call("mileage settings", "freeagent_get_mileage_settings", nil, nil)
	if banks := r.call("bank accounts", "freeagent_list_bank_accounts", nil, nil); banks != nil {
		for _, b := range items(banks) {
			if b["type"] == "StandardBankAccount" || f.bankAccountID == nil {
				f.bankAccountID = id(b, "id")
			}
		}
	}
	if f.bankAccountID != nil {
		r.call("bank transactions", "freeagent_list_bank_transactions", map[string]any{"bank_account_id": f.bankAccountID, "per_page": 5}, nil)
		r.call("unexplained transactions", "freeagent_list_bank_transactions", map[string]any{"bank_account_id": f.bankAccountID, "view": "unexplained", "per_page": 5}, nil)
		r.call("explanations", "freeagent_list_bank_transaction_explanations", map[string]any{"bank_account_id": f.bankAccountID, "per_page": 5}, nil)
		r.call("bank account", "freeagent_get_bank_account", map[string]any{"bank_account_id": f.bankAccountID}, nil)
	} else {
		r.skipStep("bank transactions", "freeagent_list_bank_transactions", "no bank account in this company")
	}
	r.call("projects", "freeagent_list_projects", nil, nil)
	r.call("tasks", "freeagent_list_tasks", nil, nil)
	r.call("timeslips", "freeagent_list_timeslips", map[string]any{"from_date": from, "to_date": to}, nil)
	r.call("profit and loss", "freeagent_get_profit_and_loss", nil, nil)
	r.call("balance sheet", "freeagent_get_balance_sheet", nil, nil)
	r.call("trial balance", "freeagent_get_trial_balance", map[string]any{"limit": 10}, nil)
	r.call("cash flow", "freeagent_get_cashflow", map[string]any{"from_date": from, "to_date": to}, nil)
	r.call("ledger transactions", "freeagent_list_accounting_transactions", map[string]any{"per_page": 5}, nil)
	r.call("journal sets", "freeagent_list_journal_sets", nil, nil)
	r.call("aged debtors", "freeagent_get_aged_debtors", nil, nil)
	r.call("aged creditors", "freeagent_get_aged_creditors", nil, nil)
	r.call("VAT returns", "freeagent_list_vat_returns", nil, nil)
	r.call("corporation tax returns", "freeagent_list_corporation_tax_returns", nil, nil)
	r.call("tax timeline", "freeagent_get_tax_timeline", nil, nil)
	r.call("overview", "freeagent_get_overview", nil, func(o map[string]any) string {
		if errs, ok := o["errors"].([]any); ok && len(errs) > 0 {
			return fmt.Sprintf("partial: %v", errs)
		}
		return ""
	})
	return f
}

func writeChecks(r *runner, f found, cleanup bool) {
	fmt.Println("Write checks (sandbox)")
	tag := "mcp-test-" + time.Now().Format("0102-150405")
	if f.category == "" {
		f.category = "285"
	}
	cat := f.category
	// vat adds a VAT rate to a line when the company is VAT registered.
	vat := func(line map[string]any, rate int) map[string]any {
		if f.vat {
			line["sales_tax_rate"] = rate
		}
		return line
	}
	today := time.Now().Format(time.DateOnly)
	var deletes []func()
	defer func() {
		if !cleanup {
			fmt.Println("\nLeaving the test records in place (-keep).")
			return
		}
		fmt.Println("\nCleaning up")
		for i := len(deletes) - 1; i >= 0; i-- {
			deletes[i]()
		}
	}()
	del := func(step, tool string, args map[string]any) {
		deletes = append(deletes, func() { r.call(step, tool, args, nil) })
	}

	// A bank account of our own, so payments and statement uploads don't touch existing ones.
	bank := r.call("create test bank account", "freeagent_api_request", map[string]any{"method": "POST", "path": "/bank_accounts",
		"body": map[string]any{"bank_account": map[string]any{"type": "StandardBankAccount", "name": "Test " + tag, "bank_name": "Test Bank", "opening_balance": "0.0"}}}, nil)
	var bankID any
	if b, ok := bank["bank_account"].(map[string]any); ok {
		if u, ok := b["url"].(string); ok {
			if n, err := strconv.ParseInt(u[strings.LastIndex(u, "/")+1:], 10, 64); err == nil {
				bankID = n
				del("delete test bank account", "freeagent_api_request", map[string]any{"method": "DELETE", "path": fmt.Sprintf("/bank_accounts/%d", n)})
			}
		}
	}
	if bankID == nil {
		bankID = f.bankAccountID
	}

	// Contacts.
	r.call("create contact (dry run)", "freeagent_create_contact", map[string]any{"organisation_name": "Dry Run " + tag, "dry_run": true}, func(o map[string]any) string {
		if o["dry_run"] != true || o["would_send"] == nil {
			return "no preview"
		}
		return ""
	})
	contact := r.call("create contact", "freeagent_create_contact", map[string]any{"organisation_name": "Example Client " + tag, "email": "client@example.com",
		"default_payment_terms_in_days": 14, "country": "United Kingdom"}, nil)
	contactID := id(contact, "id")
	if contactID == nil {
		r.skipStep("everything that needs a contact", "-", "creating the contact failed")
		return
	}
	del("delete contact", "freeagent_delete_contact", map[string]any{"contact_id": contactID})
	r.call("update contact (dry run diff)", "freeagent_update_contact", map[string]any{"contact_id": contactID, "town": "Leeds", "dry_run": true}, func(o map[string]any) string {
		if o["changes"] == nil {
			return "no diff in preview"
		}
		return ""
	})
	r.call("update contact", "freeagent_update_contact", map[string]any{"contact_id": contactID, "town": "Leeds"}, func(o map[string]any) string {
		if !strings.Contains(fmt.Sprint(o["address"]), "Leeds") {
			return "town not changed"
		}
		return ""
	})
	r.call("add note", "freeagent_add_note", map[string]any{"contact_id": contactID, "note": "Test note " + tag}, nil)
	r.call("list notes", "freeagent_list_notes", map[string]any{"contact_id": contactID}, nil)

	// Invoices.
	inv := r.call("create invoice", "freeagent_create_invoice", map[string]any{"contact_id": contactID, "dated_on": today, "comments": "Test " + tag,
		"items": []any{
			vat(map[string]any{"description": "Consulting", "price": 450, "quantity": 2, "item_type": "Days"}, 20),
			vat(map[string]any{"description": "Expenses", "price": "12.50", "item_type": "Expenses"}, 0),
		}}, func(o map[string]any) string {
		if o["payment_terms_days"] != float64(14) {
			return fmt.Sprintf("payment terms %v, want the contact's 14", o["payment_terms_days"])
		}
		return ""
	})
	invID := id(inv, "id")
	if invID != nil {
		del("delete invoice", "freeagent_delete_invoice", map[string]any{"id": invID})
		got := r.call("get invoice", "freeagent_get_invoice", map[string]any{"id": invID}, func(o map[string]any) string {
			if its, _ := o["items"].([]any); len(its) != 2 {
				return fmt.Sprintf("%d lines, want 2", len(its))
			}
			return ""
		})
		var lineIDs []any
		if its, ok := got["items"].([]any); ok {
			for _, it := range its {
				lineIDs = append(lineIDs, id(it.(map[string]any), "item_id"))
			}
		}
		if len(lineIDs) == 2 && lineIDs[0] != nil {
			r.call("update invoice line + add line", "freeagent_update_invoice", map[string]any{"id": invID, "comments": "Updated " + tag,
				"items": []any{map[string]any{"item_id": lineIDs[0], "price": 500}, vat(map[string]any{"description": "Travel", "price": 30}, 20)}},
				func(o map[string]any) string {
					if its, _ := o["items"].([]any); len(its) != 3 {
						return fmt.Sprintf("%d lines after update, want 3", len(its))
					}
					return ""
				})
			r.call("remove invoice line", "freeagent_update_invoice", map[string]any{"id": invID, "remove_item_ids": []any{lineIDs[1]}}, func(o map[string]any) string {
				if its, _ := o["items"].([]any); len(its) != 2 {
					return fmt.Sprintf("%d lines after removing one, want 2", len(its))
				}
				return ""
			})
		}
		r.call("invoice PDF", "freeagent_download_invoice_pdf", map[string]any{"id": invID}, nil)
		sent := r.call("mark invoice sent", "freeagent_mark_invoice", map[string]any{"id": invID, "status": "sent"}, func(o map[string]any) string {
			if o["status"] == "Draft" {
				return "still Draft"
			}
			return ""
		})
		if sent != nil && bankID != nil {
			exp := r.call("pay invoice (explain new bank txn)", "freeagent_explain_bank_transaction", map[string]any{"bank_account_id": bankID,
				"paid_invoice_id": invID, "gross_value": fmt.Sprint(sent["total"]), "dated_on": today}, nil)
			r.call("invoice is paid", "freeagent_get_invoice", map[string]any{"id": invID}, func(o map[string]any) string {
				if o["status"] != "Paid" {
					return fmt.Sprintf("status %v, want Paid", o["status"])
				}
				return ""
			})
			if eid := id(exp, "explanation_id"); eid != nil {
				r.call("unpay invoice (delete explanation)", "freeagent_delete_bank_transaction_explanation", map[string]any{"explanation_id": eid}, nil)
				if tid := id(exp, "bank_transaction_id"); tid != nil {
					r.call("delete bank transaction", "freeagent_delete_bank_transaction", map[string]any{"bank_transaction_id": tid}, nil)
				}
			}
		}
		r.call("mark invoice draft", "freeagent_mark_invoice", map[string]any{"id": invID, "status": "draft"}, nil)
		if dup := r.call("duplicate invoice", "freeagent_duplicate_invoice", map[string]any{"id": invID}, nil); id(dup, "id") != nil {
			del("delete duplicate invoice", "freeagent_delete_invoice", map[string]any{"id": id(dup, "id")})
		}
	}

	// Credit notes and estimates.
	if cn := r.call("create credit note", "freeagent_create_credit_note", map[string]any{"contact_id": contactID, "dated_on": today,
		"items": []any{vat(map[string]any{"description": "Refund", "price": -100}, 20)}}, nil); id(cn, "id") != nil {
		del("delete credit note", "freeagent_delete_credit_note", map[string]any{"id": id(cn, "id")})
		r.call("credit note PDF", "freeagent_download_credit_note_pdf", map[string]any{"id": id(cn, "id")}, nil)
	}
	if est := r.call("create estimate", "freeagent_create_estimate", map[string]any{"contact_id": contactID, "dated_on": today, "reference": "EST-" + tag,
		"items": []any{vat(map[string]any{"description": "Website design", "price": 1500, "item_type": "Services"}, 20)}}, nil); id(est, "id") != nil {
		estID := id(est, "id")
		del("delete estimate", "freeagent_delete_estimate", map[string]any{"id": estID})
		r.call("add estimate line", "freeagent_update_estimate", map[string]any{"id": estID, "items": []any{vat(map[string]any{"description": "Hosting", "price": 120}, 20)}},
			func(o map[string]any) string {
				if its, _ := o["items"].([]any); len(its) != 2 {
					return fmt.Sprintf("%d lines, want 2", len(its))
				}
				return ""
			})
		r.call("mark estimate sent", "freeagent_mark_estimate", map[string]any{"id": estID, "status": "sent"}, nil)
		r.call("mark estimate approved", "freeagent_mark_estimate", map[string]any{"id": estID, "status": "approved"}, nil)
		if conv := r.call("convert estimate to invoice", "freeagent_convert_estimate_to_invoice", map[string]any{"id": estID}, nil); id(conv, "invoice_id") != nil {
			del("delete invoice from estimate", "freeagent_delete_invoice", map[string]any{"id": id(conv, "invoice_id")})
		}
	}

	// Bills and attachments.
	if bill := r.call("create bill with receipt", "freeagent_create_bill", map[string]any{"contact_id": contactID, "reference": "BILL-" + tag, "dated_on": today,
		"items":      []any{vat(map[string]any{"category": cat, "description": "Hosting", "total_value": 96}, 20)},
		"attachment": map[string]any{"filename": "receipt.png", "content_base64": tinyPNG}}, nil); id(bill, "id") != nil {
		billID := id(bill, "id")
		del("delete bill", "freeagent_delete_bill", map[string]any{"bill_id": billID})
		got := r.call("get bill", "freeagent_get_bill", map[string]any{"bill_id": billID}, func(o map[string]any) string {
			if o["attachment"] == nil {
				return "no attachment on the bill"
			}
			return ""
		})
		if att, ok := got["attachment"].(map[string]any); ok && id(att, "attachment_id") != nil {
			r.call("download attachment", "freeagent_download_attachment", map[string]any{"attachment_id": id(att, "attachment_id")}, nil)
		}
		r.call("add bill line", "freeagent_update_bill", map[string]any{"bill_id": billID, "items": []any{map[string]any{"category": cat, "description": "Domain", "total_value": 12}}},
			func(o map[string]any) string {
				if its, _ := o["items"].([]any); len(its) != 2 {
					return fmt.Sprintf("%d lines, want 2", len(its))
				}
				return ""
			})
	}

	// Expenses.
	if exp := r.call("create expense with receipt", "freeagent_create_expense", map[string]any{"dated_on": today, "category": cat, "description": "Lunch " + tag,
		"amount": "18.40", "attachment": map[string]any{"filename": "lunch.png", "content_base64": tinyPNG}}, func(o map[string]any) string {
		if o["amount"] != 18.4 {
			return fmt.Sprintf("amount %v, want 18.4 (check the sign convention)", o["amount"])
		}
		return ""
	}); id(exp, "id") != nil {
		del("delete expense", "freeagent_delete_expense", map[string]any{"expense_id": id(exp, "id")})
		r.call("update expense", "freeagent_update_expense", map[string]any{"expense_id": id(exp, "id"), "description": "Client lunch " + tag}, nil)
	}
	if m := r.call("create mileage claim", "freeagent_create_expense", map[string]any{"dated_on": today, "category": "Mileage", "description": "Client visit " + tag,
		"mileage": 30, "vehicle_type": "Car", "engine_type": "Petrol"}, nil); id(m, "id") != nil {
		del("delete mileage claim", "freeagent_delete_expense", map[string]any{"expense_id": id(m, "id")})
	}

	// Projects and time.
	if p := r.call("create project", "freeagent_create_project", map[string]any{"contact_id": contactID, "name": "Project " + tag, "normal_billing_rate": 60, "billing_period": "hour"}, nil); id(p, "id") != nil {
		projectID := id(p, "id")
		del("delete project", "freeagent_api_request", map[string]any{"method": "DELETE", "path": fmt.Sprintf("/projects/%v", projectID)})
		if task := r.call("create task", "freeagent_create_task", map[string]any{"project_id": projectID, "name": "Development", "billing_rate": 60, "billing_period": "hour"}, nil); id(task, "id") != nil {
			slips := r.call("record time", "freeagent_create_timeslips", map[string]any{"timeslips": []any{
				map[string]any{"dated_on": today, "hours": 2.5, "project_id": projectID, "task_id": id(task, "id"), "comment": "Test " + tag},
			}}, nil)
			created, _ := slips["created"].([]any)
			var slipID any
			if len(created) > 0 {
				slipID = id(created[0].(map[string]any), "id")
			}
			if slipID == nil && slips != nil {
				r.skipStep("timeslip updates and timer", "freeagent_update_timeslip", "the created timeslip's ID wasn't returned")
			}
			if slipID != nil {
				del("delete timeslip", "freeagent_delete_timeslip", map[string]any{"timeslip_id": slipID})
				r.call("update timeslip", "freeagent_update_timeslip", map[string]any{"timeslip_id": slipID, "hours": 3}, nil)
				r.call("start timer", "freeagent_timeslip_timer", map[string]any{"timeslip_id": slipID, "action": "start"}, nil)
				r.call("stop timer", "freeagent_timeslip_timer", map[string]any{"timeslip_id": slipID, "action": "stop"}, nil)
			}
			r.call("unbilled time", "freeagent_list_timeslips", map[string]any{"project_id": projectID, "view": "unbilled"}, nil)
		}
	}

	// Banking: a statement upload, and explaining one of its lines with a category.
	if bankID != nil {
		r.call("upload statement", "freeagent_upload_bank_statement", map[string]any{"bank_account_id": bankID, "transactions": []any{
			map[string]any{"dated_on": today, "amount": "-23.99", "description": "TEST STATIONERY " + tag},
		}}, nil)
		txns := r.call("find uploaded transaction", "freeagent_list_bank_transactions", map[string]any{"bank_account_id": bankID, "view": "unexplained"}, func(o map[string]any) string {
			if len(items(o)) == 0 {
				return "the uploaded line isn't there (the import may be asynchronous; rerun to check)"
			}
			return ""
		})
		if found := items(txns); len(found) > 0 {
			tid := id(found[0], "id")
			r.call("explain with category (dry run)", "freeagent_explain_bank_transaction", map[string]any{"bank_transaction_id": tid, "category": cat, "description": "Stationery", "dry_run": true}, nil)
			if e := r.call("explain with category", "freeagent_explain_bank_transaction", map[string]any{"bank_transaction_id": tid, "category": cat, "description": "Stationery"}, nil); id(e, "explanation_id") != nil {
				r.call("update explanation", "freeagent_update_bank_transaction_explanation", map[string]any{"explanation_id": id(e, "explanation_id"), "description": "Office stationery"}, nil)
				r.call("delete explanation", "freeagent_delete_bank_transaction_explanation", map[string]any{"explanation_id": id(e, "explanation_id")}, nil)
			}
			del("delete uploaded transaction", "freeagent_delete_bank_transaction", map[string]any{"bank_transaction_id": tid})
		}
	} else {
		r.skipStep("bank checks", "-", "no bank account")
	}

	// The guards: these must be refused without sending anything.
	r.refuse("email flag refused", "freeagent_update_contact", map[string]any{"contact_id": contactID, "changes": map[string]any{"send_x_emails": true}}, "FREEAGENT_ALLOW_EMAIL")
	r.refuse("scheduling an email refused", "freeagent_mark_invoice", map[string]any{"id": 1, "status": "scheduled"}, "status")
	r.refuse("raw direct debit refused", "freeagent_api_request", map[string]any{"method": "POST", "path": "/invoices/1/direct_debit"}, "refused")
}
