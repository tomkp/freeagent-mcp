package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
)

// output is what setup printed, safe to read while setup is still writing.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// setupTest points setup at a mock FreeAgent and an empty home directory, and records
// what it would have run.
type setupTest struct {
	t       *testing.T
	ui      setupUI
	out     *output
	mock    *fatest.Mock
	lines   chan string
	appFile string
	tokens  string
	ran     [][]string
}

// newSetupTest starts with nothing configured. registered says whether Claude Code
// already has the server.
func newSetupTest(t *testing.T, claudeInstalled, registered bool) *setupTest {
	t.Helper()
	mock := fatest.New()
	t.Cleanup(mock.Server.Close)
	mock.On("GET", "/users/me", fatest.JSON(map[string]any{"user": map[string]any{"first_name": "Test", "last_name": "User", "email": "me@example.com"}}))
	home := t.TempDir()
	for name, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": "", "FREEAGENT_API_URL": mock.URL(), "FREEAGENT_AUTH_URL": "",
		"FREEAGENT_CLIENT_ID": "", "FREEAGENT_CLIENT_SECRET": "", "FREEAGENT_CLIENT_ID_FILE": "", "FREEAGENT_CLIENT_SECRET_FILE": "",
		"FREEAGENT_SANDBOX": "", "FREEAGENT_TOKEN_FILE": "", "FREEAGENT_ACCESS_TOKEN": "", "FREEAGENT_REFRESH_TOKEN": "",
		"FREEAGENT_REDIRECT_URI": "", "FREEAGENT_TOOLSETS": "", "FREEAGENT_TIMEOUT_MS": "", "FREEAGENT_FILES_DIR": "",
		"FREEAGENT_ALLOW_WRITES": "", "FREEAGENT_ALLOW_DELETES": "", "FREEAGENT_ALLOW_EMAIL": "", "FREEAGENT_AUDIT_LOG": "", "FREEAGENT_CONFIRM": "",
		// Any free port, so a test never competes for the real login port.
		"FREEAGENT_LOGIN_LISTEN": "127.0.0.1:0",
	} {
		t.Setenv(name, value)
	}
	dir := filepath.Join(home, ".config", "freeagent-mcp")
	st := &setupTest{t: t, out: &output{}, mock: mock, lines: make(chan string), appFile: filepath.Join(dir, "app.json"), tokens: filepath.Join(dir, "tokens.json")}
	st.ui = setupUI{
		lines: st.lines,
		out:   st.out,
		hide:  func() func() { return nil },
		lookPath: func(string) (string, error) {
			if !claudeInstalled {
				return "", errors.New("not found")
			}
			return "/bin/claude", nil
		},
		run: func(name string, args ...string) (string, error) {
			st.ran = append(st.ran, append([]string{name}, args...))
			if args[1] == "get" && !registered {
				return "", errors.New("no such server")
			}
			return "", nil
		},
		exe: "/opt/bin/freeagent-mcp",
	}
	return st
}

var stateInURL = regexp.MustCompile(`approve_app\?\S*state=([\w-]+)`)

// approve waits for setup to print the login link, then pastes the URL the browser
// would have been sent to after the user clicked Approve.
func (st *setupTest) approve() string {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m := stateInURL.FindStringSubmatch(st.out.String()); m != nil {
			return "http://localhost:8976/callback?code=" + st.mock.IssueCode() + "&state=" + m[1]
		}
		time.Sleep(5 * time.Millisecond)
	}
	st.t.Error("setup never printed a login link")
	return ""
}

// typeIn answers setup's prompts in order; "<approve>" stands for the pasted redirect.
// Input then ends, as it does when the terminal is closed.
func (st *setupTest) typeIn(answers ...string) {
	go func() {
		defer close(st.lines)
		for _, a := range answers {
			if a == "<approve>" {
				a = st.approve()
			}
			st.lines <- a
		}
	}()
}

func (st *setupTest) added() bool {
	for _, cmd := range st.ran {
		if cmd[2] == "add" {
			return true
		}
	}
	return false
}

func TestSetupLogsInSavesTheAppAndRegisters(t *testing.T) {
	st := newSetupTest(t, true, false)
	st.typeIn("  "+fatest.ClientID+" ", fatest.ClientSecret, "<approve>", "")
	if err := runSetup(st.ui); err != nil {
		t.Fatalf("%v\n%s", err, st.out)
	}
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	if f := cfg.FreeAgent; f.ClientID != fatest.ClientID || f.ClientSecret != fatest.ClientSecret || !f.AppFromFile {
		t.Errorf("saved app = %q, %q, from file %v", f.ClientID, f.ClientSecret, f.AppFromFile)
	}
	if info, _ := os.Stat(st.appFile); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("app file mode = %v, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(st.tokens); err != nil {
		t.Errorf("no tokens were saved: %v", err)
	}
	want := "/bin/claude mcp add --scope user freeagent -- /opt/bin/freeagent-mcp"
	if got := strings.Join(st.ran[len(st.ran)-1], " "); got != want {
		t.Errorf("ran %q, want %q", got, want)
	}
	out := st.out.String()
	if strings.Contains(out, fatest.ClientSecret) {
		t.Error("the output contains the secret")
	}
	if !strings.Contains(out, "Logged in to FreeAgent as Test User") {
		t.Errorf("output:\n%s", out)
	}
}

