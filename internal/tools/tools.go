// Package tools defines freeagent-mcp's MCP tools and prompts.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
)

// Obj is a JSON object from the API.
type Obj = freeagent.Obj

// Gate is the setting a tool needs before it is registered.
type Gate int

const (
	Read   Gate = iota // always registered
	Write              // FREEAGENT_ALLOW_WRITES
	Delete             // FREEAGENT_ALLOW_WRITES and FREEAGENT_ALLOW_DELETES
	Email              // FREEAGENT_ALLOW_WRITES and FREEAGENT_ALLOW_EMAIL
)

func (g Gate) String() string {
	return [...]string{"read", "write", "delete", "email"}[g]
}

// Context is shared by the tool definitions.
type Context struct {
	Server *mcp.Server
	Client *freeagent.Client
	config.Tools
	// Registered records each registered tool's toolset and gate, for the docs generator.
	Registered map[string]Info
	// guarded holds the tools that change things: they take dry_run and are audited.
	guarded map[string]guard
	audit   *auditLog
	// confirmer asks the user before changes (FREEAGENT_CONFIRM), and logins finishes the
	// logins freeagent_start_auth starts.
	confirmer *confirmer
	logins    logins
	// available holds every tool registered under these settings, found by a first pass
	// over the definitions (probe), so descriptions can mention only tools that exist.
	available map[string]bool
	probe     bool
}

// ifTool returns text when the named tool is registered under the current settings and ""
// otherwise. Descriptions use it to point at a tool behind another gate or toolset, so a
// model is never sent to a tool it can't call.
func (c *Context) ifTool(name, text string) string {
	if c.available[name] {
		return text
	}
	return ""
}

// enabled reports whether a tool in toolset with gate g is registered under the current settings.
func (c *Context) enabled(toolset string, g Gate) bool {
	if !c.Toolsets[toolset] {
		return false
	}
	switch g {
	case Write:
		return c.AllowWrites
	case Delete:
		return c.AllowWrites && c.AllowDeletes
	case Email:
		return c.AllowWrites && c.AllowEmail
	}
	return true
}

// Info describes a registered tool.
type Info struct {
	Toolset string
	Gate    Gate
}

// Def describes a tool.
type Def struct {
	Toolset     string
	Name        string
	Title       string
	Description string
	Gate        Gate
	// ReadOnly overrides the readOnlyHint annotation (defaults to Gate == Read).
	ReadOnly *bool
	// Destructive overrides the destructiveHint annotation (defaults to Gate == Delete).
	Destructive *bool
	Idempotent  bool
	// OpenWorld marks tools that reach outside FreeAgent, such as emailing a customer.
	OpenWorld bool
	// Enums restricts string arguments to fixed values, keyed by argument name.
	Enums map[string][]string
	// Writes marks a Read-gated tool that can still change things (the raw request tool
	// with writes enabled), so it gets dry_run and the audit log like Write tools.
	Writes bool
	// Reads, for a tool that changes things, reports whether a call's arguments only
	// read; such calls are left out of the audit log.
	Reads func(args map[string]any) bool
	// Audited logs calls of a Read-gated tool that changes the server's own state rather
	// than FreeAgent's (logging in), without giving it dry_run.
	Audited bool
}

// Money is an amount given as a number (120) or a decimal string ("120.00"), with at most
// two decimal places. It is sent to FreeAgent as a decimal string, as its docs show.
type Money string

var (
	moneyRe    = regexp.MustCompile(`^-?\d+(\.\d{1,2})?$`)
	quantityRe = regexp.MustCompile(`^-?\d+(\.\d{1,4})?$`)
	rateRe     = regexp.MustCompile(`^\d+(\.\d{1,3})?$`)
)

// UnmarshalJSON accepts numbers and decimal strings. Exponents and fractions of a penny
// are refused rather than rounded, so what is sent is what was meant.
func (m *Money) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if !moneyRe.MatchString(s) {
		return fmt.Errorf("%q is not an amount; use a number with at most two decimal places, like 120.00", s)
	}
	*m = Money(s)
	return nil
}

// Float returns the amount as a float64.
func (m Money) Float() float64 {
	f, _ := json.Number(m).Float64()
	return f
}

// Quantity is a quantity (or hours) with at most four decimal places, sent as a decimal string.
type Quantity string

// UnmarshalJSON accepts numbers and decimal strings.
func (q *Quantity) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if !quantityRe.MatchString(s) {
		return fmt.Errorf("%q is not a quantity; use a number with at most four decimal places, like 1.5", s)
	}
	*q = Quantity(s)
	return nil
}

// Rate is a sales tax (VAT) rate in percent, such as 20, 5 or 0, sent as a decimal string.
type Rate string

