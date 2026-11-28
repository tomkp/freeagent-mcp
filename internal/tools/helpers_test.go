package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
)

type testEnv struct {
	t       *testing.T
	mock    *fatest.Mock
	client  *freeagent.Client
	session *mcp.ClientSession
}

// newEnv starts a mock FreeAgent and an MCP session with the given tool options (all tools by default).
func newEnv(t *testing.T, opts ...config.Tools) *testEnv {
	t.Helper()
	m := fatest.New()
	t.Cleanup(m.Server.Close)
	cfg := m.Config(filepath.Join(t.TempDir(), "tokens.json"))
	cfg.AccessToken = fatest.AccessToken
	client, err := freeagent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	o := config.AllTools()
	o.Toolsets["raw"] = true
	if len(opts) > 0 {
		o = opts[0]
	}
	o.APIURL = m.URL()
	return &testEnv{t: t, mock: m, client: client, session: connect(t, client, o)}
}

func connect(t *testing.T, client *freeagent.Client, o config.Tools) *mcp.ClientSession {
	return connectWith(t, client, o, nil, "")
}

// connectWith connects a client with the given options, such as an elicitation handler, on
// this protocol version ("" for the latest).
func connectWith(t *testing.T, client *freeagent.Client, o config.Tools, copts *mcp.ClientOptions, protocol string) *mcp.ClientSession {
	t.Helper()
	server := NewServer(client, o, nil)
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, copts).Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func (e *testEnv) raw(name string, args map[string]any) *mcp.CallToolResult {
	e.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := e.session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		e.t.Fatalf("%s: %v", name, err)
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}

// call calls a tool that must succeed and decodes its JSON result.
func (e *testEnv) call(name string, args map[string]any) map[string]any {
	e.t.Helper()
	res := e.raw(name, args)
	if res.IsError {
		e.t.Fatalf("%s failed: %s", name, text(res))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text(res)), &out); err != nil {
		e.t.Fatalf("%s: result is not a JSON object: %s", name, text(res))
	}
	return out
}

// fail calls a tool that must fail and returns its error text.
func (e *testEnv) fail(name string, args map[string]any) string {
	e.t.Helper()
	res := e.raw(name, args)
	if !res.IsError {
		e.t.Fatalf("%s succeeded: %s", name, text(res))
	}
	return text(res)
}

func toolNames(t *testing.T, s *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	res, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		out[tool.Name] = tool
	}
	return out
}

func body(t *testing.T, r *fatest.Request, key string) map[string]any {
	t.Helper()
	if r == nil {
		t.Fatal("no request")
	}
	b, _ := r.Body.(map[string]any)
	inner, _ := b[key].(map[string]any)
	if inner == nil {
		t.Fatalf("request body has no %q: %v", key, r.Body)
	}
	return inner
}

// The files that hold credentials can't be read or written through FREEAGENT_FILES_DIR,
// even when that directory is the one they live in.
func TestCredentialFilesAreRefused(t *testing.T) {
	m := fatest.New()
	t.Cleanup(m.Server.Close)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.Config(filepath.Join(dir, "tokens.json"))
	cfg.AppFile = filepath.Join(dir, "app.json")
	for _, file := range []string{cfg.TokenFile, cfg.AppFile, filepath.Join(dir, "receipt.txt")} {
		if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	client, err := freeagent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := &Context{Client: client, Tools: config.Tools{FilesDir: dir}}
	for _, name := range []string{"tokens.json", "app.json", "app.json.tmp"} {
		if _, err := c.filesPath(name); err == nil || !strings.Contains(err.Error(), "holds credentials") {
			t.Errorf("filesPath(%s) = %v", name, err)
		}
	}
	// Reached by another name, the file itself is still recognised.
	link := filepath.Join(dir, "notes.json")
	if err := os.Link(cfg.AppFile, link); err != nil {
		t.Skip("no hard links here:", err)
	}
	if _, err := c.readLocalFile("notes.json"); err == nil || !strings.Contains(err.Error(), "holds credentials") {
		t.Errorf("reading the app file through a link = %v", err)
	}
	if _, err := c.readLocalFile("receipt.txt"); err != nil {
		t.Errorf("an ordinary file was refused: %v", err)
	}
}
