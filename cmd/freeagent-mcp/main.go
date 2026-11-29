// Command freeagent-mcp is a Model Context Protocol server for FreeAgent.
//
//	freeagent-mcp              serve MCP (stdio, or Streamable HTTP with MCP_TRANSPORT=http)
//	freeagent-mcp setup        set up from scratch: your FreeAgent app, the login, and Claude Code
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
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
	"github.com/tomkp/freeagent-mcp/internal/httpserver"
	"github.com/tomkp/freeagent-mcp/internal/tools"
	"github.com/tomkp/freeagent-mcp/internal/update"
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
	case "setup":
		err = setup()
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
  setup        Set up from scratch: asks for your FreeAgent app's OAuth identifier and
               secret, logs in, saves both and offers to add the server to Claude Code
  login        Log in to FreeAgent in a browser and save the tokens to FREEAGENT_TOKEN_FILE
  status       Show whether the server is logged in
  healthcheck  Exit 0 if the HTTP server answers /health (for Docker HEALTHCHECK)
  version      Print the version

New here? Run "freeagent-mcp setup". Configuration is by environment variable; see
https://github.com/tomkp/freeagent-mcp/blob/main/docs/configuration.md.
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
	// The first call starts the daily check for a newer release; its answer is in the
	// login status tool from then on.
	updates := updateChecker(cfg)
	cfg.Tools.UpdateNotice = updates.Notice
	if notice := updates.Notice(); notice != "" {
		log.Print(notice)
	}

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

// login runs the OAuth flow from a terminal.
func login() error {
	cfg, client, err := load(false)
	if err != nil {
		return err
	}
	return signIn(cfg.FreeAgent, client, readLines(os.Stdin), os.Stderr)
}

// readLines sends each line read from r and closes the channel when input ends. One
// reader serves every prompt, so a line typed for one question can't be taken by another.
func readLines(r io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64*1024), 64*1024)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	return lines
}

// signIn runs the OAuth flow at a terminal. The browser is sent back to
// FREEAGENT_REDIRECT_URI; when that is a loopback address, a one-off listener
// catches the code. The user can also paste the URL from the browser's
// address bar, which works when the browser can't reach this machine.
func signIn(fa config.FreeAgent, client *freeagent.Client, lines <-chan string, out io.Writer) error {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	start, err := client.Auth.StartLogin()
	if err != nil {
		return err
	}

	var caught <-chan string
	if catcher, err := client.Auth.CatchRedirect(start.State); err != nil {
		say("%v; paste the URL instead.\n", err)
	} else {
		defer catcher.Close()
		caught = catcher.Results()
	}

	env := "FreeAgent"
	if fa.Sandbox {
		env = "the FreeAgent sandbox"
	}
	say("\nOpen this URL in a browser, log in to %s and click Approve:\n\n  %s\n\n", env, start.URL)
	say("Waiting for the redirect to %s ...\n", fa.RedirectURI)
	say("If the browser shows an error page instead, copy the full URL from its address bar and paste it here:\n> ")

	timeout := time.After(15 * time.Minute)
	var redirected string
	for redirected == "" {
		if caught == nil && lines == nil {
			return errors.New("the login can't finish: nothing is listening for the redirect and there is no input to paste the URL into")
		}
		select {
		case u, ok := <-caught:
			if !ok {
				caught = nil
			}
			redirected = u
		case line, ok := <-lines:
			if !ok {
				lines = nil
			}
			redirected = strings.TrimSpace(line)
		case <-timeout:
			return errors.New("timed out waiting for the login")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := client.Auth.CompleteLogin(ctx, redirected, start.State)
	if err != nil {
		return err
	}
	if name, err := whoAmI(ctx, client); err == nil {
		say("\nLogged in to %s as %s.\n", env, name)
	} else {
		say("\nLogged in to %s.\n", env)
	}
	say("Tokens saved to %v.\n", res["token_file"])
	if w, ok := res["warning"]; ok {
		say("Warning: %v\n", w)
	}
	if hr, _ := res["has_refresh_token"].(bool); !hr {
		say("Warning: no refresh token was issued. You'll need to log in again within the hour.\n")
	}
	return nil
}

// whoAmI names the FreeAgent user the server is logged in as.
func whoAmI(ctx context.Context, client *freeagent.Client) (string, error) {
	var me map[string]any
	if err := client.Get(ctx, "/users/me", nil, &me); err != nil {
		return "", err
	}
	u, _ := me["user"].(map[string]any)
	return fmt.Sprintf("%v %v (%v)", u["first_name"], u["last_name"], u["email"]), nil
}

func status() error {
	cfg, client, err := load(false)
	if err != nil {
		return err
	}
	out := client.Auth.Status()
	out["version"] = tools.Version
	if notice := updateChecker(cfg).NoticeNow(context.Background()); notice != "" {
		out["update_available"] = notice
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return nil
}

// updateChecker is the daily check for a newer release, or nil when it is switched off
// or this isn't a release. Its answer is kept beside the token file, the one place the
// server is sure to be able to write.
func updateChecker(cfg *config.Config) *update.Checker {
	if !cfg.Tools.UpdateCheck {
		return nil
	}
	return update.New(tools.Version, filepath.Join(filepath.Dir(cfg.FreeAgent.TokenFile), "update-check.json"))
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
