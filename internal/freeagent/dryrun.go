package freeagent

// Dry runs and the record of what a tool call sent.
//
// A tool call puts a *Call in its context. The client then records every
// request that changes something (for the audit log) and, in a dry run, stops
// each one before it is sent. GETs still go through, so a preview can be built
// from the live record.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"sync"
)

// changes reports whether a request can change something in FreeAgent. Every FreeAgent
// endpoint that isn't a GET changes something.
func changes(method string) bool {
	return method != http.MethodGet && method != http.MethodHead
}

// Call records the requests made for one tool call.
type Call struct {
	mu          sync.Mutex
	dryRun      bool
	sent        []SentRequest
	fetched     []fetched
	intercepted *Intercepted
	// later are requests stopped after the first, by a tool that carries on past a
	// stopped request to preview a second step.
	later []*Intercepted
	// expecting means only the requests in expect may change something, in that order: the
	// ones the user confirmed. checked counts those sent so far, and refused is set once one
	// didn't match, after which nothing more is sent.
	expecting bool
	expect    []string
	checked   int
	refused   bool
}

// SentRequest is a request that changes something, as sent to FreeAgent.
type SentRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Status is the HTTP status, or 0 when no response arrived.
	Status int `json:"status,omitempty"`
}

// Intercepted is a request of a dry run that would have changed something. It was not sent.
type Intercepted struct {
	Method string
	Path   string
	Query  Query
	Body   any
	// Current is the record the request would change, when the call fetched it first.
	Current any
	// fingerprint identifies the request exactly (see Fingerprint).
	fingerprint string
}

// Fingerprint returns what identifies the request: the same request, built again from the
// same arguments and data, has the same fingerprint.
func (i *Intercepted) Fingerprint() string { return i.fingerprint }

// Fingerprint identifies a request that changes something by its method, path, query and
// body, so a request can be checked against one a dry run previewed.
func Fingerprint(method, path string, q Query, body any) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s %s?%s\n", method, cleanPath(path), q.Encode())
	if raw, ok := body.(*RawBody); ok {
		fmt.Fprintf(h, "%s\n", raw.ContentType)
		h.Write(raw.Data)
	} else if body != nil {
		// Decoded and encoded again, so the same content always gives the same bytes
		// (object keys sorted, numbers as they were written).
		if data, err := json.Marshal(body); err == nil {
			if v, err := normalise(data); err == nil {
				data, _ = json.Marshal(v)
			}
			h.Write(data)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ErrNotConfirmed is returned, without sending anything, for a request that isn't the one
// the user confirmed.
var ErrNotConfirmed = errors.New("nothing was sent: the request is no longer the one that was confirmed (the data in FreeAgent may have changed since the preview). Call the tool again to see a new preview")

// Expect limits the call to sending the requests with these fingerprints, in this order:
// the ones the user confirmed. Any other request that changes something, and any request
// after one that didn't match, is refused with ErrNotConfirmed. An empty list means the
// preview changed nothing, so no change may be sent.
func (c *Call) Expect(fingerprints []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expecting, c.expect = true, fingerprints
}

// check is called before a request that changes something is sent.
func (c *Call) check(method, path string, q Query, body any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.expecting {
		return nil
	}
	if c.refused || c.checked >= len(c.expect) || Fingerprint(method, path, q, body) != c.expect[c.checked] {
		c.refused = true
		return ErrNotConfirmed
	}
	c.checked++
	return nil
}

type fetched struct {
	path string
	data any
}

type callKey struct{}

// WithCall returns a context whose requests are recorded in call.
func WithCall(ctx context.Context, call *Call) context.Context {
	return context.WithValue(ctx, callKey{}, call)
}

// CallFrom returns the Call in ctx, or nil.
func CallFrom(ctx context.Context) *Call {
	call, _ := ctx.Value(callKey{}).(*Call)
	return call
}

// SetDryRun makes the call a dry run: no request that changes something is sent.
func (c *Call) SetDryRun() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dryRun = true
}

// DryRun reports whether the call is a dry run.
func (c *Call) DryRun() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dryRun
}

// Sent returns the requests that changed something (or tried to).
func (c *Call) Sent() []SentRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]SentRequest(nil), c.sent...)
}

// Later returns the requests a dry run stopped after the first one.
func (c *Call) Later() []*Intercepted {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Intercepted(nil), c.later...)
}

// Intercepted returns the first request a dry run stopped, or nil.
func (c *Call) Intercepted() *Intercepted {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.intercepted
}

func (c *Call) recordSent(method, path string, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, SentRequest{method, path, status})
}

// remember keeps a GET response during a dry run, so an update can be shown as a diff.
func (c *Call) remember(path string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dryRun {
		return
	}
	if v, err := normalise(data); err == nil {
		c.fetched = append(c.fetched, fetched{path, v})
	}
}

