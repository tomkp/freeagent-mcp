// Command gen-tool-docs writes docs/tools.md from the registered tools and
// prompts, so the reference can't drift from the code. With -check it fails
// when the committed file is out of date. With -manifest it prints the manifest
// of the MCP Bundle instead, and with -server-json the MCP Registry's listing
// (see manifest.go).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/tools"
)

var toolsetInfo = map[string]string{
	"account":    "Login status and the OAuth login flow, the logged-in user, company details (type, VAT registration, year end), the tax timeline and a one-call business overview.",
	"reference":  "Lookups for the values FreeAgent expects: accounting categories (nominal codes) and users.",
	"contacts":   "Contacts (customers and suppliers): list, look up, create, update and delete, plus notes on contacts and projects.",
	"invoices":   "Sales invoices and credit notes: list and filter, create drafts, update, change status (sent, draft, written off), duplicate, email to the customer, PDF download, delete, and recurring invoice profiles.",
	"estimates":  "Estimates, quotes and proposals: list, create, update, change status (sent, approved, rejected), convert to an invoice, email, PDF download, delete.",
	"bills":      "Bills (purchase invoices from suppliers): list and filter, create with lines and the supplier's invoice attached, update, delete. Also the attachment tools, when this toolset is on.",
	"expenses":   "Out-of-pocket expense claims and mileage: list, create with receipts, update, delete, and mileage rates.",
	"banking":    "Bank accounts and transactions: balances, transactions to explain, explanations (categorise, match invoices and bills, transfers), statement upload, delete duplicates.",
	"projects":   "Projects, tasks and time tracking: list and create projects and tasks, record, change and delete timeslips, start and stop timers.",
	"accounting": "Read-only accounting: profit and loss, balance sheet, trial balance, cash flow, ledger transactions, journals, aged debtors and creditors, VAT and corporation tax returns.",
	"raw":        "A raw API escape hatch for anything the other tools don't cover. It is only enabled when listed by name in `FREEAGENT_TOOLSETS` (`all` leaves it out), and is limited to GET requests unless writes are enabled.",
}

var badge = map[tools.Gate]string{tools.Read: "🟢 read", tools.Write: "🟠 write", tools.Delete: "🔴 delete", tools.Email: "🟣 email"}

type schema struct {
	Type        any                `json:"type"`
	Description string             `json:"description"`
	Enum        []any              `json:"enum"`
	Items       *schema            `json:"items"`
	Properties  map[string]*schema `json:"properties"`
	Required    []string           `json:"required"`
}

func typeOf(s *schema) string {
	if s == nil {
		return "any"
	}
	if len(s.Enum) > 0 {
		var parts []string
		for _, v := range s.Enum {
			b, _ := json.Marshal(v)
			parts = append(parts, "`"+string(b)+"`")
		}
		return strings.Join(parts, " | ")
	}
	switch t := s.Type.(type) {
	case string:
		if t == "array" {
			return typeOf(s.Items) + "[]"
		}
		return t
	case []any:
		var parts []string
		for _, x := range t {
			parts = append(parts, fmt.Sprint(x))
		}
		return strings.Join(parts, " | ")
	}
	return "any"
}

// rows renders arguments, required first, with the fields of nested objects (one level) as name.field rows.
func rows(prefix string, s *schema) []string {
	required := map[string]bool{}
	for _, r := range s.Required {
		required[r] = true
	}
	names := make([]string, 0, len(s.Properties))
	for n := range s.Properties {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if required[names[i]] != required[names[j]] {
			return required[names[i]]
		}
		return names[i] < names[j]
	})
	var out []string
	for _, n := range names {
		p := s.Properties[n]
		req := ""
		if required[n] {
			req = "yes"
		}
		out = append(out, fmt.Sprintf("| `%s%s` | %s | %s | %s |", prefix, n, cell(typeOf(p)), req, cell(p.Description)))
		if prefix != "" {
			continue
		}
		switch {
		case p.Items != nil && len(p.Items.Properties) > 0:
			out = append(out, rows(n+"[].", p.Items)...)
		case len(p.Properties) > 0:
			out = append(out, rows(n+".", p)...)
		}
	}
	return out
}

var spaces = regexp.MustCompile(`\s*\n\s*`)

func cell(s string) string { return spaces.ReplaceAllString(strings.ReplaceAll(s, "|", "\\|"), " ") }

