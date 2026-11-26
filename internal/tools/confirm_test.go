package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
)

// user stands in for the person answering the client's dialogs.
type user struct {
	mu     sync.Mutex
	asked  []*mcp.ElicitParams
	answer func(*mcp.ElicitParams) *mcp.ElicitResult
}

func (u *user) handle(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	u.mu.Lock()
	u.asked = append(u.asked, req.Params)
	u.mu.Unlock()
	return u.answer(req.Params), nil
}

func (u *user) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.asked)
}

func accept(*mcp.ElicitParams) *mcp.ElicitResult { return &mcp.ElicitResult{Action: "accept"} }

// newConfirmEnv starts a mock FreeAgent and a session with every tool, FREEAGENT_CONFIRM=all,
// and a client that asks u. protocol pins the client's protocol version ("" for the latest).
func newConfirmEnv(t *testing.T, u *user, protocol string, change ...func(*config.Tools)) *testEnv {
	t.Helper()
	m := fatest.New()
	t.Cleanup(m.Server.Close)
	cfg := m.Config(filepath.Join(t.TempDir(), "tokens.json"))
	cfg.AccessToken = fatest.AccessToken
	client, err := freeagent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	o := config.AllTools()
	o.Toolsets["raw"] = true
	o.APIURL = m.URL()
	o.Confirm = config.Confirm{Writes: true, Deletes: true, Email: true}
	for _, f := range change {
		f(&o)
	}
	copts := &mcp.ClientOptions{}
	if u != nil {
		copts.ElicitationHandler = u.handle
	}
	return &testEnv{t: t, mock: m, client: client, session: connectWith(t, client, o, copts, protocol)}
}

// Both protocols: on 2026-07-28 the client calls the tool again with the answer; before it,
// the server asks the client and calls the tool again itself.
var protocols = []string{"", "2025-11-25"}

func TestConfirmShowsTheChangeAndSendsItOnAccept(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(or(protocol, "latest"), func(t *testing.T) {
			u := &user{answer: accept}
			e := newConfirmEnv(t, u, protocol)
			e.mock.On("GET", "/contacts/2", fatest.JSON(map[string]any{"contact": map[string]any{"url": e.mock.Ref("contacts", 2), "email": "old@example.com", "town": "Leeds"}}))
			e.call("freeagent_update_contact", map[string]any{"contact_id": 2, "email": "new@example.com", "town": "Leeds"})
			if u.count() != 1 {
				t.Fatalf("asked %d times", u.count())
			}
			p := u.asked[0]
			for _, want := range []string{"Allow this change in FreeAgent?", "freeagent_update_contact", "PUT /contacts/2", "  email: old@example.com → new@example.com", "Nothing is sent"} {
				if !strings.Contains(p.Message, want) {
					t.Errorf("message lacks %q:\n%s", want, p.Message)
				}
			}
			if strings.Contains(p.Message, "town") {
				t.Errorf("message lists a field that doesn't change:\n%s", p.Message)
			}
			if props := p.RequestedSchema.(map[string]any)["properties"].(map[string]any); props[trustField] == nil {
				t.Errorf("a write can't be trusted for a while: %v", p.RequestedSchema)
			}
			if n := e.mock.Count("PUT", "/contacts/2"); n != 1 {
				t.Errorf("sent %d updates", n)
			}
		})
	}
}

func TestConfirmDeclinedSendsNothing(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(or(protocol, "latest"), func(t *testing.T) {
			for _, action := range []string{"decline", "cancel"} {
				u := &user{answer: func(*mcp.ElicitParams) *mcp.ElicitResult { return &mcp.ElicitResult{Action: action} }}
				e := newConfirmEnv(t, u, protocol)
				msg := e.fail("freeagent_create_contact", map[string]any{"organisation_name": "Example Ltd"})
				if !strings.Contains(msg, "Nothing was changed") {
					t.Errorf("%s: %s", action, msg)
				}
				if e.mock.Last("POST") != nil {
					t.Errorf("%s: sent %v", action, e.mock.Last("POST"))
				}
			}
		})
	}
}

func TestConfirmTrustCoversWritesOnly(t *testing.T) {
	u := &user{answer: func(p *mcp.ElicitParams) *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{trustField: true}}
	}}
	e := newConfirmEnv(t, u, "")
	e.call("freeagent_create_contact", map[string]any{"organisation_name": "One Ltd"})
	e.call("freeagent_create_contact", map[string]any{"organisation_name": "Two Ltd"})
	if u.count() != 1 {
		t.Fatalf("asked %d times for two writes after trusting", u.count())
	}
	e.mock.On("GET", "/contacts/7", fatest.JSON(map[string]any{"contact": map[string]any{"url": e.mock.Ref("contacts", 7), "organisation_name": "Gone Ltd"}}))
	e.call("freeagent_delete_contact", map[string]any{"contact_id": 7})
	if u.count() != 2 {
		t.Fatalf("a deletion wasn't confirmed: asked %d times", u.count())
	}
	p := u.asked[1]
	if !strings.Contains(p.Message, "can't be undone") || !strings.Contains(p.Message, "DELETE /contacts/7") || !strings.Contains(p.Message, "organisation_name: Gone Ltd") {
		t.Errorf("deletion message:\n%s", p.Message)
	}
	if props := p.RequestedSchema.(map[string]any)["properties"].(map[string]any); len(props) != 0 {
		t.Errorf("a deletion offers %v", props)
	}
}

