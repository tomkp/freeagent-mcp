package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/freeagent"
)

const (
	appsPage = "https://dev.freeagent.com"
	repoPage = "https://github.com/tomkp/freeagent-mcp"
)

// setupUI is what setup needs from the outside world, so tests can stand in for the
// terminal and for other programs.
type setupUI struct {
	// lines are the lines typed at the terminal; the channel closes when input ends.
	lines <-chan string
	out   io.Writer
	// hide turns terminal echo off and returns a function that turns it back on, or nil
	// when it couldn't.
	hide func() func()
	// lookPath finds a program, as exec.LookPath does.
	lookPath func(string) (string, error)
	// run runs a program and returns what it printed.
	run func(name string, args ...string) (string, error)
	// exe is the path to register with MCP clients.
	exe string
}

// setup takes someone from a fresh install to a working server: it asks for the OAuth
// identifier and secret of their FreeAgent app unless they are already configured, logs
// in with them before saving them, and offers to register the server with Claude Code.
func setup() error {
	return runSetup(setupUI{
		lines:    readLines(os.Stdin),
		out:      os.Stdout,
		hide:     hideInput,
		lookPath: exec.LookPath,
		run: func(name string, args ...string) (string, error) {
			b, err := exec.Command(name, args...).CombinedOutput()
			return string(b), err
		},
		exe: stablePath(),
	})
}

// say prints to the terminal. A failed write there has nowhere better to be reported.
func (ui setupUI) say(format string, args ...any) {
	_, _ = fmt.Fprintf(ui.out, format, args...)
}

// ask prints a question and returns the line typed in answer. ok is false when input ran out.
func (ui setupUI) ask(question string) (answer string, ok bool) {
	ui.say("%s", question)
	line, ok := <-ui.lines
	return strings.TrimSpace(line), ok
}

// askSecret is ask with terminal echo off, so the answer doesn't stay on screen or in
// the scrollback. Input that isn't a terminal is read as it is.
func (ui setupUI) askSecret(question string) (string, bool) {
	ui.say("%s", question)
	restore := ui.hide()
	line, ok := <-ui.lines
	if restore != nil {
		restore()
		ui.say("\n")
	}
	return strings.TrimSpace(line), ok
}

func runSetup(ui setupUI) error {
	cfg, client, err := load(false)
	if err != nil {
		return err
	}
	fa := cfg.FreeAgent
	where := "FreeAgent"
	if fa.Sandbox {
		where = "the FreeAgent sandbox"
	}

	if client.Auth.HasCredentials() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		name, err := whoAmI(ctx, client)
		cancel()
		switch {
		case err != nil:
			ui.say("The saved login to %s isn't working (%v).\nLet's log in again.\n\n", where, err)
		case fa.ClientID == "" || fa.ClientSecret == "":
			// The access token works for now, but renewing it needs the app's secret.
			ui.say("Logged in to %s as %s, but the FreeAgent app's identifier and secret aren't set or saved, so the login would stop working within the hour.\nLet's log in again with them.\n\n", where, name)
		default:
			ui.say("Already logged in to %s as %s.\n\n", where, name)
			register(ui, fa, !fa.AppFromFile)
			return nil
		}
	}

	entered := false
	switch {
	case fa.ClientID != "" && fa.ClientSecret != "":
		if fa.AppFromFile {
			ui.say("Using the FreeAgent app saved in %s.\n", fa.AppFile)
		} else {
			ui.say("Using the FreeAgent app from FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET.\n")
		}
	case fa.ClientID != "" || fa.ClientSecret != "":
		return errors.New("only one of FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET is set. Set both, or unset both, then run setup again")
	default:
		if fa.ClientID, fa.ClientSecret, err = askForApp(ui, fa); err != nil {
			return err
		}
		if client, err = freeagent.New(fa); err != nil {
			return err
		}
		entered = true
	}

	// Logging in is the check that the identifier and secret are right, so they are only
	// saved once it has worked: a mistyped secret never replaces anything.
	if err := signIn(fa, client, ui.lines, ui.out); err != nil {
		if entered {
			return fmt.Errorf("%w\nThe login didn't finish, so the app's identifier and secret weren't saved", err)
		}
		return err
	}
	if entered {
		if err := config.SaveApp(fa.AppFile, fa.ClientID, fa.ClientSecret); err != nil {
			return fmt.Errorf("logged in, but could not save the app's identifier and secret: %w", err)
		}
		ui.say("Saved the app's identifier and secret to %s (readable only by you).\n", fa.AppFile)
	}
	ui.say("\n")
	register(ui, fa, !entered && !fa.AppFromFile)
	return nil
}