// intercept records a request a dry run stops and returns the error the tool sees.
func (c *Call) intercept(method, path string, q Query, body any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b any
	if raw, ok := body.(*RawBody); ok {
		b = raw.Describe
	} else if body != nil {
		if data, err := json.Marshal(body); err == nil {
			b, _ = normalise(data)
		}
	}
	i := &Intercepted{Method: method, Path: path, Query: q, Body: b, Current: c.currentLocked(method, path), fingerprint: Fingerprint(method, path, q, body)}
	if c.intercepted == nil {
		c.intercepted = i
	} else {
		c.later = append(c.later, i)
	}
	return &DryRunError{Method: method, Path: path}
}

// currentLocked finds the record a PUT or DELETE changes among the responses fetched
// earlier in the call: the response from the same path.
func (c *Call) currentLocked(method, path string) any {
	if method == http.MethodPost {
		return nil
	}
	for i := len(c.fetched) - 1; i >= 0; i-- {
		if c.fetched[i].path == path {
			if _, ok := c.fetched[i].data.(map[string]any); ok {
				return c.fetched[i].data
			}
		}
	}
	return nil
}

// normalise decodes JSON keeping numbers exact, so values from the API and
// bodies built here compare equal when they hold the same thing.
func normalise(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// DryRunError is returned for a request a dry run didn't send.
type DryRunError struct{ Method, Path string }

func (e *DryRunError) Error() string {
	return fmt.Sprintf("dry run: %s %s was not sent", e.Method, e.Path)
}

// Preview describes an intercepted request for the model: what would be sent, and for
// an update of a record the call fetched first, the fields that would change.
func (i *Intercepted) Preview() Obj {
	send := Obj{"method": i.Method, "path": i.Path}
	if qs := i.Query.Encode(); qs != "" {
		send["query"] = qs
	}
	out := Obj{"dry_run": true, "would_send": send}
	switch {
	case i.Current != nil && i.Method != http.MethodDelete && i.Body != nil:
		out["changes"] = Diff(i.Current, i.Body)
	case i.Body != nil:
		send["body"] = ShortenFiles(i.Body)
	}
	if i.Current != nil && i.Method == http.MethodDelete {
		out["current"] = ShortenFiles(i.Current)
	}
	return out
}

// Diff lists the fields an update would change, as {changed: {path: {from, to}},
// added: {path: value}}. Fields are named by path, such as invoice.invoice_items[0].price.
// FreeAgent updates are partial (fields left out keep their values), so only the
// fields in the body are compared.
func Diff(current, body any) Obj {
	d := &differ{changed: Obj{}, added: Obj{}}
	d.walk("", current, body)
	out := Obj{}
	for name, o := range map[string]Obj{"changed": d.changed, "added": d.added} {
		if len(o) > 0 {
			out[name] = o
		}
	}
	return out
}

type differ struct{ changed, added Obj }

func (d *differ) walk(path string, from, to any) {
	fo, fok := from.(map[string]any)
	tob, tok := to.(map[string]any)
	if fok && tok {
		for _, k := range sortedKeys(tob) {
			p := joinPath(path, k)
			if _, ok := fo[k]; !ok {
				if tob[k] != nil {
					d.added[p] = ShortenFiles(tob[k])
				}
				continue
			}
			d.walk(p, fo[k], tob[k])
		}
		return
	}
	if !sameJSON(from, to) {
		d.changed[path] = Obj{"from": ShortenFiles(from), "to": ShortenFiles(to)}
	}
}

// sameJSON compares two decoded values; numbers and numeric strings compare by value, so
// 120, "120.0" and 120.00 are equal (FreeAgent returns amounts as strings).
func sameJSON(a, b any) bool {
	if af, ok := numeric(a); ok {
		if bf, ok := numeric(b); ok {
			return af == bf
		}
	}
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return bytes.Equal(ab, bb)
}

var numericRe = regexp.MustCompile(`^-?\d+(\.\d+)?$`)

func numeric(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		if numericRe.MatchString(x) {
			f, err := strconv.ParseFloat(x, 64)
			return f, err == nil
		}
	}
	return 0, false
}

func sortedKeys(o map[string]any) []string {
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

var dataURIRe = regexp.MustCompile(`^data:([^;,]*)[^,]*,`)

// ShortenFiles replaces long file contents (data URIs and base64 strings over
// 256 characters) with a short description, so previews and the audit log stay
// readable and don't copy receipts around.
func ShortenFiles(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = ShortenFiles(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = ShortenFiles(val)
		}
		return out
	case string:
		if len(x) <= 256 {
			return x
		}
		if m := dataURIRe.FindStringSubmatch(x); m != nil {
			return fmt.Sprintf("[%s file, %d characters of base64]", firstNonEmpty(m[1], "unknown"), len(x)-len(m[0]))
		}
		if base64Re.MatchString(x) {
			return fmt.Sprintf("[%d characters of base64]", len(x))
		}
	}
	return v
}

var base64Re = regexp.MustCompile(`^[A-Za-z0-9+/=\s]+$`)

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
