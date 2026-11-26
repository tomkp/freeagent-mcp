// Package fatest is a fake FreeAgent API and OAuth server for tests.
package fatest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tomkp/freeagent-mcp/internal/config"
)

// Request is a recorded API request.
type Request struct {
	Method string
	// Path is relative to /v2, e.g. /invoices/123.
	Path   string
	Query  url.Values
	Body   any // decoded JSON, or nil
	Raw    []byte
	Header http.Header
}

// Handler answers a matched API request with a status and a JSON body (or []byte for raw
// content, or a Response for custom headers).
type Handler func(r Request, match []string) (int, any)

// Response is a body with extra headers.
type Response struct {
	Header http.Header
	Body   any
}

type route struct {
	method  string
	pattern *regexp.Regexp
	fn      Handler
}

// Mock serves the API under /v2 (with OAuth at /v2/approve_app and /v2/token_endpoint)
// and signed file downloads under /files. Every API request needs a valid bearer token;
// unmatched GETs return 404, unmatched POSTs and PUTs echo their body back.
type Mock struct {
	Server *httptest.Server

	mu       sync.Mutex
	requests []Request
	routes   []route
	access   map[string]bool
	refresh  map[string]bool
	codes    map[string]bool
	files    map[string][]byte
	counter  int
	// TokenRequests counts calls to the token endpoint.
	TokenRequests int
	// TokenForms records the form of each token request.
	TokenForms []url.Values
	// TokenBasicAuth records the Basic auth user and password of each token request.
	TokenBasicAuth []string
	// FileHeaders records the headers of each signed file download.
	FileHeaders []http.Header
	// ExpiresIn is the lifetime the mock gives new access tokens (default 3600).
	ExpiresIn int
	// TokenDelay slows down the token endpoint, to widen race windows in tests.
	TokenDelay time.Duration
}

// Credentials that are valid from the start.
const (
	AccessToken  = "access-0"
	RefreshToken = "refresh-0"
	ClientID     = "test-client"
	ClientSecret = "test-secret"
)

// New starts a mock server. Close it with m.Server.Close().
func New() *Mock {
	m := &Mock{
		access:    map[string]bool{AccessToken: true},
		refresh:   map[string]bool{RefreshToken: true},
		codes:     map[string]bool{},
		files:     map[string][]byte{},
		ExpiresIn: 3600,
	}
	m.Server = httptest.NewServer(http.HandlerFunc(m.serve))
	return m
}

// URL is the API root, as FreeAgent's own URLs in responses would have it.
func (m *Mock) URL() string { return m.Server.URL + "/v2" }

// Ref is the URL of a record, such as Ref("contacts", 1).
func (m *Mock) Ref(resource string, id any) string {
	return fmt.Sprintf("%s/%s/%v", m.URL(), resource, id)
}

// Config returns FreeAgent settings pointing at the mock.
func (m *Mock) Config(tokenFile string) config.FreeAgent {
	c := config.FreeAgent{
		APIURL:       m.URL(),
		AuthURL:      m.URL(),
		ClientID:     ClientID,
		ClientSecret: ClientSecret,
		RedirectURI:  "http://localhost:8976/callback",
		TokenFile:    tokenFile,
		UserAgent:    "freeagent-mcp/test",
	}
	c.Timeout = 5e9
	return c
}

// On adds a route; pattern is a regular expression matched against the whole path (relative to /v2).
func (m *Mock) On(method, pattern string, fn Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Later routes win, so tests can override earlier ones.
	m.routes = append([]route{{method, regexp.MustCompile("^" + pattern + "$"), fn}}, m.routes...)
}

// JSON is a handler that always returns v with status 200.
func JSON(v any) Handler {
	return func(Request, []string) (int, any) { return 200, v }
}

// Paged is a handler that serves items under key one page at a time, honouring page and
// per_page (default 25) and setting X-Total-Count and Link as FreeAgent does.
func Paged(key string, items []any) Handler {
	return func(r Request, _ []string) (int, any) {
		page, _ := strconv.Atoi(r.Query.Get("page"))
		per, _ := strconv.Atoi(r.Query.Get("per_page"))
		if page < 1 {
			page = 1
		}
		if per < 1 {
			per = 25
		}
		start := min((page-1)*per, len(items))
		end := min(start+per, len(items))
		h := http.Header{}
		h.Set("X-Total-Count", strconv.Itoa(len(items)))
		// Single quotes, as the API sends them (its docs show double quotes).
		var links []string
		if end < len(items) {
			links = append(links, fmt.Sprintf(`<https://api.freeagent.com/v2/x?page=%d>; rel='next'`, page+1))
		}
		links = append(links, `<https://api.freeagent.com/v2/x?page=1>; rel='first'`)
		h.Set("Link", strings.Join(links, ", "))
		return 200, Response{Header: h, Body: map[string]any{key: items[start:end]}}
	}
}

// AddFile serves data at a signed download URL (no bearer token needed) and returns the URL.
func (m *Mock) AddFile(name string, data []byte) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[name] = data
	return m.Server.URL + "/files/" + name + "?signature=abc"
}

