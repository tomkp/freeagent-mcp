// Package freeagent is a client for the FreeAgent accounting API (v2).
package freeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tomkp/freeagent-mcp/internal/config"
)

// Error is an API error with its HTTP status.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Query holds query parameters; nil and empty values are dropped and slices repeat the key.
type Query map[string]any

// Encode turns the query into a string, without the leading "?".
func (q Query) Encode() string {
	v := url.Values{}
	for k, val := range q {
		switch x := val.(type) {
		case nil:
		case []string:
			for _, s := range x {
				v.Add(k, s)
			}
		case *string:
			if x != nil {
				v.Add(k, *x)
			}
		case *int64:
			if x != nil {
				v.Add(k, strconv.FormatInt(*x, 10))
			}
		case *int:
			if x != nil {
				v.Add(k, strconv.Itoa(*x))
			}
		case *bool:
			if x != nil {
				v.Add(k, strconv.FormatBool(*x))
			}
		case string:
			if x != "" {
				v.Add(k, x)
			}
		case float64:
			v.Add(k, strconv.FormatFloat(x, 'f', -1, 64))
		case []any:
			for _, item := range x {
				if f, ok := item.(float64); ok {
					v.Add(k, strconv.FormatFloat(f, 'f', -1, 64))
				} else {
					v.Add(k, fmt.Sprint(item))
				}
			}
		default:
			v.Add(k, fmt.Sprint(x))
		}
	}
	return v.Encode()
}

// File is a downloaded attachment or PDF.
type File struct {
	Data        []byte
	ContentType string
	Filename    string
}

// RawBody is a request body sent as it is rather than encoded as JSON, such as a
// multipart upload. Describe is what dry runs and previews show instead of the bytes.
type RawBody struct {
	ContentType string
	Data        []byte
	Describe    any
}

// Page describes a page of a list response, from FreeAgent's paging headers.
type Page struct {
	// Total is X-Total-Count, or -1 when the response didn't say.
	Total int
	// Next reports whether the Link header has a next page.
	Next bool
}

const maxRetries = 3

// maxRetryWait caps how long one Retry-After is honoured. FreeAgent's limits reset each
// minute, so a throttled call waits for the reset rather than failing straight away.
const maxRetryWait = 65 * time.Second

// maxResponseBytes caps what is read from one API response, so a broken or hostile
// endpoint can't exhaust memory.
const maxResponseBytes = 64 << 20

// Rate limits: FreeAgent allows 120 requests a minute per user. The client keeps under
// that itself, so paging through a long list slows down rather than failing with 429s.
const (
	rateLimit  = 120
	rateWindow = time.Minute
)

// readLimited reads a response body, failing rather than truncating it past maxResponseBytes.
func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("the response is larger than %d MiB", maxResponseBytes>>20)
	}
	return data, nil
}

// limiter allows at most n requests in any window.
type limiter struct {
	mu     sync.Mutex
	n      int
	window time.Duration
	sent   []time.Time
}

