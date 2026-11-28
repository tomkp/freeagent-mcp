package freeagent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tomkp/freeagent-mcp/internal/config"
)

// Tokens is what the token file holds.
type Tokens struct {
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAt is when the access token expires (Unix milliseconds).
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// RefreshExpiresAt is when the refresh token expires (Unix milliseconds), if FreeAgent said.
	RefreshExpiresAt int64  `json:"refresh_expires_at,omitempty"`
	ObtainedAt       string `json:"obtained_at,omitempty"`
	// Seed fingerprints the FREEAGENT_REFRESH_TOKEN these tokens descend from, so a new one in the env takes over.
	Seed string `json:"seed,omitempty"`
}

type tokenResponse struct {
	AccessToken           string `json:"access_token"`
	TokenType             string `json:"token_type"`
	ExpiresIn             int64  `json:"expires_in"`
	RefreshToken          string `json:"refresh_token"`
	RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
}

// failedRefresh remembers a refresh that failed, so it isn't retried on every call.
type failedRefresh struct {
	refreshToken string
	rejected     bool // FreeAgent refused the refresh token (HTTP 4xx other than 429), so it will never work
	at           time.Time
	err          error
}

// tokenError is an error response from the token endpoint.
type tokenError struct {
	status int
	msg    string
}

func (e *tokenError) Error() string { return e.msg }

const (
	expiryMargin = time.Minute // refresh a little before the access token expires
	// pendingLoginTTL matches the lifetime of a FreeAgent authorisation code.
	pendingLoginTTL = 15 * time.Minute
	// refreshRetryAfter is how long to wait after a refresh fails for a reason other than
	// FreeAgent rejecting the refresh token, such as a network error.
	refreshRetryAfter = 10 * time.Second
)

// ErrNotLoggedIn is returned when there are no credentials at all.
var ErrNotLoggedIn = errors.New("not logged in to FreeAgent. Run `freeagent-mcp login` (or `docker compose run --rm -p 127.0.0.1:8976:8976 freeagent-mcp login`), or use the freeagent_start_auth tool")

func fingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// TokenStore reads and writes the token file atomically, readable only by its owner.
type TokenStore struct{ File string }

// Load returns nil when the file doesn't exist yet.
func (s TokenStore) Load() (*Tokens, error) {
	b, err := os.ReadFile(s.File)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the token file %s: %w", s.File, err)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil, nil
	}
	var t Tokens
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("the token file %s is not valid JSON; delete it and log in again", s.File)
	}
	return &t, nil
}

// Save writes the tokens via a temporary file and rename, so a crash never leaves a half-written file.
func (s TokenStore) Save(t *Tokens) error {
	if err := os.MkdirAll(filepath.Dir(s.File), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(t, "", "  ")
	tmp := fmt.Sprintf("%s.%d.tmp", s.File, os.Getpid())
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.File)
}

// Auth handles OAuth 2.0 for the FreeAgent API: the authorisation code flow to
// log in, and refresh tokens to stay logged in.
//
// FreeAgent returns a new refresh token with every refresh. Its docs don't say
// whether the old one stays valid, so it is treated as single-use: the newest
// refresh token is written to the token file before the new access token is
// used, and refreshes never run concurrently.
type Auth struct {
	cfg   config.FreeAgent
	http  *http.Client
	Store TokenStore

	mu             sync.Mutex // guards the fields below
	tokens         *Tokens
	pending        map[string]time.Time // state -> when the login started
	lastError      string
	persistWarning string
	staticRejected bool           // FREEAGENT_ACCESS_TOKEN is used until the API rejects it
	failed         *failedRefresh // the last refresh that failed, until one succeeds
	fileMod        time.Time      // modification time of the token file when last read or written

	refreshMu sync.Mutex // serialises refreshes within this process; lockTokens does so across processes
	lockWarn  sync.Once
}