// Reset forgets routes and recorded requests.
func (m *Mock) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.routes, m.requests = nil, nil
}

// Requests returns the recorded API requests.
func (m *Mock) Requests() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Request(nil), m.requests...)
}

// Last returns the last request with this method (any method if ""), or nil.
func (m *Mock) Last(method string) *Request {
	reqs := m.Requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if method == "" || reqs[i].Method == method {
			return &reqs[i]
		}
	}
	return nil
}

// Count returns how many requests had this method and path.
func (m *Mock) Count(method, path string) int {
	n := 0
	for _, r := range m.Requests() {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

// IssueCode simulates the user approving a login and returns the authorisation code.
func (m *Mock) IssueCode() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counter++
	code := fmt.Sprintf("code-%d", m.counter)
	m.codes[code] = true
	return code
}

// RevokeAccess makes all current access tokens invalid (as if they expired).
func (m *Mock) RevokeAccess() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.access = map[string]bool{}
}

func (m *Mock) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/v2/token_endpoint":
		m.token(w, r)
	case strings.HasPrefix(r.URL.Path, "/files/"):
		m.file(w, r)
	case strings.HasPrefix(r.URL.Path, "/v2/"):
		m.api(w, r)
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (m *Mock) file(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.FileHeaders = append(m.FileHeaders, r.Header.Clone())
	data, ok := m.files[strings.TrimPrefix(r.URL.Path, "/files/")]
	m.mu.Unlock()
	if !ok || r.URL.Query().Get("signature") == "" {
		http.Error(w, "AccessDenied", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

func (m *Mock) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	m.mu.Lock()
	delay := m.TokenDelay
	m.mu.Unlock()
	time.Sleep(delay)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.TokenRequests++
	m.TokenForms = append(m.TokenForms, r.PostForm)
	user, pass, _ := r.BasicAuth()
	m.TokenBasicAuth = append(m.TokenBasicAuth, user+":"+pass)
	if user != ClientID || pass != ClientSecret {
		writeJSON(w, 401, map[string]string{"error": "invalid_client"})
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "refresh_token":
		rt := r.PostForm.Get("refresh_token")
		if !m.refresh[rt] {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "Invalid refresh token"})
			return
		}
		delete(m.refresh, rt) // treat refresh tokens as single-use
	case "authorization_code":
		code := r.PostForm.Get("code")
		ok := m.codes[code]
		delete(m.codes, code)
		if !ok || r.PostForm.Get("redirect_uri") == "" {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "Invalid code"})
			return
		}
	default:
		writeJSON(w, 400, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	m.counter++
	at, rt := fmt.Sprintf("access-%d", m.counter), fmt.Sprintf("refresh-%d", m.counter)
	m.access[at], m.refresh[rt] = true, true
	writeJSON(w, 200, map[string]any{"access_token": at, "token_type": "bearer", "expires_in": m.ExpiresIn, "refresh_token": rt, "refresh_token_expires_in": 631151957})
}

func (m *Mock) api(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v2")
	m.mu.Lock()
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	authorised := m.access[token]
	m.mu.Unlock()
	if !authorised {
		writeJSON(w, 401, map[string]any{"errors": map[string]any{"error": map[string]string{"message": "Access token not recognised"}}})
		return
	}
	body, _ := io.ReadAll(r.Body)
	req := Request{Method: r.Method, Path: path, Query: r.URL.Query(), Header: r.Header.Clone(), Raw: body}
	if len(bytes.TrimSpace(body)) > 0 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		_ = dec.Decode(&req.Body)
	}
	m.mu.Lock()
	m.requests = append(m.requests, req)
	routes := append([]route(nil), m.routes...)
	m.mu.Unlock()

	for _, rt := range routes {
		if rt.method != r.Method {
			continue
		}
		if match := rt.pattern.FindStringSubmatch(path); match != nil {
			status, out := rt.fn(req, match)
			if resp, ok := out.(Response); ok {
				for k, v := range resp.Header {
					w.Header()[k] = v
				}
				out = resp.Body
			}
			if b, ok := out.([]byte); ok {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.WriteHeader(status)
				_, _ = w.Write(b)
				return
			}
			if out == nil {
				w.WriteHeader(status)
				return
			}
			writeJSON(w, status, out)
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 404, map[string]any{"errors": map[string]any{"error": map[string]string{"message": "Resource not found"}}})
	case http.MethodDelete:
		w.WriteHeader(200)
	default:
		// Echo the record back, with a url, as FreeAgent returns the created or updated record.
		if obj, ok := req.Body.(map[string]any); ok {
			echo := map[string]any{}
			for k, v := range obj {
				if inner, ok := v.(map[string]any); ok {
					copy := map[string]any{"url": m.URL() + path + "/9001"}
					for ik, iv := range inner {
						copy[ik] = iv
					}
					v = copy
				}
				echo[k] = v
			}
			status := 200
			if r.Method == http.MethodPost {
				status = 201
			}
			writeJSON(w, status, echo)
			return
		}
		w.WriteHeader(200)
	}
}