func TestConfirmNeedsAClientThatCanAsk(t *testing.T) {
	e := newConfirmEnv(t, nil, "")
	msg := e.fail("freeagent_create_contact", map[string]any{"organisation_name": "Example Ltd"})
	if !strings.Contains(msg, "FREEAGENT_CONFIRM=none") || e.mock.Last("POST") != nil {
		t.Errorf("%s", msg)
	}
}

func TestConfirmSkipsDryRunsAndUnconfirmedKinds(t *testing.T) {
	u := &user{answer: accept}
	e := newConfirmEnv(t, u, "", func(o *config.Tools) { o.Confirm = config.Confirm{Deletes: true} })
	e.call("freeagent_create_contact", map[string]any{"organisation_name": "Example Ltd", "dry_run": true})
	e.call("freeagent_create_contact", map[string]any{"organisation_name": "Example Ltd"})
	if u.count() != 0 || e.mock.Count("POST", "/contacts") != 1 {
		t.Errorf("asked %d times, posted %d", u.count(), e.mock.Count("POST", "/contacts"))
	}
	// The raw tool goes by method: a DELETE is a deletion.
	e.mock.On("DELETE", "/contacts/3", fatest.JSON(map[string]any{}))
	e.call("freeagent_api_request", map[string]any{"method": "DELETE", "path": "/contacts/3"})
	if u.count() != 1 {
		t.Errorf("a raw DELETE wasn't confirmed")
	}
}

func TestConfirmRefusesARequestThatChangedSinceThePreview(t *testing.T) {
	var e *testEnv
	u := &user{answer: func(*mcp.ElicitParams) *mcp.ElicitResult {
		// While the user looks at the preview, the transaction changes in FreeAgent.
		e.mock.On("GET", "/bank_transactions/11", fatest.JSON(map[string]any{"bank_transaction": map[string]any{
			"url": e.mock.Ref("bank_transactions", 11), "dated_on": "2026-10-03", "amount": "-40.0", "unexplained_amount": "-40.0"}}))
		return &mcp.ElicitResult{Action: "accept"}
	}}
	e = newConfirmEnv(t, u, "")
	e.mock.On("GET", "/bank_transactions/11", fatest.JSON(map[string]any{"bank_transaction": map[string]any{
		"url": e.mock.Ref("bank_transactions", 11), "dated_on": "2026-10-03", "amount": "-36.0", "unexplained_amount": "-36.0"}}))
	msg := e.fail("freeagent_explain_bank_transaction", map[string]any{"bank_transaction_id": 11, "category": "285", "sales_tax_rate": 20})
	if !strings.Contains(msg, "no longer the one that was confirmed") || e.mock.Last("POST") != nil {
		t.Errorf("%s; sent %v", msg, e.mock.Last("POST"))
	}
	if !strings.Contains(u.asked[0].Message, "gross_value: -36.0") {
		t.Errorf("message:\n%s", u.asked[0].Message)
	}
}