// NewAuth loads saved tokens, letting a new FREEAGENT_REFRESH_TOKEN take over.
func NewAuth(cfg config.FreeAgent, client *http.Client) (*Auth, error) {
	a := &Auth{cfg: cfg, http: client, Store: TokenStore{File: cfg.TokenFile}, pending: map[string]time.Time{}}
	saved, err := a.Store.Load()
	if err != nil {
		return nil, err
	}
	if cfg.RefreshToken != "" {
		seed := fingerprint(cfg.RefreshToken)
		if saved == nil || saved.RefreshToken == "" || saved.Seed != seed {
			saved = &Tokens{RefreshToken: cfg.RefreshToken, Seed: seed}
		}
	}
	a.tokens = saved
	a.fileMod = a.modTime()
	return a, nil
}

func (a *Auth) modTime() time.Time {
	st, err := os.Stat(a.Store.File)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

// reloadLocked picks up tokens written by another process, such as
// `freeagent-mcp login` run while the server is up, so the server neither keeps
// using an old login nor overwrites the new one. Callers hold a.mu.
func (a *Auth) reloadLocked() {
	m := a.modTime()
	if m.IsZero() || m.Equal(a.fileMod) {
		return
	}
	a.fileMod = m
	t, err := a.Store.Load()
	if err != nil || t == nil || (t.AccessToken == "" && t.RefreshToken == "") {
		return
	}
	a.tokens = t
	a.lastError = ""
	a.staticRejected = a.cfg.AccessToken != "" // a newer login replaces a fixed access token
}

// lockTokens takes the cross-process lock on the token file (<file>.lock). If the lock
// file can't be created, for example on a read-only volume, it carries on without it.
func (a *Auth) lockTokens(ctx context.Context) (func(), error) {
	err := os.MkdirAll(filepath.Dir(a.Store.File), 0o700)
	if err == nil {
		var unlock func()
		if unlock, err = lockFile(ctx, a.Store.File+".lock"); err == nil {
			return unlock, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("waiting for another freeagent-mcp process to finish refreshing the tokens: %w", ctx.Err())
		}
	}
	a.lockWarn.Do(func() {
		log.Printf("freeagent-mcp: could not lock %s.lock (%v); don't run other freeagent-mcp processes with the same token file", a.Store.File, err)
	})
	return func() {}, nil
}

// CredentialFiles are the files that hold credentials: the token file and, when one is
// configured, the saved app (the OAuth identifier and secret). Tools must never read or
// write them.
func (a *Auth) CredentialFiles() []string {
	files := []string{a.Store.File}
	if a.cfg.AppFile != "" {
		files = append(files, a.cfg.AppFile)
	}
	return files
}

// HasCredentials reports whether any credentials are available (they may still be expired or revoked).
func (a *Auth) HasCredentials() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.AccessToken != "" || (a.tokens != nil && (a.tokens.AccessToken != "" || a.tokens.RefreshToken != ""))
}

// Status describes the login without revealing any tokens.
func (a *Auth) Status() map[string]any {
	has := a.HasCredentials()
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.tokens
	if t == nil {
		t = &Tokens{}
	}
	source := "none"
	switch {
	case a.cfg.AccessToken != "" && !a.staticRejected:
		source = "FREEAGENT_ACCESS_TOKEN"
	case t.RefreshToken != "" || t.AccessToken != "":
		source = "token file"
	}
	env := "production"
	if a.cfg.Sandbox {
		env = "sandbox"
	}
	out := map[string]any{
		"authenticated":            has && a.lastError == "",
		"environment":              env,
		"api_url":                  a.cfg.APIURL,
		"client_id_configured":     a.cfg.ClientID != "",
		"client_secret_configured": a.cfg.ClientSecret != "",
		"source":                   source,
		"token_file":               a.cfg.TokenFile,
		"has_refresh_token":        t.RefreshToken != "",
		"access_token_valid":       t.AccessToken != "" && t.ExpiresAt > time.Now().UnixMilli(),
	}
	if t.ExpiresAt > 0 {
		out["access_token_expires"] = time.UnixMilli(t.ExpiresAt).UTC().Format(time.RFC3339)
	}
	if t.RefreshExpiresAt > 0 {
		out["refresh_token_expires"] = time.UnixMilli(t.RefreshExpiresAt).UTC().Format(time.RFC3339)
	}
	if t.ObtainedAt != "" {
		out["last_login_or_refresh"] = t.ObtainedAt
	}
	if a.lastError != "" {
		out["error"] = a.lastError
	}
	if a.persistWarning != "" {
		out["warning"] = a.persistWarning
	}
	return out
}

