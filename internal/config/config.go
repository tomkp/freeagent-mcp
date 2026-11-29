// Package config reads freeagent-mcp's settings from environment variables.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Toolsets are groups of tools that can be switched on and off with FREEAGENT_TOOLSETS.
var Toolsets = []string{"account", "reference", "contacts", "invoices", "estimates", "bills", "expenses", "banking", "projects", "accounting", "raw"}

// OptInToolsets are left out of "all" (and so of the default) and must be listed by name. The
// raw API tool reaches endpoints the curated tools gate more finely, so it is never enabled
// without being asked for.
var OptInToolsets = map[string]bool{"raw": true}

// Production and sandbox API roots. OAuth lives under the same root
// (/approve_app and /token_endpoint).
const (
	ProductionAPIURL = "https://api.freeagent.com/v2"
	SandboxAPIURL    = "https://api.sandbox.freeagent.com/v2"
)

// FreeAgent holds the API and OAuth settings.
type FreeAgent struct {
	// APIURL is the base URL of the API, e.g. https://api.freeagent.com/v2.
	APIURL string
	// AuthURL is the base URL of the OAuth endpoints (/approve_app and /token_endpoint),
	// normally the same as APIURL.
	AuthURL      string
	Sandbox      bool
	ClientID     string // the OAuth identifier from the FreeAgent developer dashboard
	ClientSecret string // the OAuth secret; FreeAgent requires it for every token request
	// AppFile is where `freeagent-mcp setup` saves the OAuth identifier and secret. It is
	// read when neither is set in the environment.
	AppFile string
	// AppFromFile is true when ClientID and ClientSecret came from AppFile.
	AppFromFile bool
	RedirectURI string // must be one of the app's redirect URIs in the developer dashboard
	// LoginListen is the address that catches the browser's redirect after a login
	// (FREEAGENT_LOGIN_LISTEN). Empty means the redirect URI's port on loopback.
	LoginListen  string
	TokenFile    string // where tokens are saved; refresh tokens rotate, so they must persist
	RefreshToken string // seed refresh token, used when the token file hasn't seen it
	AccessToken  string // a fixed access token, used until it's rejected
	Timeout      time.Duration
	// UserAgent is sent with every request; FreeAgent requires one.
	UserAgent string
}

// Tools controls which tools are registered.
type Tools struct {
	AllowWrites  bool
	AllowDeletes bool // requires AllowWrites
	AllowEmail   bool // requires AllowWrites
	Toolsets     map[string]bool
	// FilesDir is the only directory that attachment file_path and download save_to may use
	// (absolute, symlinks resolved). Empty disables both.
	FilesDir string
	// AuditLog is where calls of tools that change things are logged (FREEAGENT_AUDIT_LOG):
	// a file path, AuditLogStderr, or "" for no log.
	AuditLog string
	// RawAllow limits the raw API tool to these path prefixes (FREEAGENT_RAW_ALLOWED_PATHS): canonical,
	// lower-case paths such as /invoices, matched whole segment by segment. Empty allows any path.
	RawAllow []string
	// RawReadOnly keeps the raw API tool to reading even when writes are on (FREEAGENT_RAW_READ_ONLY).
	RawReadOnly bool
	// UpdateCheck lets the server ask GitHub, once a day, whether a newer release exists
	// (FREEAGENT_UPDATE_CHECK). Load turns it on by default.
	UpdateCheck bool
	// UpdateNotice, when set, returns the sentence that says a newer release exists, or "".
	UpdateNotice func() string
	// APIURL is the API root, used to turn record IDs into the URLs FreeAgent uses as references.
	APIURL string
	// Confirm is which kinds of change wait for the user's go-ahead in the MCP client
	// (FREEAGENT_CONFIRM). Load turns all of them on by default; AllTools leaves them off.
	Confirm Confirm
}

// Confirm says which kinds of change need the user's go-ahead, by the gate of the tool
// making them (the raw API tool goes by its method and path).
type Confirm struct {
	Writes  bool // creating and changing records
	Deletes bool // deleting records
	Email   bool // emailing customers
}

// Any reports whether any kind of change needs the user's go-ahead.
func (c Confirm) Any() bool { return c.Writes || c.Deletes || c.Email }