func TestSetupSavesNothingWhenTheSecretIsWrong(t *testing.T) {
	st := newSetupTest(t, true, false)
	st.typeIn(fatest.ClientID, "wrong-secret", "<approve>", "")
	err := runSetup(st.ui)
	if err == nil || !strings.Contains(err.Error(), "weren't saved") {
		t.Fatalf("err = %v", err)
	}
	for _, file := range []string{st.appFile, st.tokens} {
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was written", file)
		}
	}
	if len(st.ran) != 0 {
		t.Errorf("ran %v", st.ran)
	}
}

func TestSetupKeepsAWorkingLogin(t *testing.T) {
	st := newSetupTest(t, false, false)
	t.Setenv("FREEAGENT_ACCESS_TOKEN", fatest.AccessToken)
	if err := config.SaveApp(st.appFile, fatest.ClientID, fatest.ClientSecret); err != nil {
		t.Fatal(err)
	}
	st.typeIn()
	if err := runSetup(st.ui); err != nil {
		t.Fatal(err)
	}
	out := st.out.String()
	if !strings.Contains(out, "Already logged in to FreeAgent as Test User") || strings.Contains(out, "OAuth identifier") {
		t.Errorf("output:\n%s", out)
	}
	if !strings.Contains(out, "claude mcp add --scope user freeagent -- /opt/bin/freeagent-mcp") {
		t.Errorf("no command to add it later in:\n%s", out)
	}
}

// A login made with variables this shell no longer has works until its access token
// expires. Setup must not call that done: the server it registers couldn't renew it.
func TestSetupAsksForTheAppWhenALoginHasNone(t *testing.T) {
	st := newSetupTest(t, true, false)
	t.Setenv("FREEAGENT_ACCESS_TOKEN", fatest.AccessToken)
	st.typeIn(fatest.ClientID, fatest.ClientSecret, "<approve>", "")
	if err := runSetup(st.ui); err != nil {
		t.Fatalf("%v\n%s", err, st.out)
	}
	if out := st.out.String(); strings.Contains(out, "Already logged in") {
		t.Errorf("output:\n%s", out)
	}
	if _, err := os.Stat(st.appFile); err != nil {
		t.Errorf("the app wasn't saved: %v", err)
	}
	if !st.added() {
		t.Errorf("not added to Claude Code: %v", st.ran)
	}
}

func TestSetupUsesTheAppFromTheEnvironmentWithoutSavingIt(t *testing.T) {
	st := newSetupTest(t, true, false)
	t.Setenv("FREEAGENT_CLIENT_ID", fatest.ClientID)
	t.Setenv("FREEAGENT_CLIENT_SECRET", fatest.ClientSecret)
	st.typeIn("<approve>", "n")
	if err := runSetup(st.ui); err != nil {
		t.Fatalf("%v\n%s", err, st.out)
	}
	if _, err := os.Stat(st.appFile); !errors.Is(err, os.ErrNotExist) {
		t.Error("the app from the environment was saved to a file")
	}
	if st.added() {
		t.Errorf("added to Claude Code after the answer n: %v", st.ran)
	}
	if out := st.out.String(); !strings.Contains(out, "a client won't have unless you give it the same variables") {
		t.Errorf("output:\n%s", out)
	}
}

func TestSetupLeavesAnExistingRegistrationAlone(t *testing.T) {
	st := newSetupTest(t, true, true)
	st.typeIn(fatest.ClientID, fatest.ClientSecret, "<approve>")
	if err := runSetup(st.ui); err != nil {
		t.Fatalf("%v\n%s", err, st.out)
	}
	if st.added() {
		t.Errorf("ran %v", st.ran)
	}
}

func TestSetupDoesNotRegisterWithoutAnAnswer(t *testing.T) {
	st := newSetupTest(t, true, false)
	st.typeIn(fatest.ClientID, fatest.ClientSecret, "<approve>")
	if err := runSetup(st.ui); err != nil {
		t.Fatalf("%v\n%s", err, st.out)
	}
	if st.added() {
		t.Errorf("added without being asked: %v", st.ran)
	}
}

func TestSetupRegistersTheSandbox(t *testing.T) {
	st := newSetupTest(t, true, false)
	t.Setenv("FREEAGENT_SANDBOX", "true")
	st.typeIn(fatest.ClientID, fatest.ClientSecret, "<approve>", "y")
	if err := runSetup(st.ui); err != nil {
		t.Fatalf("%v\n%s", err, st.out)
	}
	want := "/bin/claude mcp add --scope user freeagent -e FREEAGENT_SANDBOX=true -- /opt/bin/freeagent-mcp"
	if got := strings.Join(st.ran[len(st.ran)-1], " "); got != want {
		t.Errorf("ran %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(st.appFile), "app-sandbox.json")); err != nil {
		t.Error(err)
	}
}

func TestSetupNeedsBothHalvesOfTheApp(t *testing.T) {
	st := newSetupTest(t, true, false)
	t.Setenv("FREEAGENT_CLIENT_ID", fatest.ClientID)
	st.typeIn()
	if err := runSetup(st.ui); err == nil || !strings.Contains(err.Error(), "only one of") {
		t.Errorf("err = %v", err)
	}
}