// AccessToken returns a valid access token, refreshing it first when it has expired or is about to.
func (a *Auth) AccessToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	a.reloadLocked()
	if a.cfg.AccessToken != "" && !a.staticRejected {
		a.mu.Unlock()
		return a.cfg.AccessToken, nil
	}
	if t := a.tokens; t != nil && t.AccessToken != "" && (t.ExpiresAt == 0 || time.UnixMilli(t.ExpiresAt).Add(-expiryMargin).After(time.Now())) {
		a.mu.Unlock()
		return t.AccessToken, nil
	}
	a.mu.Unlock()
	return a.Refresh(ctx, "")
}

// Refresh gets a new access token with the refresh token. rejected is the
// access token the API just refused (if any); when another caller has already
// replaced it, that newer token is returned instead of refreshing again,
// because a rotated refresh token may only be usable once.
func (a *Auth) Refresh(ctx context.Context, rejected string) (string, error) {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	// Another process (a second server, or `freeagent-mcp login`) may share the token file. Holding
	// the file lock from reading the tokens until the rotated ones are saved means only one of
	// them ever spends a given refresh token; the others pick up its new tokens just below.
	unlock, err := a.lockTokens(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()

	a.mu.Lock()
	a.reloadLocked()
	if a.cfg.AccessToken != "" && rejected == a.cfg.AccessToken {
		a.staticRejected = true
	}
	t := a.tokens
	if t != nil && t.AccessToken != "" && t.AccessToken != rejected && time.UnixMilli(t.ExpiresAt).Add(-expiryMargin).After(time.Now()) {
		a.mu.Unlock()
		return t.AccessToken, nil
	}
	if t == nil || t.RefreshToken == "" {
		a.mu.Unlock()
		if a.cfg.AccessToken != "" {
			return "", errors.New("the access token in FREEAGENT_ACCESS_TOKEN was rejected or has expired, and there is no refresh token. Log in with `freeagent-mcp login`")
		}
		return "", ErrNotLoggedIn
	}
	refreshToken, seed := t.RefreshToken, t.Seed
	a.mu.Unlock()

	if a.cfg.ClientID == "" || a.cfg.ClientSecret == "" {
		return "", errors.New("FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET are required to refresh the access token")
	}
	// Don't send a refresh token FreeAgent has just refused again on every tool call: one it
	// rejected won't start working (a new login replaces it), and after other failures,
	// such as FreeAgent being unreachable, wait a little before trying again.
	a.mu.Lock()
	if f := a.failed; f != nil && f.refreshToken == refreshToken && (f.rejected || time.Since(f.at) < refreshRetryAfter) {
		a.mu.Unlock()
		return "", f.err
	}
	a.mu.Unlock()
	// Once the request is sent, FreeAgent rotates the refresh token, and the old one may then
	// be unusable. So the exchange, and saving whatever comes back, must not be cut short when
	// the tool call that triggered the refresh is cancelled: they get their own timeout instead.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.Timeout)
	defer cancel()
	res, err := a.tokenRequest(rctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}})
	if err != nil {
		var te *tokenError
		a.mu.Lock()
		a.lastError = err.Error()
		a.failed = &failedRefresh{refreshToken: refreshToken, rejected: errors.As(err, &te) && te.status/100 == 4 && te.status != http.StatusTooManyRequests, at: time.Now(), err: err}
		a.mu.Unlock()
		return "", err
	}
	// The old refresh token is kept only if FreeAgent didn't rotate it.
	if res.RefreshToken == "" {
		res.RefreshToken = refreshToken
	}
	return a.accept(res, seed), nil
}

// LoginStart is what StartLogin returns.
type LoginStart struct {
	URL         string `json:"url"`
	State       string `json:"state"`
	RedirectURI string `json:"redirect_uri"`
}