// askForApp explains how to create a FreeAgent app and asks for its identifier and secret.
func askForApp(ui setupUI, fa config.FreeAgent) (id, secret string, err error) {
	kind := ""
	if fa.Sandbox {
		kind = " for the sandbox"
	}
	ui.say(`freeagent-mcp connects to FreeAgent through an app you create in your own FreeAgent
developer account, so no one else's service sits between you and your books.

  1. Sign in at %s and create an app%s (any name will do)
  2. Add this to its OAuth redirect URIs: %s
  3. Copy its OAuth identifier and OAuth secret

`, appsPage, kind, fa.RedirectURI)
	id, _ = ui.ask("OAuth identifier: ")
	if id == "" {
		return "", "", errors.New("no OAuth identifier was entered")
	}
	secret, _ = ui.askSecret("OAuth secret (it won't be shown): ")
	if secret == "" {
		return "", "", errors.New("no OAuth secret was entered")
	}
	return id, secret, nil
}

// register offers to add the server to Claude Code, and says how to add it elsewhere.
// appFromEnv is true when the app's identifier and secret came from the environment,
// which an MCP client won't share.
func register(ui setupUI, fa config.FreeAgent, appFromEnv bool) {
	add := []string{"mcp", "add", "--scope", "user", "freeagent"}
	env := ""
	if fa.Sandbox {
		add = append(add, "-e", "FREEAGENT_SANDBOX=true")
		env = `, "env": {"FREEAGENT_SANDBOX": "true"}`
	}
	add = append(add, "--", ui.exe)
	manual := "claude " + strings.Join(add, " ")
	claude, err := ui.lookPath("claude")
	switch {
	case err != nil:
		ui.say("Claude Code isn't installed here. If you install it, add the server with:\n\n  %s\n", manual)
	case func() bool { _, err := ui.run(claude, "mcp", "get", "freeagent"); return err == nil }():
		ui.say("Claude Code already has a server named freeagent, so it was left as it is.\n")
	case !confirm(ui, "Add freeagent-mcp to Claude Code, for every project? [Y/n] "):
		ui.say("Left Claude Code alone. To add it later:\n\n  %s\n", manual)
	default:
		if msg, err := ui.run(claude, add...); err != nil {
			ui.say("Claude Code wouldn't add it (%v):\n%s\nTry it yourself with:\n\n  %s\n", err, strings.TrimSpace(msg), manual)
		} else {
			ui.say("Added to Claude Code. Start a new session and ask \"How's my business doing?\"\n")
		}
	}
	ui.say(`
For Claude Desktop, Cursor and other MCP clients, add this to the client's MCP settings:

  {"mcpServers": {"freeagent": {"command": %q%s}}}

The assistant can look but not change anything. To let it make changes, see
%s#turning-on-changes
`, ui.exe, env, repoPage)
	if appFromEnv {
		ui.say("\nThe app's identifier and secret came from FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET, which a client won't have unless you give it the same variables.\n")
	}
}

// confirm asks a yes/no question. Enter means yes; no answer at all (input ran out)
// means no, so nothing is changed without being asked.
func confirm(ui setupUI, question string) bool {
	answer, ok := ui.ask(question)
	if !ok {
		ui.say("\n")
		return false
	}
	switch strings.ToLower(answer) {
	case "", "y", "yes":
		return true
	}
	return false
}

// hideInput turns terminal echo off with stty and returns a function that turns it back
// on, or nil when stdin isn't a terminal or there is no stty (Windows), in which case the
// secret is echoed. An interrupt restores echo before exiting.
func hideInput() func() {
	st, err := os.Stdin.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return nil
	}
	stty := func(arg string) error {
		c := exec.Command("stty", arg)
		c.Stdin = os.Stdin
		return c.Run()
	}
	if stty("-echo") != nil {
		return nil
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		if _, ok := <-sig; ok {
			_ = stty("echo")
			_, _ = fmt.Fprintln(os.Stderr)
			os.Exit(130)
		}
	}()
	return func() {
		signal.Stop(sig)
		close(sig)
		_ = stty("echo")
	}
}

// stablePath is the path to give MCP clients for this program. When the program on PATH
// is this one, its PATH location is used: a package manager's link (such as Homebrew's
// bin/freeagent-mcp) survives upgrades, where the versioned file it points to does not.
func stablePath() string {
	exe, err := os.Executable()
	if err != nil {
		return "freeagent-mcp"
	}
	if onPath, err := exec.LookPath("freeagent-mcp"); err == nil {
		a, errA := filepath.EvalSymlinks(onPath)
		b, errB := filepath.EvalSymlinks(exe)
		if abs, err := filepath.Abs(onPath); errA == nil && errB == nil && a == b && err == nil {
			return abs
		}
	}
	return exe
}
