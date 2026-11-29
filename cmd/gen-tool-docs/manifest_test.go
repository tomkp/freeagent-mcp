package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/tools"
)

func TestManifest(t *testing.T) {
	all := []*mcp.Tool{{Name: "freeagent_list_invoices", Title: "Sales invoices"}, {Name: "freeagent_api_request", Title: "Any endpoint"}}
	registered := map[string]tools.Info{"freeagent_list_invoices": {Toolset: "invoices"}, "freeagent_api_request": {Toolset: "raw"}}
	var m struct {
		Version string
		Server  struct {
			McpConfig struct {
				Env map[string]string
			} `json:"mcp_config"`
		}
		UserConfig map[string]any `json:"user_config"`
		Tools      []struct{ Name, Description string }
	}
	if err := json.Unmarshal(manifest("1.2.3", all, registered), &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "1.2.3" {
		t.Errorf("version = %q", m.Version)
	}
	// The opt-in raw toolset is not advertised.
	if len(m.Tools) != 1 || m.Tools[0].Name != "freeagent_list_invoices" || m.Tools[0].Description == "" {
		t.Errorf("tools = %+v", m.Tools)
	}
	// Every setting the server is started with is one the user is asked for.
	setting := regexp.MustCompile(`^\$\{user_config\.(\w+)\}$`)
	for name, value := range m.Server.McpConfig.Env {
		match := setting.FindStringSubmatch(value)
		if match == nil {
			t.Errorf("%s = %q, want a user_config setting", name, value)
		} else if _, ok := m.UserConfig[match[1]]; !ok {
			t.Errorf("%s uses %s, which user_config doesn't define", name, match[1])
		}
	}
	if len(m.UserConfig) != len(m.Server.McpConfig.Env) {
		t.Errorf("%d settings but %d are passed to the server", len(m.UserConfig), len(m.Server.McpConfig.Env))
	}
}

func TestManifestIconExists(t *testing.T) {
	var m struct{ Icon string }
	if err := json.Unmarshal(manifest("1.2.3", nil, nil), &m); err != nil {
		t.Fatal(err)
	}
	// `make bundle` copies it from packaging/ to the root of the bundle. The image build
	// runs the tests with only the Go source, where there is nothing to check.
	if _, err := os.Stat("../../packaging"); err != nil {
		t.Skip("no packaging directory here")
	}
	if _, err := os.Stat("../../packaging/" + m.Icon); err != nil {
		t.Error(err)
	}
}

func TestServerJSON(t *testing.T) {
	var m struct {
		Name, Description, Version string
		Packages                   []struct {
			Identifier, FileSha256 string
			EnvironmentVariables   []struct{ Name string }
		}
	}
	sum := strings.Repeat("ab", 32)
	if err := json.Unmarshal(serverJSON("1.2.3", sum), &m); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(m.Description)); n > 100 {
		t.Errorf("the description is %d characters; the registry allows 100", n)
	}
	if len(m.Packages) != 1 {
		t.Fatalf("packages = %+v", m.Packages)
	}
	p := m.Packages[0]
	if p.Identifier != "https://github.com/tomkp/freeagent-mcp/releases/download/v1.2.3/freeagent-mcp.mcpb" || p.FileSha256 != sum {
		t.Errorf("package = %+v", p)
	}
	// The registry lists the same settings the bundle asks for.
	var bundle struct {
		Server struct {
			McpConfig struct{ Env map[string]string } `json:"mcp_config"`
		}
	}
	if err := json.Unmarshal(manifest("1.2.3", nil, nil), &bundle); err != nil {
		t.Fatal(err)
	}
	for _, v := range p.EnvironmentVariables {
		if _, ok := bundle.Server.McpConfig.Env[v.Name]; !ok {
			t.Errorf("%s is listed in the registry but the bundle doesn't set it", v.Name)
		}
	}
	if len(p.EnvironmentVariables) != len(bundle.Server.McpConfig.Env) {
		t.Errorf("%d variables listed, %d set by the bundle", len(p.EnvironmentVariables), len(bundle.Server.McpConfig.Env))
	}
}

// The bundle and the registry name the redirect URI the user must add to their app, so
// it has to be the one the server uses.
func TestRedirectURIMatchesTheDefault(t *testing.T) {
	cfg, err := config.Load(config.MapEnv(map[string]string{"HOME": t.TempDir()}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FreeAgent.RedirectURI != redirectURI {
		t.Errorf("redirectURI = %q, but the server's default is %q", redirectURI, cfg.FreeAgent.RedirectURI)
	}
}

// Every toolset the bundle's settings mention exists, and none but the opt-in ones is left out.
func TestManifestNamesEveryToolset(t *testing.T) {
	var m struct {
		UserConfig map[string]struct{ Description string } `json:"user_config"`
	}
	if err := json.Unmarshal(manifest("1.2.3", nil, nil), &m); err != nil {
		t.Fatal(err)
	}
	for _, ts := range config.Toolsets {
		if named := strings.Contains(m.UserConfig["toolsets"].Description, " "+ts); named == config.OptInToolsets[ts] {
			t.Errorf("toolset %s: named in the bundle's settings = %v", ts, named)
		}
	}
}

// Claude Desktop shows the settings in the order the manifest writes them, so what it
// needs comes first and each switch follows the one it depends on.
func TestManifestKeepsTheSettingsInOrder(t *testing.T) {
	m := string(manifest("1.2.3", nil, nil))
	last := -1
	for _, name := range []string{"client_id", "client_secret", "sandbox", "allow_writes", "allow_deletes", "allow_email", "toolsets", "files_dir"} {
		at := strings.Index(m, `"`+name+`": {`)
		if at < 0 {
			t.Fatalf("no setting %s", name)
		}
		if at < last {
			t.Errorf("%s is written before the setting it should follow", name)
		}
		last = at
	}
}