// StartLogin builds the URL the user opens to authorise this app, and remembers its state.
func (a *Auth) StartLogin() (*LoginStart, error) {
	if a.cfg.ClientID == "" || a.cfg.ClientSecret == "" {
		return nil, errors.New("set FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET (the OAuth identifier and secret of your app at https://dev.freeagent.com) before logging in")
	}
	state := randomString(18)
	a.mu.Lock()
	for s, created := range a.pending {
		if time.Since(created) > pendingLoginTTL {
			delete(a.pending, s)
		}
	}
	a.pending[state] = time.Now()
	a.mu.Unlock()
	q := url.Values{
		"client_id":     {a.cfg.ClientID},
		"redirect_uri":  {a.cfg.RedirectURI},
		"response_type": {"code"},
		"state":         {state},
	}
	return &LoginStart{URL: a.cfg.AuthURL + "/approve_app?" + q.Encode(), State: state, RedirectURI: a.cfg.RedirectURI}, nil
}

// PendingState reports whether state belongs to a login started with StartLogin
// that hasn't expired or been completed yet. It doesn't use the state up.
func (a *Auth) PendingState(state string) bool {
	if state == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	created, ok := a.pending[state]
	return ok && time.Since(created) <= pendingLoginTTL
}

var urlish = regexp.MustCompile(`(?i)^https?://|^/|code=`)

// CompleteLogin finishes a login started with StartLogin. It accepts the full URL the
// browser was redirected to (preferred, as it carries the state) or just the code, in
// which case state must be the one StartLogin returned. A code without the state of a
// pending login is refused, so a code from someone else's login can't be slipped in.
func (a *Auth) CompleteLogin(ctx context.Context, redirectedURLOrCode, state string) (map[string]any, error) {
	input := strings.TrimSpace(redirectedURLOrCode)
	state = strings.TrimSpace(state)
	var code string
	if urlish.MatchString(input) {
		query := input
		if i := strings.Index(input, "?"); i >= 0 {
			query = input[i+1:]
		} else if i := strings.Index(input, "&"); i >= 0 {
			query = input[i+1:]
		}
		query, _, _ = strings.Cut(query, "#")
		params, _ := url.ParseQuery(query)
		if s := params.Get("state"); s != "" {
			if state != "" && s != state {
				return nil, errors.New("the state in the URL doesn't match the state given. Start again")
			}
			state = s
		}
		if state != "" && !a.PendingState(state) {
			return nil, errors.New("this login link has expired or wasn't started by this server (the state doesn't match). Start again")
		}
		if e := params.Get("error"); e != "" {
			if d := params.Get("error_description"); d != "" {
				e += " (" + d + ")"
			}
			return nil, fmt.Errorf("FreeAgent returned an error instead of a code: %s", upstreamText(truncate(e, 300)))
		}
		code = params.Get("code")
	} else {
		code = input
	}
	if code == "" {
		return nil, errors.New("no authorisation code found. Paste the whole URL your browser was sent to after you clicked Approve")
	}
	if state == "" {
		return nil, errors.New("the login's state is missing. Paste the whole URL your browser was sent to after you clicked Approve (it contains state=), or pass the state that starting the login returned")
	}

	a.mu.Lock()
	created, found := a.pending[state]
	delete(a.pending, state)
	a.mu.Unlock()
	if !found {
		return nil, errors.New("this login link has expired or wasn't started by this server (the state doesn't match). Start again")
	}
	if time.Since(created) > pendingLoginTTL {
		return nil, errors.New("this login attempt has expired. Start again")
	}

	res, err := a.tokenRequest(ctx, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {a.cfg.RedirectURI},
	})
	if err != nil {
		return nil, err
	}
	seed := ""
	if a.cfg.RefreshToken != "" {
		seed = fingerprint(a.cfg.RefreshToken)
	}
	// Wait for any refresh in another process to finish, so it can't overwrite this login.
	if unlock, err := a.lockTokens(ctx); err == nil {
		defer unlock()
	}
	a.accept(res, seed)
	a.mu.Lock()
	a.staticRejected = true // a fresh login replaces any fixed access token
	a.mu.Unlock()
	st := a.Status()
	out := map[string]any{"logged_in": true, "has_refresh_token": st["has_refresh_token"], "token_file": st["token_file"], "environment": st["environment"]}
	if v, ok := st["warning"]; ok {
		out["warning"] = v
	}
	return out, nil
}

