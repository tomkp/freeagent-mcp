// Package update finds out, at most once a day, whether a newer freeagent-mcp has been
// released, so the server can say so. Nothing installs itself: a bundle opened from a
// file in Claude Desktop is never updated by Claude, and its user is the least likely to
// be watching GitHub.
//
// The check is one request to github.com for the address of the latest release. It
// carries no credentials and nothing about the user or their books, and a failure is
// silent.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// latestURL redirects to the latest full release, .../releases/tag/v1.2.3. Unlike
	// GitHub's API it has no hourly limit for callers that aren't logged in.
	latestURL = "https://github.com/tomkp/freeagent-mcp/releases/latest"
	bundleURL = latestURL + "/download/freeagent-mcp.mcpb"
	guideURL  = "https://github.com/tomkp/freeagent-mcp/blob/main/docs/install.md#updating"

	interval = 24 * time.Hour
	timeout  = 5 * time.Second
)

var (
	release = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)
	tagged  = regexp.MustCompile(`/releases/tag/v(\d+\.\d+\.\d+)$`)
)

// Checker remembers the latest release. A nil Checker checks nothing and has no notice.
type Checker struct {
	current string
	exe     string // this program's path, which says how it was installed
	cache   string // file the answer is kept in between runs; "" keeps it in memory only
	url     string
	client  *http.Client
	now     func() time.Time

	mu       sync.Mutex
	latest   string
	checked  time.Time
	checking bool
}

// saved is the content of the cache file.
type saved struct {
	Checked time.Time `json:"checked"`
	Latest  string    `json:"latest"`
}

// New returns a Checker for a server of version current, or nil when current isn't a
// release (a development build or a pre-release has no "newer" to be told about).
// cacheFile is where the answer is kept, so starting the server often doesn't mean
// asking often.
func New(current, cacheFile string) *Checker {
	if !release.MatchString(current) {
		return nil
	}
	exe, _ := os.Executable()
	c := &Checker{
		current: current,
		exe:     exe,
		cache:   cacheFile,
		url:     latestURL,
		now:     time.Now,
		// The redirect itself is the answer, so it isn't followed.
		client: &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	if b, err := os.ReadFile(cacheFile); err == nil {
		var s saved
		if json.Unmarshal(b, &s) == nil && release.MatchString(s.Latest) {
			c.latest, c.checked = s.Latest, s.Checked
		}
	}
	return c
}

// Notice says that a newer release exists and how to get it, or "" when there is none
// known. It never waits: if the last check is more than a day old it starts one in the
// background, whose answer the next call sees.
func (c *Checker) Notice() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	stale := c.now().Sub(c.checked) >= interval && !c.checking
	if stale {
		c.checking = true
	}
	c.mu.Unlock()
	if stale {
		go c.check(context.Background())
	}
	return c.notice()
}

// NoticeNow is Notice for a command that is about to exit: it waits for the check, for
// as long as ctx and the request's own timeout allow.
func (c *Checker) NoticeNow(ctx context.Context) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	stale := c.now().Sub(c.checked) >= interval && !c.checking
	if stale {
		c.checking = true
	}
	c.mu.Unlock()
	if stale {
		c.check(ctx)
	}
	return c.notice()
}

func (c *Checker) notice() string {
	c.mu.Lock()
	latest := c.latest
	c.mu.Unlock()
	if !newer(latest, c.current) {
		return ""
	}
	return fmt.Sprintf("freeagent-mcp %s has been released; this is %s. %s", latest, c.current, howToUpdate(c.exe))
}

// check asks for the latest release and remembers the answer. A failure counts as a
// check, so a machine that can't reach GitHub asks once a day, not on every call.
func (c *Checker) check(ctx context.Context) {
	latest := c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checking = false
	c.checked = c.now()
	if latest == "" {
		return
	}
	c.latest = latest
	if c.cache == "" {
		return
	}
	// Best effort: where the file can't be written, the answer lasts as long as the process.
	if b, err := json.Marshal(saved{Checked: c.checked, Latest: latest}); err == nil {
		if os.MkdirAll(filepath.Dir(c.cache), 0o700) == nil {
			_ = os.WriteFile(c.cache, append(b, '\n'), 0o600)
		}
	}
}

// fetch returns the latest release's version, or "" if it couldn't be found out. The
// version is taken only from a redirect of the expected shape, so nothing else a server
// might send can end up in the notice.
func (c *Checker) fetch(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.url, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "freeagent-mcp/"+c.current)
	res, err := c.client.Do(req)
	if err != nil {
		return ""
	}
	res.Body.Close()
	m := tagged.FindStringSubmatch(res.Header.Get("Location"))
	if res.StatusCode < 300 || res.StatusCode > 399 || m == nil {
		return ""
	}
	return m[1]
}

// newer reports whether release a is later than release b.
func newer(a, b string) bool {
	x, y := release.FindStringSubmatch(a), release.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		// Longer digit strings than an int holds don't occur in a real version.
		p, _ := strconv.Atoi(x[i])
		q, _ := strconv.Atoi(y[i])
		if p != q {
			return p > q
		}
	}
	return false
}

// howToUpdate picks the instructions for the way this copy was installed, judged by
// where the program is.
func howToUpdate(exe string) string {
	path := strings.ReplaceAll(exe, `\`, "/")
	switch {
	case strings.Contains(path, "/Claude Extensions/"):
		return "To update the Claude Desktop extension, download " + bundleURL + " and open it."
	case strings.Contains(path, "/Cellar/"), strings.Contains(path, "/homebrew/"), strings.Contains(path, "/linuxbrew/"):
		return "To update, run: brew upgrade freeagent-mcp"
	}
	return "How to update: " + guideURL
}