// confirmValue parses FREEAGENT_CONFIRM: all (the default), none, or a comma-separated
// list of writes, deletes and email.
func confirmValue(v string) (Confirm, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "", "all":
		return Confirm{Writes: true, Deletes: true, Email: true}, nil
	case "none":
		return Confirm{}, nil
	}
	var c Confirm
	for _, kind := range strings.Split(v, ",") {
		switch strings.TrimSpace(kind) {
		case "writes", "write":
			c.Writes = true
		case "deletes", "delete":
			c.Deletes = true
		case "email", "emails":
			c.Email = true
		case "":
		default:
			return Confirm{}, fmt.Errorf("FREEAGENT_CONFIRM must be all, none, or a comma-separated list of writes, deletes and email, got %q", v)
		}
	}
	return c, nil
}

// AuditLogStderr is the FREEAGENT_AUDIT_LOG value that writes the audit log to standard error.
const AuditLogStderr = "stderr"

// AllTools enables every tool, for documentation and tests.
func AllTools() Tools {
	t := Tools{AllowWrites: true, AllowDeletes: true, AllowEmail: true, Toolsets: map[string]bool{}, APIURL: ProductionAPIURL}
	for _, ts := range Toolsets {
		t.Toolsets[ts] = true
	}
	return t
}

// MinAuthTokenLength is the shortest MCP_AUTH_TOKEN accepted.
const MinAuthTokenLength = 16

// HTTP holds the Streamable HTTP transport settings.
type HTTP struct {
	Host                 string
	Port                 int
	AuthToken            string
	AllowUnauthenticated bool
	// AllowedHosts are host or host:port entries checked against the Host and Origin headers.
	AllowedHosts []string
}

// Config is the whole configuration.
type Config struct {
	FreeAgent FreeAgent
	Tools     Tools
	Transport string // "stdio" or "http"
	HTTP      HTTP
}

// Env looks up a variable; os.LookupEnv in production, a map in tests.
type Env func(string) (string, bool)

