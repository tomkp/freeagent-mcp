package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/freeagent/fatest"
	"github.com/tomkp/freeagent-mcp/internal/tools"
)

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// Over stateless HTTP the server can't call the client, so only clients that send the
// answer with the call again (protocol 2026-07-28) can confirm; with older ones nothing changes.
func TestConfirmOverHTTP(t *testing.T) {
	for protocol, wantSent := range map[string]int{"": 1, "2025-11-25": 0} {
		m := fatest.New()
		t.Cleanup(m.Server.Close)
		cfg := m.Config(filepath.Join(t.TempDir(), "tokens.json"))
		cfg.AccessToken = fatest.AccessToken
		client, err := freeagent.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		o := config.AllTools()
		o.APIURL = m.URL()
		o.Confirm = config.Confirm{Writes: true, Deletes: true, Email: true}
		const token = "0123456789abcdef0123"
		srv := httptest.NewServer(Handler(config.HTTP{AuthToken: token}, tools.NewServer(client, o, nil)))
		t.Cleanup(srv.Close)

		asked := 0
		c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
			ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				asked++
				return &mcp.ElicitResult{Action: "accept"}, nil
			},
		})
		ctx := context.Background()
		session, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{token}}}, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
		if err != nil {
			t.Fatal(err)
		}
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "freeagent_create_contact", Arguments: map[string]any{"organisation_name": "Example Ltd"}})
		sent := m.Count("POST", "/contacts")
		if sent != wantSent || (wantSent == 1 && (err != nil || res.IsError || asked != 1)) {
			t.Errorf("protocol %q: sent %d, asked %d, %v %+v", protocol, sent, asked, err, res)
		}
		session.Close()
	}
}
