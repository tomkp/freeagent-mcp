package freeagent_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
)

func staticClient(t *testing.T, m *fatest.Mock) *freeagent.Client {
	c, _ := newClient(t, m, func(c *config.FreeAgent) { c.AccessToken = fatest.AccessToken })
	return c
}

func TestHeaders(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	c := staticClient(t, m)
	_ = c.Post(context.Background(), "/contacts", nil, map[string]any{"contact": map[string]any{"organisation_name": "X"}}, nil)
	r := m.Last("POST")
	if r == nil || r.Header.Get("User-Agent") != "freeagent-mcp/test" || r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers: %v", r)
	}
}

func TestGetPage(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	items := make([]any, 30)
	for i := range items {
		items[i] = map[string]any{"url": m.Ref("contacts", i)}
	}
	m.On("GET", "/contacts", fatest.Paged("contacts", items))
	c := staticClient(t, m)
	var out map[string]any
	p, err := c.GetPage(context.Background(), "/contacts", freeagent.Query{"page": 1, "per_page": 25}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 30 || !p.Next || len(freeagent.List(out, "contacts")) != 25 {
		t.Fatalf("page 1: %+v, %d items", p, len(freeagent.List(out, "contacts")))
	}
	p, err = c.GetPage(context.Background(), "/contacts", freeagent.Query{"page": 2, "per_page": 25}, &out)
	if err != nil || p.Next || len(freeagent.List(out, "contacts")) != 5 {
		t.Fatalf("page 2: %+v %v", p, err)
	}
}

func TestGetPageLinkFormats(t *testing.T) {
	const u = "<https://api.freeagent.com/v2/invoices?page=2&per_page=100>"
	for link, want := range map[string]bool{
		// What the API sends: single quotes, next after last.
		"<https://api.freeagent.com/v2/invoices?page=4&per_page=100>; rel='last', " + u + "; rel='next'": true,
		// What its docs show.
		u + `; rel="next"`:                             true,
		u + "; rel=next":                               true,
		u + `; REL="Next"`:                             true,
		u + `; rel="last next"`:                        true,
		u + "; rel='nextpage'":                         false,
		u + "; rel='last'":                             false,
		"<https://example.com/?rel=next>; rel='first'": false,
		"": false,
	} {
		m := fatest.New()
		m.On("GET", "/invoices", func(fatest.Request, []string) (int, any) {
			return 200, fatest.Response{Header: http.Header{"Link": {link}}, Body: map[string]any{"invoices": []any{}}}
		})
		var out map[string]any
		p, err := staticClient(t, m).GetPage(context.Background(), "/invoices", nil, &out)
		m.Server.Close()
		if err != nil || p.Next != want {
			t.Errorf("Link %q: next = %v, want %v (%v)", link, p.Next, want, err)
		}
	}
}

func TestRetriesWhenThrottled(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	var calls atomic.Int32
	m.On("GET", "/company", func(fatest.Request, []string) (int, any) {
		if calls.Add(1) == 1 {
			h := http.Header{}
			h.Set("Retry-After", "1")
			return 429, fatest.Response{Header: h, Body: map[string]any{"errors": "You must not exceed 120 requests per 60 seconds"}}
		}
		return 200, map[string]any{"company": map[string]any{"name": "Example Ltd"}}
	})
	c := staticClient(t, m)
	var out map[string]any
	if err := c.Get(context.Background(), "/company", nil, &out); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || freeagent.Str(out, "company", "name") != "Example Ltd" {
		t.Fatalf("calls %d, out %v", calls.Load(), out)
	}
}

func TestPostNotRetriedOn503(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	var calls atomic.Int32
	m.On("POST", "/invoices", func(fatest.Request, []string) (int, any) {
		calls.Add(1)
		return 503, map[string]any{}
	})
	c := staticClient(t, m)
	if err := c.Post(context.Background(), "/invoices", nil, map[string]any{}, nil); err == nil {
		t.Fatal("no error")
	}
	if calls.Load() != 1 {
		t.Fatalf("a POST was sent %d times", calls.Load())
	}
}

func TestErrorMessages(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.On("POST", "/invoices", fatest.Handler(func(fatest.Request, []string) (int, any) {
		return 422, map[string]any{"errors": []any{map[string]any{"message": "Contact can't be blank"}, map[string]any{"message": "Dated on \"is\" invalid\n"}}}
	}))
	m.On("GET", "/bank_accounts", fatest.Handler(func(fatest.Request, []string) (int, any) {
		return 403, map[string]any{"errors": map[string]any{"error": map[string]any{"message": "Access denied"}}}
	}))
	c := staticClient(t, m)
	err := c.Post(context.Background(), "/invoices", nil, map[string]any{}, nil)
	if err == nil || !strings.Contains(err.Error(), "Contact can't be blank; Dated on 'is' invalid") || !strings.Contains(err.Error(), "HTTP 422") {
		t.Fatalf("err = %v", err)
	}
	err = c.Get(context.Background(), "/bank_accounts", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "Access denied") || !strings.Contains(err.Error(), "permission level") {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadSignedSendsNoToken(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	c := staticClient(t, m)
	u := m.AddFile("r.png", []byte("PNGDATA"))
	f, err := c.DownloadSigned(context.Background(), u)
	if err != nil || string(f.Data) != "PNGDATA" {
		t.Fatalf("%v %v", f, err)
	}
	if h := m.FileHeaders[0].Get("Authorization"); h != "" {
		t.Errorf("the bearer token was sent to the file store: %q", h)
	}
	if _, err := c.DownloadSigned(context.Background(), "http://example.com/x"); err == nil {
		t.Error("a plain http URL was fetched")
	}
}

func TestDryRunStopsWrites(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.On("GET", "/contacts/1", fatest.JSON(map[string]any{"contact": map[string]any{"email": "old@example.com", "town": "Leeds"}}))
	c := staticClient(t, m)
	call := &freeagent.Call{}
	call.SetDryRun()
	ctx := freeagent.WithCall(context.Background(), call)
	if err := c.Get(ctx, "/contacts/1", nil, nil); err != nil {
		t.Fatal(err)
	}
	err := c.Put(ctx, "/contacts/1", nil, map[string]any{"contact": map[string]any{"email": "new@example.com", "town": "Leeds"}}, nil)
	if _, ok := err.(*freeagent.DryRunError); !ok {
		t.Fatalf("err = %v", err)
	}
	if m.Count("PUT", "/contacts/1") != 0 {
		t.Fatal("the PUT was sent")
	}
	p := call.Intercepted().Preview()
	changes, _ := p["changes"].(freeagent.Obj)
	changed, _ := changes["changed"].(freeagent.Obj)
	if _, ok := changed["contact.email"]; !ok || len(changed) != 1 {
		t.Fatalf("preview: %v", p)
	}
}

func TestDiffComparesAmountsByValue(t *testing.T) {
	d := freeagent.Diff(map[string]any{"price": "120.0", "qty": "1"}, map[string]any{"price": "120.00", "qty": "2"})
	changed, _ := d["changed"].(freeagent.Obj)
	if _, ok := changed["price"]; ok || len(changed) != 1 {
		t.Fatalf("diff: %v", d)
	}
}

func TestExpectSendsOnlyTheConfirmedRequest(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	c := staticClient(t, m)
	contact := map[string]any{"contact": map[string]any{"organisation_name": "Example Ltd"}}
	note := map[string]any{"note": map[string]any{"note": "hi"}}
	confirmed := []string{freeagent.Fingerprint("POST", "/contacts", nil, contact), freeagent.Fingerprint("POST", "/notes", nil, note)}

	// The same requests, built again, in the same order, go through.
	call := &freeagent.Call{}
	call.Expect(confirmed)
	ctx := freeagent.WithCall(context.Background(), call)
	if err := c.Post(ctx, "/contacts", nil, map[string]any{"contact": map[string]any{"organisation_name": "Example Ltd"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Post(ctx, "/notes", nil, note, nil); err != nil {
		t.Fatal(err)
	}
	// A request beyond the confirmed ones is refused.
	before := len(m.Requests())
	if err := c.Post(ctx, "/notes", nil, note, nil); err != freeagent.ErrNotConfirmed || len(m.Requests()) != before {
		t.Errorf("an extra request: %v", err)
	}

	// A different request is refused, and so is everything after it.
	call = &freeagent.Call{}
	call.Expect(confirmed)
	ctx = freeagent.WithCall(context.Background(), call)
	for _, b := range []any{map[string]any{"contact": map[string]any{"organisation_name": "Other Ltd"}}, contact} {
		if err := c.Post(ctx, "/contacts", nil, b, nil); err != freeagent.ErrNotConfirmed || len(m.Requests()) != before {
			t.Errorf("%v: %v", b, err)
		}
	}

	// When the preview sent nothing, no change may be sent.
	call = &freeagent.Call{}
	call.Expect(nil)
	if err := c.Post(freeagent.WithCall(context.Background(), call), "/contacts", nil, contact, nil); err != freeagent.ErrNotConfirmed || len(m.Requests()) != before {
		t.Errorf("no change previewed: %v", err)
	}
}
