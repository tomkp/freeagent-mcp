package tools

import (
	"runtime/debug"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
)

// Name is the MCP server name.
const Name = "freeagent-mcp"

const devVersion = "0.0.0-dev"

// Version is set at build time with -ldflags "-X github.com/tomkp/freeagent-mcp/internal/tools.Version=1.2.3".
// A binary built without that (go install ...@v1.2.3, say) takes the version Go recorded for
// the module instead.
var Version = devVersion

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		Version = resolveVersion(Version, info.Main.Version)
	}
}

// resolveVersion prefers the version set by the linker, then the module's.
func resolveVersion(linked, module string) string {
	if linked != devVersion || module == "" || module == "(devel)" {
		return linked
	}
	return strings.TrimPrefix(module, "v")
}

func instructions(opts config.Tools) string {
	s := "Tools for FreeAgent (online accounting for UK freelancers, sole traders, partnerships and small limited companies): contacts (customers and suppliers), sales invoices, estimates and credit notes, bills, out-of-pocket expenses and mileage, bank accounts and transactions, projects and time tracking, and accounting reports (profit and loss, balance sheet, VAT returns). " +
		"Start with freeagent_get_overview for a snapshot of the business. If a tool says the server isn't logged in, use freeagent_start_auth and freeagent_complete_auth. " +
		"Records are identified by numeric IDs (list tools return them); categories by their nominal code (see freeagent_list_categories). Amounts are in the company's currency unless a record says otherwise. " +
		"List tools return compact summaries as {total, returned, items}; get tools return full records. " + listHelp +
		"In FreeAgent, invoices and bills are marked paid by explaining the matching bank transaction (freeagent_explain_bank_transaction), not by editing the invoice. " +
		"When the user asks how something has changed over time, or to compare periods, customers or categories, and you are able to draw charts, show a chart with your answer. "
	if opts.AllowWrites {
		s += "Write tools are enabled: confirm amounts, dates, categories and VAT treatment with the user before creating or changing records, and before marking invoices as sent. " +
			"Tools that change things take dry_run: true to preview the request without sending it; use it to show the user what will change. "
		if opts.Confirm.Any() {
			s += "The server also asks the user to accept each change (" + confirmed(opts.Confirm) + ") in a dialog before sending it; if they decline, nothing changes, so don't retry unless they ask. "
		}
	} else {
		s += "The server is read-only; write tools are disabled (FREEAGENT_ALLOW_WRITES=false). "
	}
	if opts.AllowEmail {
		s += "Emailing customers is enabled: always show the user the recipients, subject and message, and get their go-ahead, before sending."
	}
	return s
}

// confirmed lists the kinds of change FREEAGENT_CONFIRM asks about.
func confirmed(c config.Confirm) string {
	var kinds []string
	for _, k := range []struct {
		on   bool
		name string
	}{{c.Writes, "creating and changing records"}, {c.Deletes, "deleting"}, {c.Email, "emailing customers"}} {
		if k.on {
			kinds = append(kinds, k.name)
		}
	}
	return strings.Join(kinds, ", ")
}

// NewServer creates the MCP server with the tools and prompts allowed by opts.
// registered, when non-nil, is filled with each tool's toolset and gate.
func NewServer(client *freeagent.Client, opts config.Tools, registered map[string]Info) *mcp.Server {
	if opts.APIURL == "" && client != nil {
		opts.APIURL = client.APIURL()
	}
	s := mcp.NewServer(&mcp.Implementation{Name: Name, Version: Version}, &mcp.ServerOptions{Instructions: instructions(opts)})
	probe := &Context{Client: client, Tools: opts, available: map[string]bool{}, probe: true}
	registerTools(probe)
	c := &Context{Server: s, Client: client, Tools: opts, Registered: registered, guarded: map[string]guard{}, audit: newAuditLog(opts.AuditLog), available: probe.available, confirmer: newConfirmer()}
	s.AddReceivingMiddleware(c.guardMiddleware)
	registerTools(c)
	registerPrompts(s)
	return s
}

func registerTools(c *Context) {
	registerAccount(c)
	registerReference(c)
	registerContacts(c)
	registerInvoices(c)
	registerEstimates(c)
	registerBills(c)
	registerExpenses(c)
	registerAttachments(c)
	registerBanking(c)
	registerProjects(c)
	registerAccounting(c)
	registerRaw(c)
}
