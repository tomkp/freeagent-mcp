package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func load(t *testing.T, env map[string]string) (*Config, error) {
	t.Helper()
	if _, ok := env["HOME"]; !ok {
		env["HOME"] = t.TempDir()
	}
	return Load(MapEnv(env))
}

func TestDefaults(t *testing.T) {
	cfg, err := load(t, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Transport != "stdio" || cfg.FreeAgent.APIURL != ProductionAPIURL || cfg.FreeAgent.AuthURL != ProductionAPIURL {
		t.Errorf("defaults: %+v", cfg.FreeAgent)
	}
	if cfg.Tools.AllowWrites || cfg.Tools.AllowDeletes || cfg.Tools.AllowEmail {
		t.Error("writes are on by default")
	}
	if cfg.Tools.Toolsets["raw"] || !cfg.Tools.Toolsets["invoices"] || !cfg.Tools.Toolsets["banking"] {
		t.Errorf("toolsets: %v", cfg.Tools.Toolsets)
	}
	if !strings.HasSuffix(cfg.FreeAgent.TokenFile, filepath.Join("freeagent-mcp", "tokens.json")) {
		t.Errorf("token file %s", cfg.FreeAgent.TokenFile)
	}
	if cfg.FreeAgent.RedirectURI != "http://localhost:8976/callback" {
		t.Errorf("redirect %s", cfg.FreeAgent.RedirectURI)
	}
}

func TestSandbox(t *testing.T) {
	cfg, err := load(t, map[string]string{"FREEAGENT_SANDBOX": "true"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FreeAgent.APIURL != SandboxAPIURL || cfg.Tools.APIURL != SandboxAPIURL || !strings.HasSuffix(cfg.FreeAgent.TokenFile, "tokens-sandbox.json") {
		t.Errorf("sandbox: %+v", cfg.FreeAgent)
	}
}

func TestSwitchesNeedWrites(t *testing.T) {
	for _, k := range []string{"FREEAGENT_ALLOW_DELETES", "FREEAGENT_ALLOW_EMAIL"} {
		if _, err := load(t, map[string]string{k: "true"}); err == nil {
			t.Errorf("%s without writes was accepted", k)
		}
	}
	cfg, err := load(t, map[string]string{"FREEAGENT_ALLOW_WRITES": "yes", "FREEAGENT_ALLOW_DELETES": "1", "FREEAGENT_ALLOW_EMAIL": "on"})
	if err != nil || !cfg.Tools.AllowDeletes || !cfg.Tools.AllowEmail {
		t.Fatalf("%v %+v", err, cfg)
	}
	if _, err := load(t, map[string]string{"FREEAGENT_ALLOW_WRITES": "maybe"}); err == nil {
		t.Error("a non-boolean was accepted")
	}
}

func TestToolsets(t *testing.T) {
	cfg, err := load(t, map[string]string{"FREEAGENT_TOOLSETS": "invoices, Banking,raw"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tools.Toolsets) != 3 || !cfg.Tools.Toolsets["banking"] || !cfg.Tools.Toolsets["raw"] {
		t.Errorf("toolsets: %v", cfg.Tools.Toolsets)
	}
	if _, err := load(t, map[string]string{"FREEAGENT_TOOLSETS": "invoices,payroll"}); err == nil {
		t.Error("an unknown toolset was accepted")
	}
}

func TestHTTPNeedsToken(t *testing.T) {
	if _, err := load(t, map[string]string{"MCP_TRANSPORT": "http"}); err == nil {
		t.Error("http without a token was accepted")
	}
	if _, err := load(t, map[string]string{"MCP_TRANSPORT": "http", "MCP_AUTH_TOKEN": "short"}); err == nil {
		t.Error("a short token was accepted")
	}
	if _, err := load(t, map[string]string{"MCP_TRANSPORT": "http", "MCP_ALLOW_UNAUTHENTICATED": "true"}); err == nil {
		t.Error("unauthenticated without allowed hosts was accepted")
	}
	if _, err := load(t, map[string]string{"MCP_TRANSPORT": "http", "MCP_AUTH_TOKEN": strings.Repeat("x", 32)}); err != nil {
		t.Error(err)
	}
}

func TestURLs(t *testing.T) {
	for _, v := range []string{"http://api.freeagent.com/v2", "https://user:pw@api.freeagent.com/v2", "not a url"} {
		if _, err := load(t, map[string]string{"FREEAGENT_API_URL": v}); err == nil {
			t.Errorf("FREEAGENT_API_URL=%s was accepted", v)
		}
	}
	cfg, err := load(t, map[string]string{"FREEAGENT_API_URL": "http://127.0.0.1:9999/v2/"})
	if err != nil || cfg.FreeAgent.APIURL != "http://127.0.0.1:9999/v2" {
		t.Fatalf("%v %v", err, cfg)
	}
}

func TestSecretFiles(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secret")
	if err := os.WriteFile(file, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := load(t, map[string]string{"FREEAGENT_CLIENT_SECRET_FILE": file})
	if err != nil || cfg.FreeAgent.ClientSecret != "s3cret" {
		t.Fatalf("%v %q", err, cfg.FreeAgent.ClientSecret)
	}
	if _, err := load(t, map[string]string{"FREEAGENT_CLIENT_SECRET_FILE": filepath.Join(dir, "missing")}); err == nil {
		t.Error("a missing secret file was accepted")
	}
}

func TestBundlePlaceholdersAreUnset(t *testing.T) {
	cfg, err := load(t, map[string]string{"FREEAGENT_CLIENT_ID": "${user_config.client_id}", "FREEAGENT_TOOLSETS": "${user_config.toolsets}"})
	if err != nil || cfg.FreeAgent.ClientID != "" || !cfg.Tools.Toolsets["invoices"] {
		t.Fatalf("%v %+v", err, cfg)
	}
}

func TestRawAllowedPaths(t *testing.T) {
	cfg, err := load(t, map[string]string{"FREEAGENT_RAW_ALLOWED_PATHS": "/v2/invoices/, /stock_items"})
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"/invoices": true, "/invoices/1": true, "/invoices-x": false, "/stock_items/2": true, "/bills": false} {
		if got := cfg.Tools.RawAllowed(p); got != want {
			t.Errorf("RawAllowed(%s) = %v", p, got)
		}
	}
	if _, err := load(t, map[string]string{"FREEAGENT_RAW_ALLOWED_PATHS": "invoices"}); err == nil {
		t.Error("a relative path was accepted")
	}
}

func TestFilesDirAndAuditLog(t *testing.T) {
	dir := t.TempDir()
	cfg, err := load(t, map[string]string{"FREEAGENT_FILES_DIR": dir, "FREEAGENT_AUDIT_LOG": filepath.Join(dir, "audit.jsonl")})
	if err != nil || cfg.Tools.FilesDir == "" {
		t.Fatalf("%v %+v", err, cfg.Tools)
	}
	if _, err := load(t, map[string]string{"FREEAGENT_FILES_DIR": filepath.Join(dir, "missing")}); err == nil {
		t.Error("a missing files dir was accepted")
	}
	if _, err := load(t, map[string]string{"FREEAGENT_AUDIT_LOG": "relative.jsonl"}); err == nil {
		t.Error("a relative audit log was accepted")
	}
}

func TestConfirm(t *testing.T) {
	for v, want := range map[string]Confirm{
		"":                {Writes: true, Deletes: true, Email: true},
		"all":             {Writes: true, Deletes: true, Email: true},
		"none":            {},
		"deletes, email":  {Deletes: true, Email: true},
		"WRITES":          {Writes: true},
		"delete,emails,,": {Deletes: true, Email: true},
	} {
		cfg, err := load(t, map[string]string{"FREEAGENT_CONFIRM": v})
		if err != nil || cfg.Tools.Confirm != want {
			t.Errorf("%q: %+v %v", v, cfg, err)
		}
	}
	for _, v := range []string{"yes", "none,writes", "writes,sometimes"} {
		if _, err := load(t, map[string]string{"FREEAGENT_CONFIRM": v}); err == nil || !strings.Contains(err.Error(), "FREEAGENT_CONFIRM") {
			t.Errorf("%q: %v", v, err)
		}
	}
	if AllTools().Confirm.Any() {
		t.Error("AllTools asks for confirmation")
	}
}

func TestSavedAppIsUsedWhenTheEnvironmentNamesNone(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".config", "freeagent-mcp", "app.json")
	if err := SaveApp(file, "saved-id", "saved-secret"); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(file); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	cfg, err := Load(MapEnv(map[string]string{"HOME": home}))
	if err != nil {
		t.Fatal(err)
	}
	f := cfg.FreeAgent
	if f.ClientID != "saved-id" || f.ClientSecret != "saved-secret" || !f.AppFromFile || f.AppFile != file {
		t.Errorf("got %q, %q, from file %v, file %s", f.ClientID, f.ClientSecret, f.AppFromFile, f.AppFile)
	}

	// Anything in the environment wins outright, even half a pair.
	cfg, err = Load(MapEnv(map[string]string{"HOME": home, "FREEAGENT_CLIENT_ID": "env-id"}))
	if err != nil {
		t.Fatal(err)
	}
	if f := cfg.FreeAgent; f.ClientID != "env-id" || f.ClientSecret != "" || f.AppFromFile {
		t.Errorf("got %q, %q, from file %v", f.ClientID, f.ClientSecret, f.AppFromFile)
	}

	// The sandbox keeps its own app.
	cfg, err = Load(MapEnv(map[string]string{"HOME": home, "FREEAGENT_SANDBOX": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if f := cfg.FreeAgent; f.ClientID != "" || filepath.Base(f.AppFile) != "app-sandbox.json" {
		t.Errorf("sandbox got %q from %s", f.ClientID, f.AppFile)
	}
}

func TestABrokenSavedAppIsReported(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".config", "freeagent-mcp", "app.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(MapEnv(map[string]string{"HOME": home})); err == nil || !strings.Contains(err.Error(), "setup") {
		t.Errorf("err = %v", err)
	}
}

// A server that logs in another way must still start where the saved app can't be read,
// such as a service account whose home directory isn't a directory.
func TestAnUnreadableSavedAppIsTreatedAsMissing(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(MapEnv(map[string]string{"HOME": notADir, "XDG_CONFIG_HOME": notADir}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FreeAgent.ClientID != "" || cfg.FreeAgent.AppFromFile {
		t.Errorf("app = %q, from file %v", cfg.FreeAgent.ClientID, cfg.FreeAgent.AppFromFile)
	}
}

func TestTheUpdateCheckIsOnUnlessSwitchedOff(t *testing.T) {
	for value, want := range map[string]bool{"": true, "true": true, "false": false} {
		cfg, err := Load(MapEnv(map[string]string{"HOME": t.TempDir(), "FREEAGENT_UPDATE_CHECK": value}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Tools.UpdateCheck != want {
			t.Errorf("FREEAGENT_UPDATE_CHECK=%q: UpdateCheck = %v", value, cfg.Tools.UpdateCheck)
		}
	}
}
