package tools

// Confirmations: before a tool changes something in FreeAgent, the user sees what it would
// send and accepts or declines it in the MCP client (an elicitation), as FREEAGENT_CONFIRM
// says.
//
// A confirmed call runs twice. The first run is a dry run: it builds the preview without
// sending anything, and the tool returns an input request (a form for the user) instead of
// a result. The client asks the user, then calls the tool again with the answer: clients on
// protocol 2026-07-28 do that themselves, and for older ones the SDK asks and calls again.
// If the user accepted, the second run sends the change, but only if its first request is
// exactly the one the user saw.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/freeagent"
)

const (
	// confirmKey names the confirmation among a call's input requests.
	confirmKey = "freeagent_confirm"
	// trustField is the form field that lets writes go ahead without asking for a while.
	trustField  = "trust_15_minutes"
	trustPeriod = 15 * time.Minute
	// stateTTL is how long the client may take to come back with the user's answer.
	stateTTL = time.Hour
)

// changeKind is what a call would do, for FREEAGENT_CONFIRM.
type changeKind int

const (
	noConfirm changeKind = iota
	kindWrite
	kindDelete
	kindEmail
)

// confirmer is the state confirmations share.
type confirmer struct {
	// key signs the state handed to the client between the two runs of a call, so the
	// answer can only be used for the call it was asked about.
	key        []byte
	mu         sync.Mutex
	trustUntil time.Time
	// used holds the nonces of answers already acted on, until their state expires.
	used map[string]time.Time
	now  func() time.Time
}

func newConfirmer() *confirmer {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return &confirmer{key: key, used: map[string]time.Time{}, now: time.Now}
}

// nonce returns a random single-use value for a sealed state.
func nonce() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// use reports whether an answer with this nonce hasn't been acted on yet, and records it,
// so a client that sends the same answered call again is asked again.
func (k *confirmer) use(n string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	for old, at := range k.used {
		if now.Sub(at) > stateTTL {
			delete(k.used, old)
		}
	}
	if _, seen := k.used[n]; seen || n == "" {
		return false
	}
	k.used[n] = now
	return true
}

// trust lets writes go ahead without asking for trustPeriod.
func (k *confirmer) trust() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.trustUntil = k.now().Add(trustPeriod)
}

func (k *confirmer) trusted() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.now().Before(k.trustUntil)
}

// sealed is the state of a call waiting for the user's answer.
type sealed struct {
	// Use is what the state is for: "confirm" or "login".
	Use string `json:"use"`
	// Tool and Args (a hash) identify the call.
	Tool string `json:"tool"`
	Args string `json:"args,omitempty"`
	// Requests are the fingerprints of the requests the user was shown, in order, and Kind
	// what kind of change they make.
	Requests []string `json:"requests,omitempty"`
	Kind     int      `json:"kind,omitempty"`
	// Nonce makes the answer single-use.
	Nonce string `json:"nonce,omitempty"`
	// Login is the state of the OAuth login the user was sent to.
	Login string `json:"login,omitempty"`
	At    int64  `json:"at"`
}