// UnmarshalJSON accepts numbers and decimal strings.
func (r *Rate) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"%`)
	if !rateRe.MatchString(s) {
		return fmt.Errorf("%q is not a VAT rate; give the percentage as a number, like 20, 5 or 0", s)
	}
	*r = Rate(s)
	return nil
}

// Date is a YYYY-MM-DD date.
type Date = string

var typeSchemas = map[reflect.Type]*jsonschema.Schema{
	reflect.TypeFor[Money]():    {Types: []string{"number", "string"}, Pattern: moneyRe.String()},
	reflect.TypeFor[Quantity](): {Types: []string{"number", "string"}, Pattern: quantityRe.String()},
	reflect.TypeFor[Rate]():     {Types: []string{"number", "string"}},
}

const datePattern = `^\d{4}-\d{2}-\d{2}$`

func boolPtr(b bool) *bool { return &b }

// schemaFor infers the input schema from In: descriptions come from `jsonschema` tags, optional
// fields have `omitempty`, fields named *date* or *_on get a date pattern, and Enums become enum lists.
func schemaFor[In any](d Def) *jsonschema.Schema {
	s, err := jsonschema.For[In](&jsonschema.ForOptions{TypeSchemas: typeSchemas})
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", d.Name, err))
	}
	var walk func(*jsonschema.Schema)
	walk = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		// Optional pointer and slice fields infer as ["null", T]; plain T reads better, and omitting the argument is how to leave it out.
		if len(s.Types) == 2 && contains(s.Types, "null") {
			for _, t := range s.Types {
				if t != "null" {
					s.Type, s.Types = t, nil
				}
			}
		}
		for name, p := range s.Properties {
			// Not "from" and "to": the email tools use them for addresses.
			isDate := name == "date" || strings.HasSuffix(name, "_date") || strings.HasPrefix(name, "date_") || name == "dated_on" || name == "due_on"
			if isDate && (p.Type == "string" || contains(p.Types, "string")) {
				p.Pattern = datePattern
			}
			if values, ok := d.Enums[name]; ok {
				p.Enum = nil
				for _, v := range values {
					p.Enum = append(p.Enum, v)
				}
			}
			walk(p)
			walk(p.Items)
		}
	}
	walk(s)
	return s
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Result lets a handler return a fully formed tool result (e.g. with file content) instead of JSON.
type Result struct{ *mcp.CallToolResult }

// textResult renders a handler's value as indented JSON.
func textResult(v any) *mcp.CallToolResult {
	if r, ok := v.(Result); ok {
		return r.CallToolResult
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		b = []byte(fmt.Sprintf("%v", v))
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}

// add registers a tool if its toolset and gate are enabled.
func add[In any](c *Context, d Def, h func(ctx context.Context, in In) (any, error)) {
	if !c.enabled(d.Toolset, d.Gate) {
		return
	}
	if c.probe {
		c.available[d.Name] = true
		return
	}
	readOnly := d.Gate == Read
	if d.ReadOnly != nil {
		readOnly = *d.ReadOnly
	}
	ann := &mcp.ToolAnnotations{Title: d.Title, ReadOnlyHint: readOnly, IdempotentHint: d.Idempotent, OpenWorldHint: boolPtr(d.OpenWorld)}
	if !readOnly {
		ann.DestructiveHint = boolPtr(d.Gate == Delete)
		if d.Destructive != nil {
			ann.DestructiveHint = d.Destructive
		}
	}
	schema := schemaFor[In](d)
	guarded := d.Gate != Read || d.Writes
	if guarded {
		addDryRunArg(schema)
		if c.guarded == nil {
			c.guarded = map[string]guard{}
		}
		c.guarded[d.Name] = guard{reads: d.Reads}
	} else if d.Audited {
		if c.guarded == nil {
			c.guarded = map[string]guard{}
		}
		c.guarded[d.Name] = guard{}
	}
	tool := &mcp.Tool{Name: d.Name, Title: d.Title, Description: d.Description, Annotations: ann, InputSchema: schema}
	mcp.AddTool(c.Server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		ctx = context.WithValue(ctx, requestKey{}, req)
		if guarded {
			preview := func(ctx context.Context) error { _, err := h(ctx, in); return err }
			if res := c.confirm(ctx, d, req, preview); res != nil {
				return res, nil, nil
			}
		}
		out, err := h(ctx, in)
		if guarded {
			out, err = dryRunResult(ctx, out, err)
		}
		if err != nil {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Error: " + err.Error()}}, IsError: true}, nil, nil
		}
		return textResult(out), nil, nil
	})
	if c.Registered != nil {
		c.Registered[d.Name] = Info{Toolset: d.Toolset, Gate: d.Gate}
	}
}

// NoArgs is the input of tools without arguments.
type NoArgs struct{}