func TestConfirmIsAudited(t *testing.T) {
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	answers := []string{"accept", "decline"}
	u := &user{}
	u.answer = func(*mcp.ElicitParams) *mcp.ElicitResult {
		a := answers[0]
		answers = answers[1:]
		return &mcp.ElicitResult{Action: a}
	}
	e := newConfirmEnv(t, u, "", func(o *config.Tools) { o.AuditLog = log })
	e.call("freeagent_create_contact", map[string]any{"organisation_name": "Yes Ltd"})
	e.fail("freeagent_create_contact", map[string]any{"organisation_name": "No Ltd"})
	f, err := os.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var got []string
	for s := bufio.NewScanner(f); s.Scan(); {
		var m map[string]any
		if err := json.Unmarshal(s.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%v %v %d", m["confirmation"], m["outcome"], len(m["requests"].([]any))))
	}
	if strings.Join(got, ", ") != "accepted ok 1, declined error 0" {
		t.Errorf("audit log: %v", got)
	}
}

func TestConfirmKinds(t *testing.T) {
	c := &Context{Tools: config.Tools{Confirm: config.Confirm{Writes: true, Email: true}}}
	raw := Def{Name: "freeagent_api_request", Writes: true}
	for _, tc := range []struct {
		d    Def
		args map[string]any
		want changeKind
	}{
		{Def{Gate: Write}, nil, kindWrite},
		{Def{Gate: Delete}, nil, noConfirm}, // deletes aren't confirmed here
		{Def{Gate: Email}, nil, kindEmail},
		{Def{Gate: Read}, nil, noConfirm},
		{raw, map[string]any{"method": "POST", "path": "/contacts"}, kindWrite},
		{raw, map[string]any{"method": "POST", "path": "/invoices/1/send_email"}, kindEmail},
		{raw, map[string]any{"method": "delete", "path": "/contacts/1"}, noConfirm},
	} {
		if got := c.confirmKind(tc.d, tc.args); got != tc.want {
			t.Errorf("%+v %v: %v, want %v", tc.d, tc.args, got, tc.want)
		}
	}
}

func TestStateOnlyFitsItsCall(t *testing.T) {
	k := newConfirmer()
	s := k.seal(sealed{Use: "confirm", Tool: "a", Args: "x"})
	if got, err := k.open(s, "confirm", "a"); err != nil || got.Args != "x" {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{s + "x", "x" + s, strings.Replace(s, ".", ".A", 1), ""} {
		if _, err := k.open(bad, "confirm", "a"); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := k.open(s, "confirm", "b"); err == nil {
		t.Error("state for one tool opened for another")
	}
	if _, err := k.open(s, "login", "a"); err == nil {
		t.Error("confirmation state opened as a login")
	}
	if _, err := newConfirmer().open(s, "confirm", "a"); err == nil {
		t.Error("another server's state opened")
	}
}

func TestLoginThroughALink(t *testing.T) {
	m := fatest.New()
	t.Cleanup(m.Server.Close)
	cfg := m.Config("")
	cfg.RedirectURI = fmt.Sprintf("http://127.0.0.1:%d/callback", freePort(t))
	newClient := func() *freeagent.Client {
		c := cfg
		c.TokenFile = filepath.Join(t.TempDir(), "tokens.json")
		client, err := freeagent.New(c)
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	o := config.AllTools()
	o.APIURL = m.URL()
	browser := func(p *mcp.ElicitParams) *mcp.ElicitResult {
		// The user opens the link, logs in and clicks Approve; FreeAgent sends the browser back.
		u, _ := url.Parse(p.URL)
		if p.Mode != "url" || u.Query().Get("state") == "" {
			t.Errorf("elicitation: %+v", p)
		}
		resp, err := http.Get(cfg.RedirectURI + "?code=" + m.IssueCode() + "&state=" + u.Query().Get("state"))
		if err != nil {
			t.Error(err)
		} else if resp.Body.Close(); resp.StatusCode != 200 {
			t.Errorf("redirect: HTTP %d", resp.StatusCode)
		}
		return &mcp.ElicitResult{Action: "accept"}
	}
	for _, protocol := range protocols {
		u := &user{answer: browser}
		client := newClient()
		session := connectWith(t, client, o, &mcp.ClientOptions{
			ElicitationHandler: u.handle,
			Capabilities:       &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}, URL: &mcp.URLElicitationCapabilities{}}},
		}, protocol)
		e := &testEnv{t: t, mock: m, client: client, session: session}
		out := e.call("freeagent_start_auth", nil)
		if out["logged_in"] != true || out["url"] != nil || u.count() != 1 {
			t.Errorf("%s: %v (asked %d times)", or(protocol, "latest"), out, u.count())
		}
	}

	// A client that can't open links gets the URL, and the redirect still finishes the login.
	client := newClient()
	e := &testEnv{t: t, mock: m, client: client, session: connect(t, client, o)}
	out := e.call("freeagent_start_auth", nil)
	if !strings.Contains(out["next_step"].(string), "finishes by itself") || client.Auth.HasCredentials() {
		t.Fatalf("next step: %v", out["next_step"])
	}
	u, _ := url.Parse(out["url"].(string))
	resp, err := http.Get(cfg.RedirectURI + "?code=" + m.IssueCode() + "&state=" + u.Query().Get("state"))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("redirect: %v %v", resp, err)
	}
	resp.Body.Close()
	// The login finishes in the background.
	for i := 0; !client.Auth.HasCredentials(); i++ {
		if i == 200 {
			t.Fatal("the redirect didn't finish the login")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// freePort returns a TCP port nothing is listening on.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestConfirmShowsTheEmail(t *testing.T) {
	u := &user{answer: accept}
	e := newConfirmEnv(t, u, "")
	long := strings.Repeat("Please find attached invoice INV-001. ", 8)
	e.mock.On("POST", "/invoices/1/send_email", fatest.JSON(map[string]any{}))
	e.call("freeagent_email_invoice", map[string]any{"id": 1, "to": "client@example.com", "subject": "Invoice INV-001", "body": long})
	if u.count() != 1 {
		t.Fatalf("asked %d times", u.count())
	}
	msg := u.asked[0].Message
	if !strings.Contains(msg, "Allow FreeAgent to send this email?") || !strings.Contains(msg, "to: client@example.com") || !strings.Contains(msg, strings.TrimSpace(long[:250])) {
		t.Errorf("message:\n%s", msg)
	}
}
