package tools

import (
	"context"
	"encoding/base64"
	"fmt"
	"mime"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/freeagent"
)

// ---------------------------------------------------------------- paging

// PageArgs are the paging arguments of list tools. FreeAgent pages start at 1 and hold up
// to 100 items.
type PageArgs struct {
	Page    *int `json:"page,omitempty" jsonschema:"Page to fetch, starting at 1 (default 1)"`
	PerPage *int `json:"per_page,omitempty" jsonschema:"Results per page, up to 100 (default 50)"`
	All     bool `json:"all,omitempty" jsonschema:"Fetch every page (up to limit results, default 1000) instead of a single page"`
	// MaxItems caps how many results All fetches (default 1000, at most maxPagedItems).
	// It isn't an argument: list tools set it from limit (see fetchCap).
	MaxItems *int `json:"-"`
}

const (
	// defaultPagedItems is how many results all=true fetches when limit doesn't say.
	defaultPagedItems = 1000
	// maxPagedItems caps limit with all=true, so one call can't page through an unbounded number of results.
	maxPagedItems = 10000
	// maxPerPage is FreeAgent's largest page.
	maxPerPage = 100
)

// fetchCap is how many results all=true fetches for a list's limit. Without a local
// filter (search) it stops at limit; with one, limit counts matches, so it fetches at
// least the default and filters those.
func fetchCap(limit *int, filtering bool) *int {
	n := defaultPagedItems
	if limit != nil && *limit > 0 && (!filtering || *limit > n) {
		n = *limit
	}
	n = min(n, maxPagedItems)
	return &n
}

// fetchPaged fetches one page, or every page with All, maps the items and narrows
// them with the list arguments. key is the list's key in the response, such as
// "invoices". Without search, total is FreeAgent's count of every match; with search,
// it counts the matches among the items fetched (searched).
func fetchPaged(ctx context.Context, c *freeagent.Client, path string, q freeagent.Query, key string, a PageArgs, l ListArgs, mapFn func(Obj) Obj) (Obj, error) {
	if a.MaxItems == nil {
		a.MaxItems = fetchCap(l.Limit, strings.TrimSpace(l.Search) != "")
	}
	res, items, err := fetchPages(ctx, c, path, q, key, a)
	if err != nil {
		return nil, err
	}
	if mapFn != nil {
		items = mapItems(items, mapFn)
	}
	if l.Search != "" {
		res["searched"] = len(items)
		items = l.filter(items)
		res["total"] = len(items)
		delete(res, "next_page")
	}
	return l.project(res, l.limit(items)), nil
}