// MapEnv adapts a map for tests.
func MapEnv(m map[string]string) Env {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// placeholder matches a ${user_config.<key>} reference that an MCP Bundle host such as
// Claude Desktop passed through unchanged because the user left an optional setting empty.
// It means "not set", not a value.
var placeholder = regexp.MustCompile(`^\$\{user_config\.[^}]*\}$`)

// lookup returns a trimmed variable, or "" when it is unset, blank or an unfilled bundle placeholder.
func lookup(env Env, name string) string {
	v, _ := env(name)
	v = strings.TrimSpace(v)
	if placeholder.MatchString(v) {
		return ""
	}
	return v
}

// read returns a trimmed variable (empty when unset, blank or an unfilled bundle
// placeholder), honouring the <NAME>_FILE convention for Docker secrets.
func read(env Env, name string) (string, error) {
	if file := lookup(env, name+"_FILE"); file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("could not read %s_FILE (%s): %w", name, file, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return lookup(env, name), nil
}

func boolValue(name, v string, fallback bool) (bool, error) {
	if v == "" {
		return fallback, nil
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("%s must be true or false, got %q", name, v)
}

func positiveInt(name, v string, fallback int) (int, error) {
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", name, v)
	}
	return n, nil
}

// checkURL validates a configured URL. Credentials in it are refused (they would be sent
// with every request and show up in logs). With cloud set, plain http:// is only accepted
// for loopback hosts, such as a local mock: the FreeAgent API and token endpoint carry bearer
// tokens and the client secret, which must not cross a network in cleartext.
func checkURL(name, v string, cloud bool) (string, error) {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%s is not a valid URL: %s", name, v)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s must not contain a user name or password", name)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && (!cloud || isLoopback(u.Hostname())):
	case cloud:
		return "", fmt.Errorf("%s must use https:// (http:// is only allowed for localhost), got %s", name, v)
	default:
		return "", fmt.Errorf("%s must use https:// (or http://), got %s", name, v)
	}
	return strings.TrimRight(v, "/"), nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// configDir is where the token file and the saved app credentials live by default.
func configDir(env Env) string {
	if dir, ok := env("XDG_CONFIG_HOME"); ok && dir != "" {
		return filepath.Join(dir, "freeagent-mcp")
	}
	home, _ := env("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".config", "freeagent-mcp")
}

func defaultTokenFile(env Env, sandbox bool) string {
	if sandbox {
		return filepath.Join(configDir(env), "tokens-sandbox.json")
	}
	return filepath.Join(configDir(env), "tokens.json")
}

// DefaultAppFile is where the OAuth identifier and secret are kept when they aren't in
// the environment. The sandbox has its own file, since its apps are separate.
func DefaultAppFile(env Env, sandbox bool) string {
	if sandbox {
		return filepath.Join(configDir(env), "app-sandbox.json")
	}
	return filepath.Join(configDir(env), "app.json")
}

// app is the content of AppFile.
type app struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// loadApp reads the saved OAuth identifier and secret. A file that is missing or can't be
// read is not an error: a server that logs in some other way must still start where the
// home directory is unreadable or isn't a directory.
func loadApp(file string) (app, error) {
	var a app
	b, err := os.ReadFile(file)
	if err != nil {
		return a, nil
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return a, fmt.Errorf("the saved FreeAgent app (%s) isn't valid JSON; delete it and run `freeagent-mcp setup` again", file)
	}
	a.ClientID, a.ClientSecret = strings.TrimSpace(a.ClientID), strings.TrimSpace(a.ClientSecret)
	return a, nil
}

// SaveApp writes the OAuth identifier and secret to file, readable only by the user.
func SaveApp(file, clientID, clientSecret string) error {
	b, err := json.MarshalIndent(app{ClientID: clientID, ClientSecret: clientSecret}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(file, append(b, '\n'), 0o600); err != nil {
		return err
	}
	// WriteFile keeps the mode of a file that already existed.
	return os.Chmod(file, 0o600)
}

// Load builds the configuration from the environment.
func Load(env Env) (*Config, error) {
	var firstErr error
	get := func(name string) string {
		v, err := read(env, name)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		return v
	}
	or := func(v, fallback string) string {
		if v == "" {
			return fallback
		}
		return v
	}

	cfg := &Config{Transport: or(get("MCP_TRANSPORT"), "stdio")}
	if cfg.Transport != "stdio" && cfg.Transport != "http" {
		return nil, fmt.Errorf("MCP_TRANSPORT must be stdio or http, got %q", cfg.Transport)
	}

	var err error
	t := &cfg.Tools
	if t.AllowWrites, err = boolValue("FREEAGENT_ALLOW_WRITES", get("FREEAGENT_ALLOW_WRITES"), false); err != nil {
		return nil, err
	}
	if t.AllowDeletes, err = boolValue("FREEAGENT_ALLOW_DELETES", get("FREEAGENT_ALLOW_DELETES"), false); err != nil {
		return nil, err
	}
	if t.AllowEmail, err = boolValue("FREEAGENT_ALLOW_EMAIL", get("FREEAGENT_ALLOW_EMAIL"), false); err != nil {
		return nil, err
	}
	if t.AllowDeletes && !t.AllowWrites {
		return nil, fmt.Errorf("FREEAGENT_ALLOW_DELETES=true also requires FREEAGENT_ALLOW_WRITES=true")
	}
	if t.AllowEmail && !t.AllowWrites {
		return nil, fmt.Errorf("FREEAGENT_ALLOW_EMAIL=true also requires FREEAGENT_ALLOW_WRITES=true")
	}
	t.Toolsets = map[string]bool{}
	for _, name := range strings.Split(or(get("FREEAGENT_TOOLSETS"), "all"), ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		switch {
		case name == "":
		case name == "all":
			for _, ts := range Toolsets {
				if !OptInToolsets[ts] {
					t.Toolsets[ts] = true
				}
			}
		case contains(Toolsets, name):
			t.Toolsets[name] = true
		default:
			return nil, fmt.Errorf("unknown toolset %q in FREEAGENT_TOOLSETS; valid: all (every toolset except raw), %s", name, strings.Join(Toolsets, ", "))
		}
	}

	f := &cfg.FreeAgent
	if f.Sandbox, err = boolValue("FREEAGENT_SANDBOX", get("FREEAGENT_SANDBOX"), false); err != nil {
		return nil, err
	}
	defaultAPI := ProductionAPIURL
	if f.Sandbox {
		defaultAPI = SandboxAPIURL
	}
	if f.APIURL, err = checkURL("FREEAGENT_API_URL", or(get("FREEAGENT_API_URL"), defaultAPI), true); err != nil {
		return nil, err
	}
	if f.AuthURL, err = checkURL("FREEAGENT_AUTH_URL", or(get("FREEAGENT_AUTH_URL"), f.APIURL), true); err != nil {
		return nil, err
	}
	if f.RedirectURI, err = checkURL("FREEAGENT_REDIRECT_URI", or(get("FREEAGENT_REDIRECT_URI"), "http://localhost:8976/callback"), false); err != nil {
		return nil, err
	}
	f.LoginListen = get("FREEAGENT_LOGIN_LISTEN")
	f.ClientID = get("FREEAGENT_CLIENT_ID")
	f.ClientSecret = get("FREEAGENT_CLIENT_SECRET")
	// The environment wins: the saved app is only used when it names neither.
	f.AppFile = DefaultAppFile(env, f.Sandbox)
	if f.ClientID == "" && f.ClientSecret == "" {
		saved, err := loadApp(f.AppFile)
		if err != nil {
			return nil, err
		}
		if saved.ClientID != "" && saved.ClientSecret != "" {
			f.ClientID, f.ClientSecret, f.AppFromFile = saved.ClientID, saved.ClientSecret, true
		}
	}
	f.TokenFile = or(get("FREEAGENT_TOKEN_FILE"), defaultTokenFile(env, f.Sandbox))
	f.RefreshToken = get("FREEAGENT_REFRESH_TOKEN")
	f.AccessToken = get("FREEAGENT_ACCESS_TOKEN")
	ms, err := positiveInt("FREEAGENT_TIMEOUT_MS", get("FREEAGENT_TIMEOUT_MS"), 30000)
	if err != nil {
		return nil, err
	}
	f.Timeout = time.Duration(ms) * time.Millisecond
	t.APIURL = f.APIURL

	h := &cfg.HTTP
	h.Host = or(get("MCP_HTTP_HOST"), "127.0.0.1")
	if h.Port, err = positiveInt("MCP_HTTP_PORT", get("MCP_HTTP_PORT"), 8080); err != nil {
		return nil, err
	}
	h.AuthToken = get("MCP_AUTH_TOKEN")
	for _, host := range strings.Split(get("MCP_ALLOWED_HOSTS"), ",") {
		if host = strings.TrimSpace(host); host != "" {
			h.AllowedHosts = append(h.AllowedHosts, strings.ToLower(host))
		}
	}
	unauth, err := boolValue("MCP_ALLOW_UNAUTHENTICATED", get("MCP_ALLOW_UNAUTHENTICATED"), false)
	if err != nil {
		return nil, err
	}
	// An HTTP server without a token would hand every enabled tool to anyone who can reach the port.
	h.AllowUnauthenticated = unauth
	if cfg.Transport == "http" {
		switch {
		case h.AuthToken == "" && !unauth:
			return nil, errors.New("MCP_AUTH_TOKEN is required for the http transport (generate one with: openssl rand -hex 32); set MCP_ALLOW_UNAUTHENTICATED=true only behind something else that authenticates")
		case h.AuthToken != "" && len(h.AuthToken) < MinAuthTokenLength:
			return nil, fmt.Errorf("MCP_AUTH_TOKEN must be at least %d characters (generate one with: openssl rand -hex 32)", MinAuthTokenLength)
		case h.AuthToken == "" && len(h.AllowedHosts) == 0:
			// Without a token, nothing stops a web page the user visits from reaching the
			// server through DNS rebinding (its own hostname resolving to this address),
			// except checking the Host header against a list.
			return nil, errors.New("MCP_ALLOW_UNAUTHENTICATED=true also requires MCP_ALLOWED_HOSTS (the hostnames clients use), so web pages can't reach the server through DNS rebinding")
		}
	}

	if t.FilesDir, err = filesDir(get("FREEAGENT_FILES_DIR")); err != nil {
		return nil, err
	}
	if t.RawAllow, err = rawAllow(get("FREEAGENT_RAW_ALLOWED_PATHS")); err != nil {
		return nil, err
	}
	if t.RawReadOnly, err = boolValue("FREEAGENT_RAW_READ_ONLY", get("FREEAGENT_RAW_READ_ONLY"), false); err != nil {
		return nil, err
	}
	if t.UpdateCheck, err = boolValue("FREEAGENT_UPDATE_CHECK", get("FREEAGENT_UPDATE_CHECK"), true); err != nil {
		return nil, err
	}
	t.AuditLog = get("FREEAGENT_AUDIT_LOG")
	if err := CheckAuditLog(t.AuditLog); err != nil {
		return nil, err
	}
	if t.Confirm, err = confirmValue(get("FREEAGENT_CONFIRM")); err != nil {
		return nil, err
	}
	return cfg, firstErr
}

var rawPrefixRe = regexp.MustCompile(`^(/[a-z0-9_-]+)+$`)

// rawAllow parses FREEAGENT_RAW_ALLOWED_PATHS: comma-separated API path prefixes such as /invoices or
// /bank_transactions, with or without /v2 and a trailing slash.
func rawAllow(v string) ([]string, error) {
	var out []string
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(p)), "/")
		if p == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(p, "/v2/"); ok {
			p = "/" + rest
		}
		if !rawPrefixRe.MatchString(p) {
			return nil, fmt.Errorf("FREEAGENT_RAW_ALLOWED_PATHS entries must be API paths such as /invoices or /bank_transactions (letters, digits, - and _ between slashes), got %q", p)
		}
		out = append(out, p)
	}
	return out, nil
}