func (k *confirmer) mac(payload string) []byte {
	m := hmac.New(sha256.New, k.key)
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// seal turns s into the opaque requestState the client hands back with the answer.
func (k *confirmer) seal(s sealed) string {
	s.At = k.now().Unix()
	data, _ := json.Marshal(s)
	payload := base64.RawURLEncoding.EncodeToString(data)
	return payload + "." + base64.RawURLEncoding.EncodeToString(k.mac(payload))
}

var errStaleAnswer = errors.New("the answer doesn't belong to this call, or the server restarted since it asked. Call the tool again")

// open checks a requestState made by seal for this use and tool and returns it.
func (k *confirmer) open(token, use, tool string) (sealed, error) {
	var s sealed
	payload, sig, ok := strings.Cut(token, ".")
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if !ok || err != nil || !hmac.Equal(got, k.mac(payload)) {
		return s, errStaleAnswer
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(data, &s) != nil || s.Use != use || s.Tool != tool {
		return s, errStaleAnswer
	}
	if k.now().Sub(time.Unix(s.At, 0)) > stateTTL {
		return s, errors.New("the answer came too late (after an hour). Call the tool again")
	}
	return s, nil
}

// argsHash identifies a call's arguments. parseArgs keeps numbers as they were written and
// json.Marshal sorts object keys, so the same arguments always give the same hash.
func argsHash(args map[string]any) string {
	data, _ := json.Marshal(args)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// confirmation records what happened to a call's confirmation, for the audit log.
type confirmation struct{ outcome string }

type confirmationKey struct{}

func withConfirmation(ctx context.Context) (context.Context, *confirmation) {
	n := &confirmation{}
	return context.WithValue(ctx, confirmationKey{}, n), n
}

// noteConfirmation records the outcome of a call's confirmation, if the call is tracked.
func noteConfirmation(ctx context.Context, outcome string) {
	if n, ok := ctx.Value(confirmationKey{}).(*confirmation); ok {
		n.outcome = outcome
	}
}

type requestKey struct{}

// requestFrom returns the tool call being handled, for handlers that need the client's
// capabilities or answers.
func requestFrom(ctx context.Context) *mcp.CallToolRequest {
	r, _ := ctx.Value(requestKey{}).(*mcp.CallToolRequest)
	return r
}

// canElicitForm reports whether the client can show a form (form-mode elicitation).
func canElicitForm(req *mcp.CallToolRequest) bool {
	caps := req.ClientCapabilities()
	if caps == nil || caps.Elicitation == nil {
		return false
	}
	// A client that names neither mode supports forms, as before modes existed.
	return caps.Elicitation.Form != nil || caps.Elicitation.URL == nil
}

// canElicitURL reports whether the client can send the user to a URL (url-mode elicitation).
func canElicitURL(req *mcp.CallToolRequest) bool {
	caps := req.ClientCapabilities()
	return caps != nil && caps.Elicitation != nil && caps.Elicitation.URL != nil
}

// changeKindOf says what kind of change a call makes, from its tool's switch and the
// requests its preview would send: a deletion (DELETE, or entries marked _destroy) or an
// email to a customer (send_email, mark_as_scheduled, or a send_* flag turned on) counts as
// such whatever tool makes it.
func changeKindOf(d Def, reqs []*freeagent.Intercepted) changeKind {
	deletes, emails := d.Gate == Delete, d.Gate == Email
	for _, r := range reqs {
		if r.Method == http.MethodDelete || destroyOn(r.Body, "body") != "" {
			deletes = true
		}
		if emailPathRe.MatchString(r.Path) || sendFlagOn(r.Body) != "" {
			emails = true
		}
	}
	switch {
	case emails:
		return kindEmail
	case deletes:
		return kindDelete
	}
	return kindWrite
}

// asks reports whether FREEAGENT_CONFIRM asks about this kind of change.
func (c *Context) asks(kind changeKind) bool {
	switch kind {
	case kindWrite:
		return c.Confirm.Writes
	case kindDelete:
		return c.Confirm.Deletes
	case kindEmail:
		return c.Confirm.Email
	}
	return false
}

// fingerprints lists the previewed requests' fingerprints, in order.
func fingerprints(reqs []*freeagent.Intercepted) []string {
	out := make([]string, len(reqs))
	for i, r := range reqs {
		out[i] = r.Fingerprint()
	}
	return out
}

func errorResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Error: " + msg}}, IsError: true}
}

// confirm runs before a guarded tool's handler. It returns the result to end the call
// with (the form for the user, or why nothing was changed), or nil to go ahead. preview
// runs the handler; confirm calls it as a dry run to build what the user sees.
func (c *Context) confirm(ctx context.Context, d Def, req *mcp.CallToolRequest, preview func(context.Context) error) *mcp.CallToolResult {
	call := freeagent.CallFrom(ctx)
	if c.confirmer == nil || !c.Confirm.Any() || call == nil || call.DryRun() || req == nil || req.Params == nil {
		return nil
	}
	args := parseArgs(req.Params.Arguments)
	if d.Reads != nil && d.Reads(args) {
		return nil
	}
	hash := argsHash(args)

	if answer, ok := req.Params.InputResponses[confirmKey]; ok {
		s, err := c.confirmer.open(req.Params.RequestState, "confirm", d.Name)
		if err == nil && s.Args != hash {
			err = errStaleAnswer
		}
		if err == nil && !c.confirmer.use(s.Nonce) {
			err = errors.New("this answer has already been used. Call the tool again to ask the user again")
		}
		if err != nil {
			noteConfirmation(ctx, "invalid")
			return errorResult("Nothing was changed: " + err.Error())
		}
		res, _ := answer.(*mcp.ElicitResult)
		action := ""
		if res != nil {
			action = res.Action
		}
		switch action {
		case "accept":
			if t, _ := res.Content[trustField].(bool); t && changeKind(s.Kind) == kindWrite {
				c.confirmer.trust()
			}
			noteConfirmation(ctx, "accepted")
			call.Expect(s.Requests)
			return nil
		case "decline":
			noteConfirmation(ctx, "declined")
			return errorResult("Nothing was changed: the user declined this change. Don't try it again unless they ask.")
		default:
			noteConfirmation(ctx, "cancelled")
			return errorResult("Nothing was changed: the confirmation was dismissed without an answer. Ask the user whether to try again.")
		}
	}

	// The preview shows what the call would send, which also says what kind of change it is.
	pc := &freeagent.Call{}
	pc.SetDryRun()
	err := preview(freeagent.WithCall(ctx, pc))
	first := pc.Intercepted()
	if first == nil {
		if err != nil {
			return errorResult(err.Error())
		}
		// The tool wouldn't change anything, so it runs without asking, but mustn't send a change.
		call.Expect(nil)
		return nil
	}
	reqs := append([]*freeagent.Intercepted{first}, pc.Later()...)
	kind := changeKindOf(d, reqs)
	if !c.asks(kind) {
		return nil
	}
	if kind == kindWrite && c.confirmer.trusted() {
		noteConfirmation(ctx, "trusted")
		call.Expect(fingerprints(reqs)) // writes only: the call can't turn into a deletion or an email
		return nil
	}
	if !canElicitForm(req) {
		noteConfirmation(ctx, "unavailable")
		return errorResult("Nothing was changed: this change needs the user's go-ahead, but the MCP client can't ask for it: it doesn't support elicitation, or (over HTTP) it uses an MCP version before 2026-07-28. Changes can only be made without asking if the server is started with FREEAGENT_CONFIRM=none.")
	}
	noteConfirmation(ctx, "asked")
	return &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{confirmKey: &mcp.ElicitParams{
			Mode:            "form",
			Message:         c.confirmMessage(d, kind, reqs),
			RequestedSchema: confirmSchema(kind),
		}},
		RequestState: c.confirmer.seal(sealed{Use: "confirm", Tool: d.Name, Args: hash, Requests: fingerprints(reqs), Kind: int(kind), Nonce: nonce()}),
	}
}

// confirmSchema is the form the user answers: nothing to fill in, except for writes, which
// can be allowed for a while.
func confirmSchema(kind changeKind) map[string]any {
	props := map[string]any{}
	if kind == kindWrite {
		props[trustField] = map[string]any{
			"type": "boolean", "default": false,
			"title":       "Don't ask again for 15 minutes",
			"description": "Let further changes (not deletions or emails) go ahead without asking for the next 15 minutes.",
		}
	}
	return map[string]any{"type": "object", "properties": props}
}

// maxConfirmLines caps the fields a confirmation lists.
const maxConfirmLines = 30

// maxConfirmRequests caps the requests a confirmation shows the fields of; any more are
// still listed.
const maxConfirmRequests = 10

// confirmMessage describes a change for the user: every request it sends, with the fields
// each one changes (or sends). Clients may show only the first few lines (Claude Code shows
// three, then "+N more lines"), so the question and the fields come first, without blank
// lines; for a single request, the request itself comes after its fields.
func (c *Context) confirmMessage(d Def, kind changeKind, reqs []*freeagent.Intercepted) string {
	var b strings.Builder
	switch kind {
	case kindDelete:
		b.WriteString("Allow this deletion in FreeAgent? It can't be undone. ")
	case kindEmail:
		b.WriteString("Allow FreeAgent to send this email? ")
	default:
		b.WriteString("Allow this change in FreeAgent? ")
	}
	b.WriteString(d.Title)
	if len(reqs) == 1 {
		b.WriteString(":")
		for _, f := range c.requestFields(reqs[0]) {
			b.WriteString("\n  " + f)
		}
		b.WriteString("\n" + requestLine(reqs[0]))
		return b.String()
	}
	fmt.Fprintf(&b, " (%d requests):", len(reqs))
	for i, r := range reqs {
		b.WriteString("\n" + requestLine(r))
		if i < maxConfirmRequests {
			for _, f := range c.requestFields(r) {
				b.WriteString("\n  " + f)
			}
		}
	}
	return b.String()
}

// requestLine is a request's method and path, such as PUT /contacts/2.
func requestLine(i *freeagent.Intercepted) string {
	target := i.Path
	if qs := i.Query.Encode(); qs != "" {
		target += "?" + qs
	}
	return i.Method + " " + target
}

// requestFields lists what a request changes: the fields of an update that change, what a
// new record or an email contains, or which record a deletion removes.
func (c *Context) requestFields(i *freeagent.Intercepted) []string {
	var fields []string
	wrapper, body := unwrap(i.Body)
	switch {
	case i.Method == http.MethodDelete:
		if _, cur := unwrap(i.Current); cur != nil {
			fields = c.identify(cur)
		}
	case i.Current != nil && i.Body != nil:
		diff := freeagent.Diff(i.Current, i.Body)
		changed, _ := diff["changed"].(Obj)
		for _, k := range slices.Sorted(maps.Keys(changed)) {
			ch, _ := changed[k].(Obj)
			fields = append(fields, fmt.Sprintf("%s: %s → %s", strings.TrimPrefix(k, wrapper+"."), c.show(ch["from"]), c.show(ch["to"])))
		}
		added, _ := diff["added"].(Obj)
		for _, k := range slices.Sorted(maps.Keys(added)) {
			c.flatten(strings.TrimPrefix(k, wrapper+"."), added[k], &fields)
		}
		if len(fields) == 0 {
			fields = []string{"(no field would change)"}
		}
	case body != nil:
		c.flatten("", body, &fields)
	}
	if len(fields) > maxConfirmLines {
		fields = append(fields[:maxConfirmLines], fmt.Sprintf("…and %d more fields", len(fields)-maxConfirmLines))
	}
	return fields
}

// unwrap returns the key and inner object of a body like {"invoice": {...}}, or ("", v).
func unwrap(v any) (string, any) {
	if o, ok := v.(map[string]any); ok && len(o) == 1 {
		for k, inner := range o {
			if _, ok := inner.(map[string]any); ok {
				return k, inner
			}
		}
	}
	return "", v
}

// identifyingFields are the fields that tell the user which record a deletion removes.
var identifyingFields = []string{"reference", "organisation_name", "first_name", "last_name", "name", "email", "contact_name", "description", "dated_on", "total_value", "gross_value", "amount", "status"}

func (c *Context) identify(record any) []string {
	o, _ := record.(map[string]any)
	var out []string
	for _, k := range identifyingFields {
		if v, ok := o[k]; ok && v != nil && v != "" {
			out = append(out, k+": "+c.show(v))
		}
	}
	if len(out) == 0 {
		c.flatten("", record, &out)
		if len(out) > 8 {
			out = out[:8]
		}
	}
	return out
}

// flatten lists the leaves of v as "path: value" lines.
func (c *Context) flatten(prefix string, v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		keys := slices.Sorted(maps.Keys(x))
		// An email's text goes after the short fields, so its recipient and subject come first.
		slices.SortStableFunc(keys, func(a, b string) int { return longText(a) - longText(b) })
		for _, k := range keys {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			c.flatten(p, x[k], out)
		}
	case []any:
		for i, e := range x {
			c.flatten(fmt.Sprintf("%s[%d]", prefix, i), e, out)
		}
	default:
		if text, ok := x.(string); ok && (strings.HasSuffix(prefix, "body") || strings.HasSuffix(prefix, "message")) && strings.TrimSpace(text) != "" {
			// An email's text is shown whole, line by line, so the user reads what is sent.
			lines := strings.Split(strings.TrimSpace(text), "\n")
			*out = append(*out, prefix+":\n      "+strings.Join(lines, "\n      "))
			return
		}
		*out = append(*out, prefix+": "+c.show(x))
	}
}

// longText is 1 for the fields that hold an email's text, which flatten shows whole.
func longText(field string) int {
	if field == "body" || field == "message" {
		return 1
	}
	return 0
}

// show renders a value on one line: record URLs as paths, long text clipped, files summarised.
func (c *Context) show(v any) string {
	v = freeagent.ShortenFiles(v)
	var s string
	switch x := v.(type) {
	case nil:
		return "(empty)"
	case string:
		s = x
		if rest, ok := strings.CutPrefix(s, strings.TrimSuffix(c.APIURL, "/")); ok && c.APIURL != "" {
			s = rest
			// Categories go by their nominal code, as in the tools' arguments.
			if code, ok := strings.CutPrefix(s, "/categories/"); ok {
				s = code
			}
		}
		s = strings.Join(strings.Fields(s), " ")
		if s == "" {
			return `""`
		}
	case map[string]any, []any:
		data, _ := json.Marshal(x)
		s = string(data)
	default:
		s = fmt.Sprint(x)
	}
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100]) + "…"
	}
	return s
}
