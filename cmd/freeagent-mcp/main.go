// Command freeagent-mcp is a Model Context Protocol server for FreeAgent.
//
//	freeagent-mcp              serve MCP (stdio, or Streamable HTTP with MCP_TRANSPORT=http)
//	freeagent-mcp login        log in to FreeAgent in a browser and save the tokens
//	freeagent-mcp status       show the login status
//	freeagent-mcp healthcheck  check the HTTP server is up (for Docker HEALTHCHECK)
//	freeagent-mcp version      print the version
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/httpserver"
	"github.com/tomkp/freeagent-mcp/internal/tools"
)

func main() {
	// Logs go to stderr: stdout is the MCP channel in stdio mode.
	log.SetFlags(0)
	log.SetOutput(os.Stderr)
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "login":
		err = login()
	case "status":
		err = status()
	case "healthcheck":
		err = healthcheck()
	case "version", "--version", "-v":
		fmt.Println(tools.Version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
	if err != nil {
		log.Printf("freeagent-mcp: %v", err)
		os.Exit(1)
	}
}

const usage = `Usage: freeagent-mcp [command]

Commands:
  serve        Serve MCP (default). stdio, or Streamable HTTP with MCP_TRANSPORT=http
  login        Log in to FreeAgent in a browser and save the tokens to FREEAGENT_TOKEN_FILE
  status       Show whether the server is logged in
  healthcheck  Exit 0 if the HTTP server answers /health (for Docker HEALTHCHECK)
  version      Print the version

Configuration is by environment variable; see docs/configuration.md.
`

// load reads the configuration and creates the client. Only serve uses the MCP transport, so
// the other commands ignore MCP_TRANSPORT: `login` and `status` work in the http image
// before MCP_AUTH_TOKEN is set.
func load(serving bool) (*config.Config, *freeagent.Client, error) {
	env := os.LookupEnv
	if !serving {
		env = func(name string) (string, bool) {
			if name == "MCP_TRANSPORT" || name == "MCP_TRANSPORT_FILE" {
				return "", false
			}
			return os.LookupEnv(name)
		}
	}
	cfg, err := config.Load(env)
	if err != nil {
		return nil, nil, err
	}
	cfg.FreeAgent.UserAgent = "freeagent-mcp/" + tools.Version
	client, err := freeagent.New(cfg.FreeAgent)
	if err != nil {
		return nil, nil, err
	}
	return cfg, client, nil
}

func serve() error {
	cfg, client, err := load(true)
	if err != nil {
		return err
	}
	t := cfg.Tools
	writes := "disabled"
	if t.AllowWrites {
		writes = "ENABLED"
		if t.AllowDeletes {
			writes += " (with deletes)"
		}
		if t.AllowEmail {
			writes += " (with email)"
		}
	}
	login := "not logged in (use `freeagent-mcp login` or the freeagent_start_auth tool)"
	if client.Auth.HasCredentials() {
		login = "token file " + cfg.FreeAgent.TokenFile
		if cfg.FreeAgent.AccessToken != "" {
			login = "FREEAGENT_ACCESS_TOKEN"
		}
	}
	log.Printf("freeagent-mcp %s: %s, auth %s, writes %s, toolsets %d, transport %s", tools.Version, cfg.FreeAgent.APIURL, login, writes, len(t.Toolsets), cfg.Transport)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	server := tools.NewServer(client, cfg.Tools, nil)
	if cfg.Transport == "stdio" {
		err := server.Run(ctx, &mcp.StdioTransport{})
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	srv := httpserver.NewServer(cfg.HTTP, httpserver.Handler(cfg.HTTP, server))
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	return httpserver.Serve(srv, cfg.HTTP)
}

// login runs the OAuth flow from a terminal. The browser is sent back to
// FREEAGENT_REDIRECT_URI; when that is a loopback address, a one-off listener
// catches the code. The user can also paste the URL from the browser's
// address bar, which works when the browser can't reach this machine.
func login() error {
	cfg, client, err := load(false)
	if err != nil {
		return err
	}
	start, err := client.Auth.StartLogin()
	if err != nil {
		return err
	}

	results := make(chan string, 2)
	redirect, _ := url.Parse(cfg.FreeAgent.RedirectURI)
	if host := redirect.Hostname(); host == "127.0.0.1" || host == "localhost" || host == "::1" {
		// localhost may resolve to either loopback address in the browser, so listen on both.
		listens := []string{net.JoinHostPort(host, redirect.Port())}
		if host == "localhost" {
			listens = []string{net.JoinHostPort("127.0.0.1", redirect.Port()), net.JoinHostPort("::1", redirect.Port())}
		}
		if l := os.Getenv("FREEAGENT_LOGIN_LISTEN"); l != "" {
			listens = []string{l}
		}
		handler := callbackMux(redirect.Path, client.Auth, results)
		for i, listen := range listens {
			srv := &http.Server{Addr: listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
			ln, err := net.Listen("tcp", listen)
			if err != nil {
				if i == 0 {
					log.Printf("Could not listen on %s for the redirect (%v); paste the URL instead.", listen, err)
				}
				continue
			}
			go func() { _ = srv.Serve(ln) }()
			defer srv.Close()
		}
	}

	env := "FreeAgent"
	if cfg.FreeAgent.Sandbox {
		env = "the FreeAgent sandbox"
	}
	fmt.Fprintf(os.Stderr, "\nOpen this URL in a browser, log in to %s and click Approve:\n\n  %s\n\n", env, start.URL)
	fmt.Fprintf(os.Stderr, "Waiting for the redirect to %s ...\n", cfg.FreeAgent.RedirectURI)
	fmt.Fprintf(os.Stderr, "If the browser shows an error page instead, copy the full URL from its address bar and paste it here:\n> ")
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 64*1024), 64*1024)
		for scanner.Scan() {
			if line := strings.TrimSpace(scanner.Text()); line != "" {
				results <- line
				return
			}
		}
	}()

	var redirected string
	select {
	case redirected = <-results:
	case <-time.After(15 * time.Minute):
		return errors.New("timed out waiting for the login")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := client.Auth.CompleteLogin(ctx, redirected, start.State)
	if err != nil {
		return err
	}
	var me map[string]any
	if client.Get(ctx, "/users/me", nil, &me) == nil {
		u, _ := me["user"].(map[string]any)
		fmt.Fprintf(os.Stderr, "\nLogged in to %s as %v %v (%v).\n", env, u["first_name"], u["last_name"], u["email"])
	} else {
		fmt.Fprintf(os.Stderr, "\nLogged in to %s.\n", env)
	}
	fmt.Fprintf(os.Stderr, "Tokens saved to %v.\n", res["token_file"])
	if w, ok := res["warning"]; ok {
		fmt.Fprintf(os.Stderr, "Warning: %v\n", w)
	}
	if hr, _ := res["has_refresh_token"].(bool); !hr {
		fmt.Fprintln(os.Stderr, "Warning: no refresh token was issued. You'll need to log in again within the hour.")
	}
	return nil
}

// callbackMux catches the browser's redirect back from FreeAgent at path. Only a
// redirect carrying the state of a login this process started (and that hasn't
// expired) is passed on, so other pages or local processes can't feed it a
// code or an error.
func callbackMux(path string, auth *freeagent.Auth, results chan<- string) *http.ServeMux {
	if path == "" {
		path = "/" // a redirect URI such as http://127.0.0.1:8976 has no path
	}
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !auth.PendingState(q.Get("state")) {
			http.Error(w, "This isn't the redirect for the login freeagent-mcp is waiting for (the state is missing, doesn't match or has expired).", http.StatusBadRequest)
			return
		}
		if q.Get("code") == "" && q.Get("error") == "" {
			http.Error(w, "No authorisation code in this request.", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><title>freeagent-mcp</title><body style="font-family:system-ui;padding:3rem;max-width:36rem"><h1>Thanks!</h1><p>freeagent-mcp received the authorisation. You can close this tab and go back to the terminal.</p>`)
		select {
		case results <- r.URL.String():
		default: // a result is already waiting
		}
	})
	return mux
}

func status() error {
	_, client, err := load(false)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(client.Auth.Status(), "", "  ")
	fmt.Println(string(b))
	return nil
}

// healthcheck asks the running server for /health. It reads the same settings as serve
// (including _FILE variants), and connects to the listen address, or to loopback when
// the server listens on every interface.
func healthcheck() error {
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return err
	}
	if cfg.Transport == "stdio" {
		return nil
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort(healthHost(cfg.HTTP.Host), strconv.Itoa(cfg.HTTP.Port)) + "/health")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned %s", resp.Status)
	}
	return nil
}

func healthHost(host string) string {
	switch host {
	case "", "0.0.0.0":
		return "127.0.0.1"
	case "::", "[::]":
		return "::1"
	}
	return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
}