// wait blocks until another request may be sent.
func (l *limiter) wait(ctx context.Context) error {
	for {
		l.mu.Lock()
		now := time.Now()
		cut := 0
		for cut < len(l.sent) && now.Sub(l.sent[cut]) >= l.window {
			cut++
		}
		l.sent = l.sent[cut:]
		if len(l.sent) < l.n {
			l.sent = append(l.sent, now)
			l.mu.Unlock()
			return nil
		}
		delay := l.window - now.Sub(l.sent[0])
		l.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Client calls the FreeAgent REST API (https://api.freeagent.com/v2). Paths are relative
// to the API root, e.g. /invoices/123. It sends the OAuth bearer token, refreshing it once
// on a 401, keeps under the rate limit and retries when throttled.
type Client struct {
	cfg     config.FreeAgent
	http    *http.Client
	Auth    *Auth
	limiter *limiter
}

// New creates a client and loads any saved tokens.
func New(cfg config.FreeAgent) (*Client, error) {
	hc := &http.Client{
		Timeout: cfg.Timeout,
		// Redirects aren't followed: one could send the bearer token, or the client secret
		// on /token_endpoint, somewhere other than the configured https URL. A 3xx is
		// reported as an error instead.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	auth, err := NewAuth(cfg, hc)
	if err != nil {
		return nil, err
	}
	return &Client{cfg: cfg, http: hc, Auth: auth, limiter: &limiter{n: rateLimit, window: rateWindow}}, nil
}

// APIURL is the API root, such as https://api.freeagent.com/v2.
func (c *Client) APIURL() string { return c.cfg.APIURL }

func userAgent(cfg config.FreeAgent) string {
	if cfg.UserAgent != "" {
		return cfg.UserAgent
	}
	return "freeagent-mcp"
}

// Get fetches JSON into out (which may be nil).
func (c *Client) Get(ctx context.Context, path string, q Query, out any) error {
	_, err := c.do(ctx, http.MethodGet, path, q, nil, out)
	return err
}

// GetPage fetches one page of a list into out and returns its paging details.
func (c *Client) GetPage(ctx context.Context, path string, q Query, out any) (Page, error) {
	h, err := c.do(ctx, http.MethodGet, path, q, nil, out)
	if err != nil {
		return Page{}, err
	}
	p := Page{Total: -1, Next: linkHasNext(h.Get("Link"))}
	if n, err := strconv.Atoi(h.Get("X-Total-Count")); err == nil {
		p.Total = n
	}
	return p, nil
}

// relParamRe matches a Link entry's rel parameter, quoted or not, capturing its value.
var relParamRe = regexp.MustCompile(`(?i)(?:^|;)\s*rel\s*=\s*["']?([^"';]*)`)

// linkHasNext reports whether a Link header has a next entry. FreeAgent's docs show
// rel="next", but the API sends rel='next', so either quote (or none) is accepted, and
// rel may hold several space-separated values.
func linkHasNext(link string) bool {
	for _, part := range strings.Split(link, ",") {
		// Only the parameters after <URL> count: the URL itself could contain rel=next.
		if i := strings.LastIndex(part, ">"); i >= 0 {
			part = part[i+1:]
		}
		for _, m := range relParamRe.FindAllStringSubmatch(part, -1) {
			for _, rel := range strings.Fields(m[1]) {
				if strings.EqualFold(rel, "next") {
					return true
				}
			}
		}
	}
	return false
}

// Post sends body as JSON.
func (c *Client) Post(ctx context.Context, path string, q Query, body, out any) error {
	_, err := c.do(ctx, http.MethodPost, path, q, body, out)
	return err
}

// Put sends body as JSON.
func (c *Client) Put(ctx context.Context, path string, q Query, body, out any) error {
	_, err := c.do(ctx, http.MethodPut, path, q, body, out)
	return err
}

// Delete sends a DELETE.
func (c *Client) Delete(ctx context.Context, path string, q Query, out any) error {
	_, err := c.do(ctx, http.MethodDelete, path, q, nil, out)
	return err
}

// Do makes a JSON request and decodes the response into out.
func (c *Client) Do(ctx context.Context, method, path string, q Query, body, out any) error {
	_, err := c.do(ctx, method, path, q, body, out)
	return err
}

// do makes a JSON request and decodes the response into out. Empty bodies leave out untouched;
// bodies that aren't JSON are stored as a string when out is *any.
func (c *Client) do(ctx context.Context, method, path string, q Query, body, out any) (http.Header, error) {
	resp, err := c.send(ctx, method, path, q, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := readLimited(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s %s: reading the response: %w", method, path, err)
	}
	if call := CallFrom(ctx); call != nil && method == http.MethodGet {
		call.remember(cleanPath(path), data)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return resp.Header, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // keeps money and IDs exact when objects are sent back
	if err := dec.Decode(out); err != nil {
		if p, ok := out.(*any); ok {
			*p = strings.TrimSpace(string(data))
			return resp.Header, nil
		}
		return nil, fmt.Errorf("%s %s: unexpected response: %w", method, path, err)
	}
	return resp.Header, nil
}

// DownloadSigned fetches a file from a signed URL FreeAgent returned (an attachment's
// content_src). The bearer token is not sent: the URL carries its own signature, and it
// points at FreeAgent's file storage rather than the API.
func (c *Client) DownloadSigned(ctx context.Context, rawURL string) (*File, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, errors.New("the attachment has no valid download URL")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return nil, errors.New("the attachment's download URL is not https; refusing to fetch it")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent(c.cfg))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not download the attachment: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("downloading the attachment failed (HTTP %d); its link may have expired, so fetch the record again for a fresh one", resp.StatusCode)
	}
	data, err := readLimited(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("downloading the attachment: %w", err)
	}
	f := &File{Data: data}
	if ct, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err == nil {
		f.ContentType = ct
	}
	return f, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func cleanPath(path string) string {
	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}
	return path
}

func (c *Client) send(ctx context.Context, method, path string, q Query, body any) (resp *http.Response, err error) {
	path = cleanPath(path)
	if call := CallFrom(ctx); call != nil && changes(method) {
		if call.DryRun() {
			return nil, call.intercept(method, path, q, body)
		}
		if err := call.check(method, path, q, body); err != nil {
			return nil, err
		}
		defer func() {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			} else if e, ok := err.(*Error); ok {
				status = e.Status
			}
			call.recordSent(method, path, status)
		}()
	}
	u := c.cfg.APIURL + path
	if qs := q.Encode(); qs != "" {
		u += "?" + qs
	}
	var payload []byte
	contentType := "application/json"
	if raw, ok := body.(*RawBody); ok {
		payload, contentType = raw.Data, raw.ContentType
	} else if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	refreshed := false
	for attempt := 0; ; attempt++ {
		token, err := c.Auth.AccessToken(ctx)
		if err != nil {
			return nil, err
		}
		if err := c.limiter.wait(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent(c.cfg))
		if body != nil {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s %s: could not reach the FreeAgent API: %w", method, path, err)
		}
		if resp.StatusCode/100 == 2 {
			return resp, nil
		}
		if resp.StatusCode == http.StatusUnauthorized && !refreshed {
			resp.Body.Close()
			refreshed = true
			if _, err := c.Auth.Refresh(ctx, token); err != nil {
				return nil, err
			}
			continue
		}
		if retryable(method, resp.StatusCode) && attempt < maxRetries {
			resp.Body.Close()
			delay := time.Duration(500<<attempt) * time.Millisecond
			if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s > 0 {
				delay = min(time.Duration(s)*time.Second, maxRetryWait)
			}
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, &Error{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("%s %s failed (HTTP %d). FreeAgent's error message (quoted from the API): \"%s\".%s", method, path, resp.StatusCode, upstreamText(errorMessage(resp.StatusCode, data)), hint(resp.StatusCode)),
		}
	}
}

// retryable reports whether a failed request may be sent again. A 429 means FreeAgent
// refused it before doing anything, so any method may be retried. A 502, 503 or 504 may
// come after the request took effect, so a POST (creating a record, emailing an invoice)
// is never repeated on one: it could do the thing twice.
func retryable(method string, status int) bool {
	switch status {
	case http.StatusTooManyRequests:
		return true
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return method != http.MethodPost
	}
	return false
}

// errorMessage pulls a readable message out of a FreeAgent error body, which nests
// messages in various shapes, such as {"errors":{"error":{"message":"..."}}} or
// {"errors":[{"message":"..."}]}.
func errorMessage(status int, data []byte) string {
	var j any
	if json.Unmarshal(data, &j) != nil {
		if s := strings.TrimSpace(string(data)); s != "" && !strings.HasPrefix(s, "<") {
			return truncate(s, 500)
		}
		return http.StatusText(status)
	}
	var parts []string
	seen := map[string]bool{}
	var walk func(v any, key string)
	walk = func(v any, key string) {
		if len(parts) >= 10 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(x[k], k)
			}
		case []any:
			for _, e := range x {
				walk(e, key)
			}
		case string:
			if (key == "message" || key == "error" || key == "errors" || key == "error_description") && x != "" && !seen[x] {
				seen[x] = true
				parts = append(parts, x)
			}
		}
	}
	walk(j, "")
	if len(parts) == 0 {
		return truncate(string(data), 500)
	}
	return truncate(strings.Join(parts, "; "), 1000)
}

func hint(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return " The access token was rejected. Log in again with `freeagent-mcp login` or the freeagent_start_auth tool."
	case http.StatusForbidden:
		return " FreeAgent refused this request. The FreeAgent user who approved this app may not have a high enough permission level for it (for example Banking, or Tax, Accounting & Users), or the company's subscription doesn't include the feature."
	case http.StatusNotFound:
		return " Check the ID (list tools return the IDs), and that the record belongs to this company."
	case http.StatusUnprocessableEntity:
		return " FreeAgent rejected the values sent; check required fields, dates, categories and VAT rates."
	case http.StatusTooManyRequests:
		return " FreeAgent's rate limit (120 requests a minute, 3600 an hour) was hit; wait a minute and try again, or fetch less (narrower dates, fewer pages)."
	}
	return ""
}