// fetchPages fetches one page, or every page with All, and returns the paging
// details ({page, total, next_page} or {total, truncated, note}) and the items.
func fetchPages(ctx context.Context, c *freeagent.Client, path string, q freeagent.Query, key string, a PageArgs) (Obj, []Obj, error) {
	if q == nil {
		q = freeagent.Query{}
	}
	page := 1
	if a.Page != nil {
		page = max(*a.Page, 1)
	}
	if !a.All {
		size := 50
		if a.PerPage != nil {
			size = min(max(*a.PerPage, 1), maxPerPage)
		}
		q["page"], q["per_page"] = page, size
		var res Obj
		p, err := c.GetPage(ctx, path, q, &res)
		if err != nil {
			return nil, nil, err
		}
		items := freeagent.List(res, key)
		out := Obj{"page": page}
		if p.Total >= 0 {
			out["total"] = p.Total
		} else {
			out["total"] = len(items)
		}
		if p.Next {
			out["next_page"] = page + 1
		}
		return out, items, nil
	}
	maxItems := defaultPagedItems
	if a.MaxItems != nil && *a.MaxItems > 0 {
		maxItems = min(*a.MaxItems, maxPagedItems)
	}
	var items []Obj
	total := -1
	next := true
	for next && len(items) < maxItems {
		q["page"], q["per_page"] = page, maxPerPage
		var res Obj
		p, err := c.GetPage(ctx, path, q, &res)
		if err != nil {
			return nil, nil, err
		}
		got := freeagent.List(res, key)
		items = append(items, got...)
		if p.Total >= 0 {
			total = p.Total
		}
		// Without a next link, a full page means more when the total says so or isn't known.
		next = p.Next || (len(got) == maxPerPage && (p.Total < 0 || len(items) < p.Total))
		if len(got) == 0 {
			next = false
		}
		page++
	}
	if total < 0 {
		total = len(items)
	}
	out := Obj{"total": total}
	if len(items) > maxItems || next {
		out["truncated"] = true
		out["note"] = fmt.Sprintf("Stopped after fetching %d results; raise limit (up to 10000) or narrow the filters to see the rest.", maxItems)
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	return out, items, nil
}

// fetchAll fetches every page of a list, up to maxPagedItems, for tools that summarise
// a whole list (totals, aged debtors). truncated reports whether there were more.
func fetchAll(ctx context.Context, c *freeagent.Client, path string, q freeagent.Query, key string) ([]Obj, bool, error) {
	n := maxPagedItems
	res, items, err := fetchPages(ctx, c, path, q, key, PageArgs{All: true, MaxItems: &n})
	if err != nil {
		return nil, false, err
	}
	return items, res["truncated"] == true, nil
}

func mapItems(items []Obj, f func(Obj) Obj) []Obj {
	out := make([]Obj, len(items))
	for i, it := range items {
		out[i] = f(it)
	}
	return out
}

// ---------------------------------------------------------------- objects

// set copies only non-empty values into an object (zero strings and nil pointers are skipped).
func set(o Obj, kv ...any) Obj {
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i].(string)
		switch v := kv[i+1].(type) {
		case nil:
		case string:
			if v != "" {
				o[k] = v
			}
		case Money:
			if v != "" {
				o[k] = v
			}
		case Quantity:
			if v != "" {
				o[k] = v
			}
		case Rate:
			if v != "" {
				o[k] = v
			}
		case *string:
			if v != nil {
				o[k] = *v
			}
		case *int64:
			if v != nil {
				o[k] = *v
			}
		case *int:
			if v != nil {
				o[k] = *v
			}
		case *bool:
			if v != nil {
				o[k] = *v
			}
		case *Money:
			if v != nil {
				o[k] = *v
			}
		case *Quantity:
			if v != nil {
				o[k] = *v
			}
		case *Rate:
			if v != nil {
				o[k] = *v
			}
		case Obj:
			if v != nil {
				o[k] = v
			}
		case []Obj:
			if v != nil {
				o[k] = v
			}
		default:
			// A nil pointer of a type not listed above would otherwise be sent as null,
			// which clears the field in FreeAgent instead of leaving it alone.
			if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
				continue
			}
			o[k] = v
		}
	}
	return o
}

func merge(base Obj, extra map[string]any) Obj {
	for k, v := range extra {
		base[k] = v
	}
	return base
}

func path(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// ref is the URL FreeAgent uses to refer to a record, such as
// https://api.freeagent.com/v2/contacts/123, or nil when id is nil.
func (c *Context) ref(resource string, id *int64) any {
	if id == nil {
		return nil
	}
	return c.url(resource, *id)
}

// url is the URL of the record resource/id.
func (c *Context) url(resource string, id any) string {
	return fmt.Sprintf("%s/%s/%v", c.APIURL, resource, id)
}

// categoryRef is the URL of a category, given its nominal code (such as 285 or 750-1).
func (c *Context) categoryRef(code string) any {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil
	}
	return c.url("categories", code)
}

var nominalCodeRe = regexp.MustCompile(`^\d{1,3}(-\d+)?$`)

// checkNominalCode validates a category's nominal code.
func checkNominalCode(code string) error {
	if code != "" && !nominalCodeRe.MatchString(strings.TrimSpace(code)) {
		return fmt.Errorf("%q is not a nominal code; use the code from freeagent_list_categories, such as 285 or 750-1", code)
	}
	return nil
}

// ---------------------------------------------------------------- files