// RawAllowed reports whether the raw API tool may use a canonical, lower-case path under
// FREEAGENT_RAW_ALLOWED_PATHS. A prefix matches whole segments: /invoices allows /invoices/1, not /invoices-x.
func (t Tools) RawAllowed(canon string) bool {
	if len(t.RawAllow) == 0 {
		return true
	}
	for _, p := range t.RawAllow {
		if canon == p || strings.HasPrefix(canon, p+"/") {
			return true
		}
	}
	return false
}

// SecretsDir is where Docker and Kubernetes mount secrets. Tools never read or write files there.
const SecretsDir = "/run/secrets"

// filesDir resolves FREEAGENT_FILES_DIR to an absolute path without symlinks. It must be an
// existing directory, and not /run/secrets or inside it.
func filesDir(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("FREEAGENT_FILES_DIR (%s): %w", dir, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("FREEAGENT_FILES_DIR (%s) must be an existing directory: %w", dir, err)
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", fmt.Errorf("FREEAGENT_FILES_DIR (%s) must be an existing directory", dir)
	}
	if Within(real, SecretsDir) {
		return "", fmt.Errorf("FREEAGENT_FILES_DIR (%s) must not be inside %s", dir, SecretsDir)
	}
	return real, nil
}

// Within reports whether path is dir or inside it. Both must be clean and absolute.
func Within(path, dir string) bool {
	if path == dir {
		return true
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(path, dir)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// AuditLogMode is the permission an audit log file is created with: only the server's
// user can read it, since it records what was changed in the accounts and when.
const AuditLogMode = 0o600

// OpenAuditLog opens an audit log file for appending, creating it if needed.
func OpenAuditLog(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, AuditLogMode)
}

// CheckAuditLog checks that FREEAGENT_AUDIT_LOG can be written, so a mistake is reported
// at startup rather than on the first write.
func CheckAuditLog(path string) error {
	if path == "" || path == AuditLogStderr {
		return nil
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("FREEAGENT_AUDIT_LOG must be an absolute path or stderr, got %q", path)
	}
	if Within(filepath.Clean(path), SecretsDir) {
		return fmt.Errorf("FREEAGENT_AUDIT_LOG must not be inside %s", SecretsDir)
	}
	f, err := OpenAuditLog(path)
	if err != nil {
		return fmt.Errorf("FREEAGENT_AUDIT_LOG: cannot write to %s: %w. Its directory must exist and be writable by the server (in Docker, mount a writable directory; the image runs as UID 65532)", path, err)
	}
	return f.Close()
}
