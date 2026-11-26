package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
	"github.com/tomkp/freeagent-mcp/internal/tools"
)

// TestHarnessRunsAgainstMock runs every check against the mock API, which answers reads
// with empty objects and echoes writes, to make sure the harness itself doesn't crash.
func TestHarnessRunsAgainstMock(t *testing.T) {
	m := fatest.New()
	defer m.Server.Close()
	m.On("GET", ".*", fatest.JSON(map[string]any{}))
	cfg := m.Config(filepath.Join(t.TempDir(), "tokens.json"))
	cfg.AccessToken = fatest.AccessToken
	client, err := freeagent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts := config.AllTools()
	opts.AllowEmail = false
	opts.APIURL = m.URL()
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := tools.NewServer(client, opts, nil).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	r := &runner{ctx: ctx, session: session}
	f := readChecks(r)
	f.bankAccountID = int64(1)
	writeChecks(r, f, true)
	if r.pass == 0 {
		t.Fatal("nothing passed")
	}
	t.Logf("%d passed, %d failed, %d skipped against the mock", r.pass, r.fail, r.skip)
}
