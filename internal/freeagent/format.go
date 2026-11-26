package freeagent

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// Obj is a JSON object from the API. The API's objects are passed around
// generically so fields this server doesn't know about survive.
type Obj = map[string]any

// Compact drops nil, "", empty slices/maps and false booleans so summaries stay small.
func Compact(o Obj) Obj {
	for k, v := range o {
		switch x := v.(type) {
		case nil:
			delete(o, k)
		case string:
			if x == "" {
				delete(o, k)
			}
		case bool:
			if !x {
				delete(o, k)
			}
		case []any:
			if len(x) == 0 {
				delete(o, k)
			}
		case []string:
			if len(x) == 0 {
				delete(o, k)
			}
		case []Obj:
			if len(x) == 0 {
				delete(o, k)
			}
		case Obj:
			if len(x) == 0 {
				delete(o, k)
			}
		}
	}
	return o
}

// Get walks nested objects: Get(o, "invoice", "contact").
func Get(o any, path ...string) any {
	cur := o
	for _, p := range path {
		m, ok := cur.(Obj)
		if !ok {
			return nil
		}
		cur = m[p]
	}
	return cur
}

// Str returns a nested string (or a number formatted as a string), or "".
func Str(o any, path ...string) string {
	switch v := Get(o, path...).(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// Bool returns a nested boolean, or false.
func Bool(o any, path ...string) bool {
	switch v := Get(o, path...).(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

// Num returns a nested number, accepting numbers and decimal strings.
func Num(o any, path ...string) (float64, bool) {
	switch v := Get(o, path...).(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

// Money returns a nested amount rounded to the penny, or nil when absent.
func Money(o any, path ...string) any {
	f, ok := Num(o, path...)
	if !ok {
		return nil
	}
	return Round(f)
}

// Round rounds an amount to the penny.
func Round(f float64) float64 {
	return math.Round(f*100) / 100
}

// List returns a nested array of objects.
func List(o any, path ...string) []Obj {
	arr, _ := Get(o, path...).([]any)
	out := make([]Obj, 0, len(arr))
	for _, x := range arr {
		if m, ok := x.(Obj); ok {
			out = append(out, m)
		}
	}
	return out
}

// Objs keeps the objects in a decoded JSON array.
func Objs(arr []any) []Obj {
	return List(Obj{"a": arr}, "a")
}

// IDFromURL returns the last path segment of a FreeAgent resource URL, such as "123" for
// https://api.freeagent.com/v2/invoices/123 or "285" for a category. It returns "" for "".
func IDFromURL(u string) string {
	u = strings.TrimRight(u, "/")
	if u == "" {
		return ""
	}
	if i := strings.LastIndex(u, "/"); i >= 0 {
		return u[i+1:]
	}
	return u
}

// ID returns the ID of the resource whose URL is at path: a number when it is one
// (most resources), otherwise the string (category nominal codes such as "285" stay
// strings, see RefID), or nil when absent.
func ID(o any, path ...string) any {
	s := IDFromURL(Str(o, path...))
	if s == "" {
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	return s
}

// RefID is the ID of the resource whose URL is at path, as a string ("" when absent).
func RefID(o any, path ...string) string {
	return IDFromURL(Str(o, path...))
}