// accept stores a token response, persisting it before the new access token is handed out.
func (a *Auth) accept(res *tokenResponse, seed string) string {
	now := time.Now()
	t := &Tokens{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		ObtainedAt:   now.UTC().Format(time.RFC3339),
		Seed:         seed,
	}
	if res.ExpiresIn > 0 {
		t.ExpiresAt = now.Add(time.Duration(res.ExpiresIn) * time.Second).UnixMilli()
	}
	if res.RefreshTokenExpiresIn > 0 {
		t.RefreshExpiresAt = now.Add(time.Duration(res.RefreshTokenExpiresIn) * time.Second).UnixMilli()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tokens = t
	a.lastError = ""
	a.failed = nil
	if err := a.Store.Save(t); err != nil {
		// Carry on with the in-memory tokens, but a restart would need a new login.
		a.persistWarning = fmt.Sprintf("could not save tokens to %s: %v. They will be lost on restart; mount a writable volume there", a.cfg.TokenFile, err)
		log.Printf("freeagent-mcp: %s", a.persistWarning)
	} else {
		a.persistWarning = ""
		a.fileMod = a.modTime()
	}
	return t.AccessToken
}

var refreshRejectedRe = regexp.MustCompile(`(?i)invalid_grant|invalid_token|expired|revoked`)

func (a *Auth) tokenRequest(ctx context.Context, form url.Values) (*tokenResponse, error) {
	if a.cfg.ClientID == "" || a.cfg.ClientSecret == "" {
		return nil, errors.New("FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET must both be set")
	}
	ctx, cancel := context.WithTimeout(ctx, a.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.AuthURL+"/token_endpoint", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent(a.cfg))
	// FreeAgent authenticates the app with HTTP Basic: the OAuth identifier and secret.
	req.SetBasicAuth(a.cfg.ClientID, a.cfg.ClientSecret)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the FreeAgent token endpoint at %s: %w", a.cfg.AuthURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &e)
		reason := strings.Trim(e.Error+": "+e.Description, ": ")
		if reason == "" {
			reason = truncate(strings.TrimSpace(string(body)), 200)
		}
		if reason == "" {
			reason = resp.Status
		}
		reason = upstreamText(truncate(reason, 500))
		hint := ""
		switch {
		case form.Get("grant_type") == "refresh_token" && refreshRejectedRe.MatchString(reason):
			hint = " The refresh token was rejected: it may have expired, been revoked (for example by disconnecting the app in FreeAgent), or been used already. Log in again with `freeagent-mcp login` or the freeagent_start_auth tool."
		case strings.Contains(strings.ToLower(reason), "invalid_client"):
			hint = " Check FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET (the OAuth identifier and secret in the FreeAgent developer dashboard), and FREEAGENT_SANDBOX: sandbox apps only work against the sandbox."
		case strings.Contains(strings.ToLower(reason), "redirect"):
			hint = fmt.Sprintf(" Check that FREEAGENT_REDIRECT_URI (%s) is one of the redirect URIs of your app in the FreeAgent developer dashboard.", a.cfg.RedirectURI)
		case resp.StatusCode == http.StatusTooManyRequests:
			hint = " FreeAgent allows 15 token refreshes a minute; wait a minute and try again."
		}
		return nil, &tokenError{status: resp.StatusCode, msg: fmt.Sprintf("FreeAgent token request failed (HTTP %d): %s.%s", resp.StatusCode, reason, hint)}
	}
	var res tokenResponse
	if err := json.Unmarshal(body, &res); err != nil || res.AccessToken == "" {
		return nil, errors.New("the token response had no access_token")
	}
	return &res, nil
}

// truncate shortens s to at most n bytes without splitting a UTF-8 character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// upstreamText makes text from a FreeAgent error response safe to show the model inside
// quotes: control and invisible formatting characters (newlines, bidi overrides) become
// spaces, and double quotes become single ones, so it can't break out of its quoting or
// pass for freeagent-mcp's own text.
func upstreamText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '"':
			return '\''
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == utf8.RuneError:
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