var mimeTypes = map[string]string{
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".heic": "image/heic", ".tif": "image/tiff", ".tiff": "image/tiff", ".csv": "text/csv", ".txt": "text/plain",
	".ofx": "application/x-ofx", ".qif": "application/qif",
}

func mimeTypeFor(name string) string {
	if t, ok := mimeTypes[strings.ToLower(filepath.Ext(name))]; ok {
		return t
	}
	if t := mime.TypeByExtension(filepath.Ext(name)); t != "" {
		t, _, _ = strings.Cut(t, ";")
		return t
	}
	return "application/octet-stream"
}

const (
	// maxUploadBytes is FreeAgent's limit for an attachment.
	maxUploadBytes = 5 << 20
	maxEmbedBytes  = 8 << 20 // larger downloads are saved or described, not embedded in the result
)

// attachmentTypes are the file types FreeAgent accepts as attachments, mapped to the
// content_type it expects.
var attachmentTypes = map[string]string{
	"image/png": "image/png", "image/x-png": "image/x-png", "image/jpeg": "image/jpeg", "image/jpg": "image/jpeg",
	"image/gif": "image/gif", "application/pdf": "application/x-pdf", "application/x-pdf": "application/x-pdf",
}

// Attachment is a file to upload, such as a receipt.
type Attachment struct {
	FileName      string `json:"filename" jsonschema:"File name including its extension, for example receipt.jpg"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"The file as base64, or as a data URI (data:image/jpeg;base64,...)"`
	FilePath      string `json:"file_path,omitempty" jsonschema:"Instead of content_base64: path to a file in the server's FREEAGENT_FILES_DIR (absolute, or relative to it). Only works when the server sets FREEAGENT_FILES_DIR"`
	MimeType      string `json:"mime_type,omitempty" jsonschema:"MIME type: image/png, image/jpeg, image/gif or application/pdf (guessed from the file name when omitted)"`
	Description   string `json:"description,omitempty" jsonschema:"Description of the file"`
}

var (
	dataURIRe = regexp.MustCompile(`(?s)^data:([^;,]+)?(?:;[^,]*)?,(.*)$`)
	spaceRe   = regexp.MustCompile(`\s+`)
)

// body builds the attachment object FreeAgent expects: data (base64), file_name,
// content_type and description.
func (a Attachment) body(c *Context) (Obj, error) {
	mimeType := strings.ToLower(a.MimeType)
	var b64 string
	switch {
	case a.FilePath != "":
		data, err := c.readLocalFile(a.FilePath)
		if err != nil {
			return nil, err
		}
		b64 = base64.StdEncoding.EncodeToString(data)
	case a.ContentBase64 != "":
		b64 = a.ContentBase64
		if m := dataURIRe.FindStringSubmatch(b64); m != nil {
			if mimeType == "" {
				mimeType = strings.ToLower(m[1])
			}
			b64 = m[2]
		}
		b64 = spaceRe.ReplaceAllString(b64, "")
		if _, err := base64.StdEncoding.DecodeString(b64); err != nil {
			if _, err2 := base64.RawStdEncoding.DecodeString(b64); err2 != nil {
				return nil, fmt.Errorf("the content of %s is not valid base64", a.FileName)
			}
		}
		if len(b64)*3/4 > maxUploadBytes {
			return nil, fmt.Errorf("%s is larger than FreeAgent's 5 MB limit for attachments", a.FileName)
		}
	default:
		return nil, fmt.Errorf("give content_base64 or file_path for %s", a.FileName)
	}
	if a.FileName == "" {
		return nil, fmt.Errorf("give the attachment's filename")
	}
	if mimeType == "" {
		mimeType = mimeTypeFor(a.FileName)
	}
	ct, ok := attachmentTypes[mimeType]
	if !ok {
		return nil, fmt.Errorf("FreeAgent only accepts PNG, JPEG, GIF and PDF attachments, not %s (%s)", a.FileName, mimeType)
	}
	return set(Obj{"data": b64, "file_name": a.FileName, "content_type": ct}, "description", a.Description), nil
}

