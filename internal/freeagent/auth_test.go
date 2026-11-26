package freeagent_test

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
)

func newClient(t *testing.T, m *fatest.Mock, edit func(c *config.FreeAgent)) (*freeagent.Client, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "tokens.json")
	cfg := m.Config(file)
	if edit != nil {
		edit(&cfg)
	}
	c, err := freeagent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c, file
}

func TestLoginFlow(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.On("GET", "/users/me", fatest.JSON(map[string]any{"user": map[string]any{"email": "a@example.com"}}))
	c, file := newClient(t, m, nil)

	start, err := c.Auth.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(start.URL)
	if u.Path != "/v2/approve_app" || u.Query().Get("client_id") != fatest.ClientID || u.Query().Get("response_type") != "code" ||
		u.Query().Get("redirect_uri") != "http://localhost:8976/callback" || u.Query().Get("state") != start.State {
		t.Fatalf("authorize URL: %s", start.URL)
	}

	code := m.IssueCode()
	redirected := "http://localhost:8976/callback?code=" + code + "&state=" + start.State
	res, err := c.Auth.CompleteLogin(context.Background(), redirected, "")
	if err != nil {
		t.Fatal(err)
	}
	if res["has_refresh_token"] != true {
		t.Errorf("result: %v", res)
	}
	if got := m.TokenBasicAuth[len(m.TokenBasicAuth)-1]; got != fatest.ClientID+":"+fatest.ClientSecret {
		t.Errorf("token endpoint auth: %q", got)
	}
	if f := m.TokenForms[len(m.TokenForms)-1]; f.Get("client_secret") != "" {
		t.Error("the client secret was sent in the body as well as in Basic auth")
	}
	saved, err := freeagent.TokenStore{File: file}.Load()
	if err != nil || saved == nil || saved.AccessToken == "" || saved.RefreshToken == "" || saved.RefreshExpiresAt == 0 {
		t.Fatalf("tokens not saved: %+v %v", saved, err)
	}
	st, _ := os.Stat(file)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("token file mode %v", st.Mode().Perm())
	}

	// The state is single-use.
	if _, err := c.Auth.CompleteLogin(context.Background(), redirected, ""); err == nil {
		t.Error("a used state was accepted again")
	}
}

func TestLoginRefusesUnknownState(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	c, _ := newClient(t, m, nil)
	if _, err := c.Auth.StartLogin(); err != nil {
		t.Fatal(err)
	}
	code := m.IssueCode()
	if _, err := c.Auth.CompleteLogin(context.Background(), "http://localhost:8976/callback?code="+code+"&state=forged", ""); err == nil {
		t.Fatal("a code with someone else's state was accepted")
	}
	if _, err := c.Auth.CompleteLogin(context.Background(), code, ""); err == nil {
		t.Fatal("a bare code without a state was accepted")
	}
	if m.TokenRequests != 0 {
		t.Errorf("the code was exchanged %d times", m.TokenRequests)
	}
}

func TestLoginNeedsSecret(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	c, _ := newClient(t, m, func(c *config.FreeAgent) { c.ClientSecret = "" })
	if _, err := c.Auth.StartLogin(); err == nil || !strings.Contains(err.Error(), "FREEAGENT_CLIENT_SECRET") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefreshRotatesAndPersists(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.On("GET", "/company", fatest.JSON(map[string]any{"company": map[string]any{"name": "Example Ltd"}}))
	c, file := newClient(t, m, func(c *config.FreeAgent) { c.RefreshToken = fatest.RefreshToken })

	if err := c.Get(context.Background(), "/company", nil, nil); err != nil {
		t.Fatal(err)
	}
	saved, _ := freeagent.TokenStore{File: file}.Load()
	if saved == nil || saved.RefreshToken == fatest.RefreshToken || saved.RefreshToken == "" {
		t.Fatalf("rotated refresh token not saved: %+v", saved)
	}

	// A new process starts from the file, not the (now spent) env token.
	c2, err := freeagent.New(func() config.FreeAgent { cfg := m.Config(file); cfg.RefreshToken = fatest.RefreshToken; return cfg }())
	if err != nil {
		t.Fatal(err)
	}
	m.RevokeAccess()
	if err := c2.Get(context.Background(), "/company", nil, nil); err != nil {
		t.Fatalf("second process: %v", err)
	}
	if m.TokenRequests != 2 {
		t.Errorf("token requests = %d, want 2", m.TokenRequests)
	}
}

func TestRefreshOn401Once(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.On("GET", "/company", fatest.JSON(map[string]any{"company": map[string]any{}}))
	c, _ := newClient(t, m, func(c *config.FreeAgent) { c.RefreshToken = fatest.RefreshToken })
	if err := c.Get(context.Background(), "/company", nil, nil); err != nil {
		t.Fatal(err)
	}
	m.RevokeAccess()
	if err := c.Get(context.Background(), "/company", nil, nil); err != nil {
		t.Fatalf("after revocation: %v", err)
	}
	if m.TokenRequests != 2 {
		t.Errorf("token requests = %d, want 2", m.TokenRequests)
	}
}

func TestConcurrentRefreshSpendsTokenOnce(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.TokenDelay = 50 * time.Millisecond
	m.On("GET", "/company", fatest.JSON(map[string]any{"company": map[string]any{}}))
	c, _ := newClient(t, m, func(c *config.FreeAgent) { c.RefreshToken = fatest.RefreshToken })
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- c.Get(context.Background(), "/company", nil, nil)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if m.TokenRequests != 1 {
		t.Errorf("token requests = %d, want 1", m.TokenRequests)
	}
}

func TestRejectedRefreshIsNotRetried(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	c, _ := newClient(t, m, func(c *config.FreeAgent) { c.RefreshToken = "spent" })
	for i := 0; i < 3; i++ {
		err := c.Get(context.Background(), "/company", nil, nil)
		if err == nil || !strings.Contains(err.Error(), "Log in again") {
			t.Fatalf("err = %v", err)
		}
	}
	if m.TokenRequests != 1 {
		t.Errorf("token requests = %d, want 1", m.TokenRequests)
	}
	if st := c.Auth.Status(); st["authenticated"] != false || st["error"] == nil {
		t.Errorf("status: %v", st)
	}
}

func TestNotLoggedIn(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	c, _ := newClient(t, m, nil)
	if err := c.Get(context.Background(), "/company", nil, nil); err != freeagent.ErrNotLoggedIn {
		t.Fatalf("err = %v", err)
	}
	st := c.Auth.Status()
	for _, k := range []string{"access_token", "refresh_token"} {
		if _, ok := st[k]; ok {
			t.Errorf("status shows %s", k)
		}
	}
}

func TestStaticAccessTokenFallsBackToRefresh(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.On("GET", "/company", fatest.JSON(map[string]any{"company": map[string]any{}}))
	c, _ := newClient(t, m, func(c *config.FreeAgent) {
		c.AccessToken = "expired"
		c.RefreshToken = fatest.RefreshToken
	})
	if err := c.Get(context.Background(), "/company", nil, nil); err != nil {
		t.Fatal(err)
	}
	if m.TokenRequests != 1 {
		t.Errorf("token requests = %d", m.TokenRequests)
	}
}
