package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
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
