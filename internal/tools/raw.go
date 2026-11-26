package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	pathpkg "path"
	"regexp"
	"strings"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

type rawRequestArgs struct {
	Method string         `json:"method,omitempty" jsonschema:"HTTP method: GET (default), POST, PUT or DELETE"`
	Path   string         `json:"path" jsonschema:"Path relative to the API root (https://api.freeagent.com/v2), for example /invoices/123 or /stock_items"`
	Query  map[string]any `json:"query,omitempty" jsonschema:"Query string parameters"`
	Body   any            `json:"body,omitempty" jsonschema:"JSON request body for POST and PUT, wrapped in the resource's key as FreeAgent expects, for example {\"contact\": {...}}"`
}

// Anything that makes FreeAgent email someone.
var emailPathRe = regexp.MustCompile(`send_email|mark_as_scheduled`)

const badPath = "path must start with /, must be in canonical form (no '.', '..' or empty segments), and each segment may only contain letters, digits, '-' and '_'; a segment that starts with a digit must be a number such as 123, a date such as 2024-03-31 or a nominal code such as 750-1 (use query for parameters)"

var (
	// A path segment: a name, a record id, a date or a nominal code.
	segmentRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	numericRe = regexp.MustCompile(`^(\d+|\d+-\d+|\d{4}-\d{2}-\d{2})$`)
)

const (
	id   = `\d+`
	code = `\d+(-\d+)?`
)

// rawWrites are the requests that change something which the raw tool may send: the
// documented write endpoints of FreeAgent's API for the records the curated tools cover,
// plus a few related ones (canonical, lower-case paths). Anything else is refused, so an
// endpoint the access checks don't know can't be used to get round them. Left out on
// purpose: taking Direct Debit payments, users and permissions, payroll and the filing
// status of tax returns.
var rawWrites = map[string]*regexp.Regexp{
	http.MethodPost: regexp.MustCompile(`^/(contacts|invoices|invoices/` + id + `/(duplicate|send_email)|estimates|estimates/` + id + `/(duplicate|send_email)|estimate_items|` +
		`credit_notes|credit_notes/` + id + `/send_email|bills|expenses|bank_transaction_explanations|bank_transactions/statement|bank_accounts|` +
		`projects|tasks|timeslips|timeslips/` + id + `/timer|notes|journal_sets|categories|stock_items|price_list_items|capital_assets)$`),
	http.MethodPut: regexp.MustCompile(`^/(contacts|invoices|estimates|estimate_items|credit_notes|bills|expenses|bank_transaction_explanations|bank_accounts|` +
		`projects|tasks|timeslips|notes|journal_sets|stock_items|price_list_items|capital_assets)/` + id + `$|` +
		`^/categories/` + code + `$|` +
		`^/invoices/` + id + `/transitions/(mark_as_sent|mark_as_draft|mark_as_cancelled|mark_as_scheduled|convert_to_credit_note)$|` +
		`^/estimates/` + id + `/transitions/(mark_as_sent|mark_as_draft|mark_as_approved|mark_as_rejected|convert_to_invoice)$|` +
		`^/credit_notes/` + id + `/transitions/(mark_as_sent|mark_as_draft)$|` +
		`^/(invoices|estimates)/default_additional_text$`),
	http.MethodDelete: regexp.MustCompile(`^/(contacts|invoices|estimates|estimate_items|credit_notes|bills|expenses|bank_transaction_explanations|bank_transactions|bank_accounts|` +
		`projects|tasks|timeslips|notes|journal_sets|attachments|stock_items|price_list_items|capital_assets)/` + id + `$|` +
		`^/timeslips/` + id + `/timer$|^/categories/` + code + `$|^/(invoices|estimates)/default_additional_text$`),
}

// cleanRawPath checks a raw path and returns it without the optional /v2 prefix, plus the
// canonical lower-case form the access checks match against. Only canonical paths are
// accepted, so a path can't be dressed up to slip past the checks while FreeAgent reads it
// as something else.
func cleanRawPath(p string) (string, string, error) {
	if rest, ok := strings.CutPrefix(p, "/v2/"); ok {
		p = "/" + rest
	}
	if !strings.HasPrefix(p, "/") {
		return "", "", errors.New(badPath)
	}
	for _, r := range p {
		if r <= ' ' || r >= 0x7f || strings.ContainsRune(`%;?#\.`, r) {
			return "", "", errors.New(badPath)
		}
	}
	canon := p
	if len(canon) > 1 {
		canon = strings.TrimSuffix(canon, "/") // one trailing slash is allowed
	}
	if pathpkg.Clean(canon) != canon {
		return "", "", errors.New(badPath)
	}
	if canon != "/" {
		for _, seg := range strings.Split(canon[1:], "/") {
			if !segmentRe.MatchString(seg) || (seg[0] >= '0' && seg[0] <= '9' && !numericRe.MatchString(seg)) {
				return "", "", errors.New(badPath)
			}
		}
	}
	return p, strings.ToLower(canon), nil
}

