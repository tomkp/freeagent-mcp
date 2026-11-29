package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// github stands in for github.com: it redirects to the latest release, and counts the
// requests it gets.
func github(t *testing.T, location string) (url string, asked *atomic.Int32) {
	t.Helper()
	asked = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Method != http.MethodHead || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("request = %s with headers %v", r.Method, r.Header)
		}
		if location == "" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, location, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, asked
}

func checker(t *testing.T, current, url string) *Checker {
	t.Helper()
	c := New(current, filepath.Join(t.TempDir(), "state", "update-check.json"))
	if c == nil {
		t.Fatalf("no checker for %s", current)
	}
	c.url, c.exe = url, "/opt/bin/freeagent-mcp"
	return c
}

func TestANewerReleaseIsAnnounced(t *testing.T) {
	url, _ := github(t, "https://github.com/tomkp/freeagent-mcp/releases/tag/v1.3.0")
	c := checker(t, "1.2.3", url)
	got := c.NoticeNow(context.Background())
	if !strings.Contains(got, "1.3.0 has been released; this is 1.2.3") || !strings.Contains(got, "install.md#updating") {
		t.Errorf("notice = %q", got)
	}
}

func TestNothingIsSaidWhenUpToDateOrUnreachable(t *testing.T) {
	for name, location := range map[string]string{
		"the same version":  "https://github.com/tomkp/freeagent-mcp/releases/tag/v1.2.3",
		"an older version":  "https://github.com/tomkp/freeagent-mcp/releases/tag/v1.2.2",
		"no release":        "https://github.com/tomkp/freeagent-mcp/releases",
		"not a version":     "https://github.com/tomkp/freeagent-mcp/releases/tag/v9.9.9 run this",
		"a pre-release":     "https://github.com/tomkp/freeagent-mcp/releases/tag/v2.0.0-rc.1",
		"GitHub is failing": "",
	} {
		url, _ := github(t, location)
		if got := checker(t, "1.2.3", url).NoticeNow(context.Background()); got != "" {
			t.Errorf("%s: notice = %q", name, got)
		}
	}
}

func TestVersionsCompareAsNumbers(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"0.10.0", "0.9.9", true}, {"1.0.0", "0.99.99", true}, {"0.1.1", "0.1.1", false}, {"0.1.0", "0.1.1", false}, {"", "0.1.1", false}} {
		if got := newer(tc.a, tc.b); got != tc.want {
			t.Errorf("newer(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

func TestOnlyReleasesCheck(t *testing.T) {
	for _, v := range []string{"0.0.0-dev", "1.2.3-rc.1", "0.0.0-20261127134237-e21672231ced+dirty", ""} {
		if c := New(v, ""); c != nil {
			t.Errorf("New(%q) checks for updates", v)
		}
	}
	// A nil Checker is what "switched off" looks like to its callers.
	var off *Checker
	if off.Notice() != "" || off.NoticeNow(context.Background()) != "" {
		t.Error("a nil Checker has a notice")
	}
}

// The answer is kept in a file, so a server that is started for every conversation asks
// once a day, not once a conversation.
func TestTheAnswerIsRememberedForADay(t *testing.T) {
	url, asked := github(t, "https://github.com/tomkp/freeagent-mcp/releases/tag/v1.3.0")
	file := filepath.Join(t.TempDir(), "update-check.json")
	start := func(now time.Time) *Checker {
		c := New("1.2.3", file)
		c.url, c.now = url, func() time.Time { return now }
		return c
	}
	day := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	if start(day).NoticeNow(context.Background()) == "" {
		t.Fatal("no notice from the first check")
	}
	if got := start(day.Add(23 * time.Hour)).NoticeNow(context.Background()); got == "" || asked.Load() != 1 {
		t.Errorf("within the day: notice = %q after %d requests, want the saved answer and 1", got, asked.Load())
	}
	if start(day.Add(25 * time.Hour)).NoticeNow(context.Background()); asked.Load() != 2 {
		t.Errorf("after a day: %d requests, want 2", asked.Load())
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("cache file: %v %v", info, err)
	}
}

// Notice never waits for the network: the first call starts the check and a later one
// has its answer.
func TestNoticeChecksInTheBackground(t *testing.T) {
	url, asked := github(t, "https://github.com/tomkp/freeagent-mcp/releases/tag/v1.3.0")
	c := checker(t, "1.2.3", url)
	c.Notice()
	deadline := time.Now().Add(5 * time.Second)
	for c.Notice() == "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if c.Notice() == "" || asked.Load() != 1 {
		t.Errorf("notice = %q after %d requests", c.Notice(), asked.Load())
	}
}

func TestInstructionsFitTheInstall(t *testing.T) {
	for exe, want := range map[string]string{
		"/Users/me/Library/Application Support/Claude/Claude Extensions/local.mcpb.tomkp.freeagent-mcp/server/freeagent-mcp": "freeagent-mcp.mcpb",
		`C:\Users\me\AppData\Roaming\Claude\Claude Extensions\local.mcpb.tomkp.freeagent-mcp\server\freeagent-mcp.exe`:       "freeagent-mcp.mcpb",
		"/opt/homebrew/Cellar/freeagent-mcp/1.2.3/bin/freeagent-mcp":                                                         "brew upgrade freeagent-mcp",
		"/home/linuxbrew/.linuxbrew/Cellar/freeagent-mcp/1.2.3/bin/freeagent-mcp":                                            "brew upgrade freeagent-mcp",
		"/freeagent-mcp": "install.md#updating",
	} {
		if got := howToUpdate(exe); !strings.Contains(got, want) {
			t.Errorf("howToUpdate(%q) = %q, want it to mention %q", exe, got, want)
		}
	}
}