// fileResult returns a downloaded file: images inline, other files (PDFs) as an embedded resource.
func fileResult(c *Context, f *freeagent.File, name, uri, saveTo string) (Result, error) {
	mimeType := f.ContentType
	if mimeType == "" || mimeType == "application/octet-stream" || mimeType == "binary/octet-stream" {
		mimeType = mimeTypeFor(name)
	}
	if mimeType == "application/x-pdf" {
		mimeType = "application/pdf"
	}
	meta := Obj{"filename": name, "mime_type": mimeType, "bytes": len(f.Data)}
	if saveTo != "" {
		saved, err := c.saveLocalFile(saveTo, name, f.Data)
		if err != nil {
			return Result{}, err
		}
		meta["saved_to"] = saved
	}
	var content []mcp.Content
	switch {
	case len(f.Data) > maxEmbedBytes:
		note := fmt.Sprintf("Too large to return inline (over %d MB)", maxEmbedBytes>>20)
		if saveTo == "" {
			note += "; use save_to to save it"
		}
		meta["note"] = note + "."
	case strings.HasPrefix(mimeType, "image/"):
		content = append(content, &mcp.ImageContent{Data: f.Data, MIMEType: mimeType})
	default:
		content = append(content, &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: uri, MIMEType: mimeType, Blob: f.Data}})
	}
	text := textResult(meta)
	text.Content = append(text.Content, content...)
	return Result{text}, nil
}

// downloadReadOnly is the readOnlyHint of the download tools. With FREEAGENT_FILES_DIR set,
// their save_to writes files on the server, so they aren't read-only (though never
// destructive: existing files are not overwritten).
func (c *Context) downloadReadOnly() *bool {
	return boolPtr(c.FilesDir == "")
}

// SaveTo is the save_to argument of download tools.
const saveToDescription = "Also save the file in the server's FREEAGENT_FILES_DIR: a directory (the file keeps its name) or a file path, absolute or relative to it. Existing files are never overwritten. Only works when the server sets FREEAGENT_FILES_DIR"

// ---------------------------------------------------------------- requests

// isDryRun reports whether the tool call in ctx is a dry run.
func isDryRun(ctx context.Context) bool {
	call := freeagent.CallFrom(ctx)
	return call != nil && call.DryRun()
}

// getRecord fetches the record at p and returns the object under key (such as "invoice").
func (c *Context) getRecord(ctx context.Context, p, key string) (Obj, error) {
	var res Obj
	if err := c.Client.Get(ctx, p, nil, &res); err != nil {
		return nil, err
	}
	o, _ := res[key].(Obj)
	if o == nil {
		return nil, fmt.Errorf("unexpected response from %s: no %q", p, key)
	}
	return o, nil
}

// create POSTs {key: body} to p and returns the created object.
func (c *Context) create(ctx context.Context, p, key string, q freeagent.Query, body Obj) (Obj, error) {
	var res Obj
	if err := c.Client.Post(ctx, p, q, Obj{key: body}, &res); err != nil {
		return nil, err
	}
	o, _ := res[key].(Obj)
	return o, nil
}

// update sends a partial update ({key: body}) to the record at p and returns the record as
// it is afterwards. FreeAgent only changes the fields sent. In a dry run the record is
// fetched first, so the preview shows what would change.
func (c *Context) update(ctx context.Context, p, key string, body Obj) (Obj, error) {
	if isDryRun(ctx) {
		_ = c.Client.Get(ctx, p, nil, nil)
	}
	var put Obj
	if err := c.Client.Put(ctx, p, nil, Obj{key: body}, &put); err != nil {
		return nil, err
	}
	if o, ok := put[key].(Obj); ok {
		return o, nil
	}
	o, err := c.getRecord(ctx, p, key)
	if err != nil {
		return Obj{"updated": true}, nil // the update worked; reading it back didn't
	}
	return o, nil
}

// remove deletes the record at p. In a dry run it is fetched first, so the preview shows it.
func (c *Context) remove(ctx context.Context, p string) error {
	if isDryRun(ctx) {
		_ = c.Client.Get(ctx, p, nil, nil)
	}
	return c.Client.Delete(ctx, p, nil, nil)
}