func registerRaw(c *Context) {
	cl := c.Client
	// The raw tool writes only when writes are on and FREEAGENT_RAW_READ_ONLY doesn't hold it back.
	writes := c.AllowWrites && !c.RawReadOnly
	desc := "Call any FreeAgent API endpoint directly, for anything the other tools don't cover (such as stock items, capital assets, price list items, bank feeds, payroll or self assessment). `path` is relative to the API root, for example /invoices/123. Bodies use FreeAgent's own format, with records referred to by URL. "
	if len(c.RawAllow) > 0 {
		desc += "Only paths under " + strings.Join(c.RawAllow, ", ") + " are allowed (FREEAGENT_RAW_ALLOWED_PATHS). "
	}
	switch {
	case !c.AllowWrites:
		desc += "Only GET is allowed because write access is disabled (FREEAGENT_ALLOW_WRITES=false)."
	case c.RawReadOnly:
		desc += "Only GET is allowed because this tool is read-only (FREEAGENT_RAW_READ_ONLY=true); use the other tools to change records."
	case c.AllowDeletes:
		desc += "All HTTP methods are allowed."
	default:
		desc += "DELETE is not allowed because delete access is disabled (FREEAGENT_ALLOW_DELETES=false), nor is marking nested entries with _destroy."
	}
	if writes {
		desc += " Writes only go to known write endpoints of FreeAgent's API (such as POST /contacts or PUT /bills/{id}); taking Direct Debit payments, users, payroll and tax filing are refused."
	}
	if !c.AllowEmail {
		desc += " Emailing customers is blocked (FREEAGENT_ALLOW_EMAIL=false), including scheduling invoices and flags such as send_reminder_emails."
	}
	add(c, Def{
		Toolset: "raw", Name: "freeagent_api_request", Title: "Raw FreeAgent API request",
		Description: desc,
		ReadOnly:    boolPtr(!writes), Destructive: boolPtr(writes),
		Enums:  map[string][]string{"method": {"GET", "POST", "PUT", "DELETE"}},
		Writes: writes, Reads: rawReads,
	}, func(ctx context.Context, a rawRequestArgs) (any, error) {
		method := strings.ToUpper(a.Method)
		if method == "" {
			method = "GET"
		}
		p, canon, err := cleanRawPath(a.Path)
		if err != nil {
			return nil, err
		}
		if !c.RawAllowed(canon) {
			return nil, fmt.Errorf("%s is outside the paths this tool may use (FREEAGENT_RAW_ALLOWED_PATHS=%s)", p, strings.Join(c.RawAllow, ","))
		}
		switch {
		case method == "GET":
		case !c.AllowWrites:
			return nil, errors.New("write access is disabled. Set FREEAGENT_ALLOW_WRITES=true to allow non-GET requests")
		case c.RawReadOnly:
			return nil, errors.New("this tool is read-only (FREEAGENT_RAW_READ_ONLY=true), so it only sends GET requests; use the other tools to change records")
		case method == "DELETE" && !c.AllowDeletes:
			return nil, errors.New("delete access is disabled. Set FREEAGENT_ALLOW_DELETES=true to allow DELETE requests")
		case method != "POST" && method != "PUT" && method != "DELETE":
			return nil, errors.New("method must be GET, POST, PUT or DELETE")
		case !rawWrites[method].MatchString(canon):
			return nil, fmt.Errorf("%s %s is not one of the FreeAgent write endpoints this tool allows, so it is refused. Use GET to read, or the dedicated tools to change records", method, p)
		}
		if method != http.MethodGet {
			if !c.AllowEmail && emailPathRe.MatchString(canon) {
				return nil, errors.New("this request would email the customer, and emailing is disabled. Set FREEAGENT_ALLOW_EMAIL=true to allow it")
			}
			if err := c.checkFields(a.Body); err != nil {
				return nil, err
			}
			if err := c.checkFields(a.Query); err != nil {
				return nil, err
			}
		}
		var out any
		return out, cl.Do(ctx, method, p, fa.Query(a.Query), a.Body, &out)
	})
}

// rawReads reports whether a raw request only reads (a GET), so it is left out of the audit log.
func rawReads(args map[string]any) bool {
	method, _ := args["method"].(string)
	return method == "" || strings.EqualFold(method, http.MethodGet)
}