func main() {
	check := flag.Bool("check", false, "fail if docs/tools.md is out of date instead of writing it")
	out := flag.String("o", "docs/tools.md", "output file")
	bundle := flag.String("manifest", "", "print the MCP Bundle's manifest.json for this `version` instead")
	registry := flag.String("server-json", "", "print the MCP Registry's server.json for this `version` instead; needs -sha256")
	sum := flag.String("sha256", "", "the SHA-256 of that version's freeagent-mcp.mcpb, for -server-json")
	flag.Parse()
	if *registry != "" {
		if len(*sum) != 64 {
			log.Fatal("-server-json needs -sha256, the 64-character checksum of the release's freeagent-mcp.mcpb")
		}
		_, _ = os.Stdout.Write(serverJSON(*registry, strings.ToLower(*sum)))
		return
	}

	// A client that is never used: listing tools doesn't touch FreeAgent.
	client, err := freeagent.New(config.FreeAgent{APIURL: "https://invalid", AuthURL: "https://invalid", TokenFile: os.DevNull, Timeout: 1e9})
	if err != nil {
		log.Fatal(err)
	}
	registered := map[string]tools.Info{}
	server := tools.NewServer(client, config.AllTools(), registered)
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		log.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "gen-tool-docs", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer session.Close()

	var all []*mcp.Tool
	for t, err := range session.Tools(ctx, nil) {
		if err != nil {
			log.Fatal(err)
		}
		all = append(all, t)
	}
	var prompts []*mcp.Prompt
	for p, err := range session.Prompts(ctx, nil) {
		if err != nil {
			log.Fatal(err)
		}
		prompts = append(prompts, p)
	}
	if *bundle != "" {
		_, _ = os.Stdout.Write(manifest(*bundle, all, registered))
		return
	}
	counts := map[tools.Gate]int{}
	for _, t := range all {
		counts[registered[t.Name].Gate]++
	}

	var b strings.Builder
	w := func(lines ...string) {
		for _, l := range lines {
			b.WriteString(l + "\n")
		}
	}
	w("# Tool reference", "",
		"<!-- Generated by `make docs` (go run ./cmd/gen-tool-docs) from the tool definitions. Do not edit by hand. -->", "",
		fmt.Sprintf("freeagent-mcp has **%d tools** in **%d toolsets**: %d read, %d write, %d delete and %d email. It also has **%d prompts**.",
			len(all), len(config.Toolsets), counts[tools.Read], counts[tools.Write], counts[tools.Delete], counts[tools.Email], len(prompts)), "",
		"Each tool is labelled with the setting it needs:", "",
		"| Label | Registered when |", "|---|---|",
		"| 🟢 read | Always |",
		"| 🟠 write | `FREEAGENT_ALLOW_WRITES=true` |",
		"| 🔴 delete | `FREEAGENT_ALLOW_WRITES=true` and `FREEAGENT_ALLOW_DELETES=true` |",
		"| 🟣 email | `FREEAGENT_ALLOW_WRITES=true` and `FREEAGENT_ALLOW_EMAIL=true` |", "",
		"Every tool also needs its toolset to be enabled in `FREEAGENT_TOOLSETS`, which enables every toolset except `raw` by default (list `raw` by name to add it). List tools return compact summaries and take `raw: true` for the full API objects. Records are identified by numeric IDs, and categories by nominal code (such as `285`). Amounts can be given as numbers (`120`) or decimal strings (`\"120.00\"`) with at most two decimal places, VAT rates as percentages (`20`), and dates as `YYYY-MM-DD`.", "",
		"## Contents", "")
	for _, ts := range config.Toolsets {
		w(fmt.Sprintf("- [`%s`](#%s): %s", ts, ts, toolsetInfo[ts]))
	}
	w("- [Prompts](#prompts)", "")

	for _, ts := range config.Toolsets {
		w("## "+ts, "", toolsetInfo[ts], "", "| Tool | Access | Summary |", "|---|---|---|")
		var inSet []*mcp.Tool
		for _, t := range all {
			if registered[t.Name].Toolset == ts {
				inSet = append(inSet, t)
			}
		}
		for _, t := range inSet {
			w(fmt.Sprintf("| [`%s`](#%s) | %s | %s |", t.Name, t.Name, badge[registered[t.Name].Gate], cell(t.Title)))
		}
		w("")
		for _, t := range inSet {
			label := badge[registered[t.Name].Gate]
			if a := t.Annotations; a != nil && !a.ReadOnlyHint && a.DestructiveHint != nil && *a.DestructiveHint {
				label += " · destructive"
			}
			w("### "+t.Name, "", label, "", t.Description, "")
			raw, _ := json.Marshal(t.InputSchema)
			var s schema
			_ = json.Unmarshal(raw, &s)
			if len(s.Properties) == 0 {
				w("_No arguments._", "")
				continue
			}
			w("| Argument | Type | Required | Description |", "|---|---|---|---|")
			for _, row := range rows("", &s) {
				w(row)
			}
			w("")
		}
	}

	w("## Prompts", "", "Prompts are ready-made requests that tell the model which tools to call and what to report. In Claude Code they appear as slash commands, such as `/mcp__freeagent__business_health_check`.", "")
	for _, p := range prompts {
		w("### "+p.Name, "", p.Description, "")
		if len(p.Arguments) > 0 {
			w("| Argument | Required | Description |", "|---|---|---|")
			for _, a := range p.Arguments {
				req := ""
				if a.Required {
					req = "yes"
				}
				w(fmt.Sprintf("| `%s` | %s | %s |", a.Name, req, cell(a.Description)))
			}
			w("")
		}
	}

	text := regexp.MustCompile(`\n{3,}`).ReplaceAllString(b.String(), "\n\n")
	text = strings.TrimRight(text, "\n") + "\n"
	if *check {
		current, _ := os.ReadFile(*out)
		if string(current) != text {
			log.Fatalf("%s is out of date. Run `make docs` and commit the result.", *out)
		}
		fmt.Printf("%s is up to date.\n", *out)
		return
	}
	if err := os.WriteFile(*out, []byte(text), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Wrote %s (%d tools, %d prompts).\n", *out, len(all), len(prompts))
}
