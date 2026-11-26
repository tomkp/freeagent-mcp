package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type prompt struct {
	name, title, description string
	args                     []*mcp.PromptArgument
	text                     func(args map[string]string) string
}

func or(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

var prompts = []prompt{
	{
		name: "business_health_check", title: "Business health check",
		description: "A plain-English review of the business: cash in the bank, money owed to and by you, overdue invoices, unpaid bills, unexplained transactions and anything that needs attention.",
		text: func(map[string]string) string {
			return `Give me a health check of my business from FreeAgent.
1. freeagent_get_overview: company, bank balances, unexplained transactions, money owed by customers and to suppliers, profit and loss so far this year.
2. freeagent_get_aged_debtors: who owes me money and how overdue it is.
3. freeagent_get_aged_creditors: what I owe suppliers.
4. freeagent_get_tax_timeline: tax deadlines and payments coming up in the next three months (skip if not permitted).
Report: a one-line verdict, then cash position, money owed to me (with overdue detail), money I owe, profit so far, upcoming tax, and a short to-do list ordered by importance (for example chasing invoices, explaining bank transactions, upcoming deadlines). Keep healthy areas to one line. Don't change anything.`
		},
	},
	{
		name: "chase_overdue_invoices", title: "Chase overdue invoices",
		description: "Find overdue sales invoices and draft polite chasing emails for each customer.",
		args:        []*mcp.PromptArgument{{Name: "days_overdue", Description: "Only invoices at least this many days overdue (default 1)"}},
		text: func(a map[string]string) string {
			return fmt.Sprintf(`Find my overdue sales invoices in FreeAgent and help me chase them.
1. freeagent_list_invoices (view: overdue, all: true) and keep invoices whose due date is at least %s day(s) before today.
2. Group them by customer; use freeagent_get_contact for each customer's billing email.
3. For each customer, draft a short, polite chasing email listing invoice references, dates, amounts due and days overdue, with a friendlier tone for first reminders and firmer for anything over 60 days.
Show me the drafts. Don't send anything or change any records unless I ask; if I ask you to send, use freeagent_email_invoice only after I confirm the recipients and message.`, or(a["days_overdue"], "1"))
		},
	},
	{
		name: "explain_bank_transactions", title: "Explain bank transactions",
		description: "Work through unexplained bank transactions, suggesting a category, invoice, bill or transfer for each.",
		args: []*mcp.PromptArgument{
			{Name: "bank_account", Description: "Which bank account (name or ID; default: every account with unexplained transactions)"},
			{Name: "limit", Description: "How many transactions to go through (default 20)"},
		},
		text: func(a map[string]string) string {
			return fmt.Sprintf(`Help me explain my unexplained bank transactions in FreeAgent (bank account: %s), up to %s of them, oldest first.
1. freeagent_list_bank_accounts, then freeagent_list_bank_transactions (view: unexplained) for the account(s).
2. Gather what they might match: freeagent_list_invoices (view: open_or_overdue) for money in, freeagent_list_bills (view: open_or_overdue) for money out, the other bank accounts for transfers, freeagent_list_users for payments to directors, and freeagent_list_categories for everything else. freeagent_list_bank_transaction_explanations shows how similar past transactions were explained.
3. For each transaction, propose one explanation: the invoice or bill it pays (matching amount and customer or supplier), a transfer, a payment to or from a user, or a category with VAT rate and a short description. Say how confident you are and flag anything that might be personal or that you can't tell.
Show me the proposals as a table and wait for my go-ahead. Then explain the ones I approve with freeagent_explain_bank_transaction (one call each), and report what was done.`, or(a["bank_account"], "all"), or(a["limit"], "20"))
		},
	},
	{
		name: "review_guessed_explanations", title: "Review FreeAgent's guesses",
		description: "Check the bank transactions FreeAgent explained itself and marked for review (waiting for approval): the category and VAT of each, then approve or correct them.",
		args: []*mcp.PromptArgument{
			{Name: "bank_account", Description: "Which bank account (name or ID; default: every account)"},
			{Name: "limit", Description: "How many transactions to go through (default 50)"},
		},
		text: func(a map[string]string) string {
			return fmt.Sprintf(`Review the bank transactions FreeAgent explained itself and marked for review, waiting for my approval (bank account: %s), up to %s of them, oldest first.
1. freeagent_list_bank_accounts, then freeagent_list_bank_transactions (view: marked_for_review, all: true) for the account(s). freeagent_get_bank_transaction shows each one's guessed explanation: its ID, category, VAT rate and description.
2. FreeAgent guesses by copying how a similar transaction was explained before, so one wrong approval repeats every month. Judge each guess on its merits, not by the previous month: freeagent_list_bank_transaction_explanations shows how the same supplier was explained over time, and when that changed.
3. Check the category with freeagent_list_categories, and the VAT rate against what the supplier actually charges: the VAT on the receipt or invoice is what counts. Suppliers outside the UK usually charge no UK VAT (0%%; whether reverse charge applies is a question for the accountant). If the company isn't VAT registered (freeagent_get_company), there's no VAT to reclaim. If I can give you the receipts or invoices, ask for the ones you need.
4. Show me a table: date, amount, description, FreeAgent's guess, and your verdict (approve as it is, or change the category or VAT, with a one-line reason and how sure you are). Flag anything that might be personal, and any transaction in a period whose VAT return is already filed (freeagent_list_vat_returns), because changing its VAT changes a filed return.
5. Wait for my go-ahead. Then approve each one I agree with by calling freeagent_update_bank_transaction_explanation with changes: {"marked_for_review": false}, with any corrected category or VAT in the same call, and report what was done.`, or(a["bank_account"], "all"), or(a["limit"], "50"))
		},
	},
	{
		name: "record_receipt", title: "Record a receipt or bill",
		description: "Turn a receipt, bill or description of a purchase into a correctly categorised FreeAgent bill, expense claim or bank transaction explanation.",
		args:        []*mcp.PromptArgument{{Name: "details", Description: "What was bought: supplier, date, amount, how it was paid (or attach the receipt image)", Required: true}},
		text: func(a map[string]string) string {
			return fmt.Sprintf(`Record this purchase in FreeAgent: %s
1. Work out the supplier, date, total, VAT and what it was for. If anything important is missing or ambiguous, ask me.
2. Decide how it should be recorded, and tell me why:
   - paid personally by me or an employee, to claim back: an expense (freeagent_create_expense);
   - a supplier invoice to pay later, or already paid from the business account: a bill (freeagent_create_bill), then if it's been paid, explain the bank transaction with paid_bill_id;
   - a small card payment from the business account with no invoice: explain the bank transaction directly with a category (freeagent_explain_bank_transaction).
3. Choose the category with freeagent_list_categories and the VAT rate (check freeagent_get_company for VAT registration). Explain your choice briefly, especially for anything that might not be allowable or might be personal.
4. For a bill, find the supplier with freeagent_list_contacts (view: suppliers, search); if it doesn't exist, plan to create it.
5. Show me a summary of what you'll create and wait for my go-ahead, then create it, attaching the receipt if I gave one.`, a["details"])
		},
	},
	{
		name: "create_invoice", title: "Create an invoice",
		description: "Raise a sales invoice for a customer, checking the customer, VAT, payment terms and bank details.",
		args: []*mcp.PromptArgument{
			{Name: "customer", Description: "Who to invoice", Required: true},
			{Name: "work", Description: "What to invoice for, with amounts or day rates", Required: true},
		},
		text: func(a map[string]string) string {
			return fmt.Sprintf(`Create a sales invoice in FreeAgent for %s for: %s
1. Find the customer with freeagent_list_contacts (search). If there's no match, ask me for their details and create them with freeagent_create_contact.
2. Check my company's VAT registration with freeagent_get_company, and choose the VAT rate for each line (and ec_status for customers abroad).
3. If the work was tracked as time, check freeagent_list_timeslips (view: unbilled) for the customer's projects.
4. Show me the draft lines, VAT, total, payment terms and due date, and wait for my go-ahead before freeagent_create_invoice.
5. Ask whether to mark it as sent (freeagent_mark_invoice) and, if email is enabled, whether to email it to the customer.`, a["customer"], a["work"])
		},
	},
	{
		name: "period_summary", title: "Period summary",
		description: "Income, spending, profit and cash for a month, quarter or year, for example to prepare for a VAT return or year end.",
		args: []*mcp.PromptArgument{
			{Name: "from", Description: "First day (YYYY-MM-DD)", Required: true},
			{Name: "to", Description: "Last day (YYYY-MM-DD)", Required: true},
		},
		text: func(a map[string]string) string {
			return fmt.Sprintf(`Summarise my business in FreeAgent from %s to %s.
1. Profit: freeagent_get_profit_and_loss for the period (it must be within one accounting year; split it if not).
2. Cash: freeagent_get_cashflow for money in and out by month, and freeagent_list_bank_accounts for current balances.
3. Biggest costs: freeagent_get_trial_balance for the period, and list the largest expense categories.
4. Sales by customer: freeagent_list_invoices (all: true, view: last_12_months), keeping invoices dated in the period.
5. VAT: if the company is VAT registered (freeagent_get_company), freeagent_list_vat_returns for returns covering the period, with freeagent_get_vat_return for the boxes.
Present it as a short report with tables. Don't change anything.`, a["from"], a["to"])
		},
	},
	{
		name: "invoice_unbilled_time", title: "Invoice unbilled time",
		description: "Turn unbilled timeslips on a project into a draft invoice.",
		args:        []*mcp.PromptArgument{{Name: "project", Description: "Which project (name or ID)", Required: true}},
		text: func(a map[string]string) string {
			return fmt.Sprintf(`Invoice the unbilled time on the FreeAgent project %s.
1. Find the project with freeagent_list_projects (search) and its tasks and rates with freeagent_list_tasks.
2. freeagent_list_timeslips (view: unbilled, project_id, all: true): total the hours by task, and work out the amount at each task's (or the project's) billing rate.
3. Show me the proposed invoice lines (in hours or days, matching the billing period), VAT and total, and wait for my go-ahead.
4. Create a draft with freeagent_create_invoice (project_id set, extra: {"include_timeslips": "billed_grouped_by_timeslip_task"} if I want FreeAgent to mark the time as billed, instead of separate lines).`, a["project"])
		},
	},
}

func registerPrompts(s *mcp.Server) {
	for _, p := range prompts {
		p := p
		s.AddPrompt(&mcp.Prompt{Name: p.name, Title: p.title, Description: p.description, Arguments: p.args},
			func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				args := map[string]string{}
				if req.Params != nil && req.Params.Arguments != nil {
					args = req.Params.Arguments
				}
				return &mcp.GetPromptResult{
					Description: p.description,
					Messages:    []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: p.text(args)}}},
				}, nil
			})
	}
}

// PromptNames lists the prompts in the order they are registered.
func PromptNames() []string {
	names := make([]string, len(prompts))
	for i, p := range prompts {
		names[i] = p.name
	}
	return names
}
