package tools

// Logging in from the assistant: freeagent_start_auth listens for FreeAgent's redirect, so
// the login finishes by itself once the user clicks Approve. Clients that can send the user
// to a URL (url-mode elicitation) show the link themselves, so it never passes through the
// model; others get it in the tool result.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

const (
	// loginKey names the login link among a call's input requests.
	loginKey = "freeagent_login"
	// loginTimeout is how long a login waits for the redirect (FreeAgent's codes and the
	// login's state last as long).
	loginTimeout = 15 * time.Minute
)

// logins tracks the logins freeagent_start_auth started. Only the latest one listens for
// its redirect.
type logins struct {
	mu      sync.Mutex
	catcher *fa.RedirectCatcher
	results map[string]*loginResult // by the login's state
}

type loginResult struct {
	done chan struct{}
	res  Obj
	err  error
	// expires is when the login stops waiting for the redirect.
	expires time.Time
}

// watch listens for the redirect of the login with this state, and finishes the login when
// it arrives. It reports whether the server is listening.
func (l *logins) watch(cl *fa.Client, state string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.catcher != nil {
		l.catcher.Close() // a new login replaces the one before, and needs its port
		l.catcher = nil
	}
	r := &loginResult{done: make(chan struct{}), expires: time.Now().Add(loginTimeout)}
	l.results = map[string]*loginResult{state: r}
	catcher, err := cl.Auth.CatchRedirect(state)
	if err != nil {
		return false
	}
	l.catcher = catcher
	go func() {
		var redirected string
		select {
		case redirected = <-catcher.Results():
		case <-catcher.Closed():
		case <-time.After(loginTimeout):
		}
		catcher.Close() // before finishing, so the next login can listen on the port
		if redirected == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		r.res, r.err = finishLogin(ctx, cl, redirected, state)
		close(r.done)
	}()
	return true
}

// stop stops listening: the login was finished by hand, or the user gave up.
func (l *logins) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.catcher != nil {
		l.catcher.Close()
		l.catcher = nil
	}
}

// listening reports whether the server is still waiting for the redirect of this login.
func (l *logins) listening(state string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.results[state]
	if l.catcher == nil || r == nil {
		return false
	}
	select {
	case <-l.catcher.Closed():
		return false
	default:
		return time.Now().Before(r.expires)
	}
}

// wait waits up to d (at most until the login expires) for the login with this state to finish.
func (l *logins) wait(ctx context.Context, state string, d time.Duration) (*loginResult, bool) {
	l.mu.Lock()
	r := l.results[state]
	l.mu.Unlock()
	if r == nil {
		return nil, false
	}
	select {
	case <-r.done: // finished already: no need to wait
		return r, true
	default:
	}
	if left := time.Until(r.expires); d > left {
		d = left
	}
	if d <= 0 {
		return nil, false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-r.done:
		return r, true
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, false
}

// finishLogin exchanges the code in the redirected URL for tokens and says who logged in.
func finishLogin(ctx context.Context, cl *fa.Client, redirected, state string) (Obj, error) {
	res, err := cl.Auth.CompleteLogin(ctx, redirected, state)
	if err != nil {
		return nil, err
	}
	var me Obj
	if cl.Get(ctx, "/users/me", nil, &me) == nil {
		// Not fatal if this fails: the login itself worked.
		res["user"] = describeUser(fa.Get(me, "user"))
	}
	return res, nil
}

// startLogin is freeagent_start_auth.
func (c *Context) startLogin(ctx context.Context) (any, error) {
	cl := c.Client
	req := requestFrom(ctx)
	if req != nil && req.Params != nil {
		if answer, ok := req.Params.InputResponses[loginKey]; ok {
			return c.loginAnswered(ctx, req, answer)
		}
	}
	login, err := cl.Auth.StartLogin()
	if err != nil {
		return nil, err
	}
	listening := c.logins.watch(cl, login.State)
	if listening && req != nil && canElicitURL(req) {
		noteConfirmation(ctx, "asked")
		id := make([]byte, 16)
		_, _ = rand.Read(id)
		return Result{&mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{loginKey: &mcp.ElicitParams{
				Mode:          "url",
				URL:           login.URL,
				ElicitationID: hex.EncodeToString(id),
				Message:       "Log in to FreeAgent and click Approve to let freeagent-mcp use your FreeAgent account. When the page says Thanks!, come back and continue.",
			}},
			RequestState: c.confirmer.seal(sealed{Use: "login", Tool: "freeagent_start_auth", Login: login.State}),
		}}, nil
	}
	next := "Open the URL, log in to FreeAgent and click Approve. Then copy the whole address your browser ends up on (it contains code=...) and call freeagent_complete_auth with it within 15 minutes. The code can only be used once."
	if listening {
		next = "Ask the user to open the URL, log in to FreeAgent and click Approve. The server is listening for the redirect to " + login.RedirectURI + ", so the login then finishes by itself: check with freeagent_get_auth_status. If the page after Approve doesn't load (for example because the browser is on another machine), ask the user for the whole address it shows (it contains code=...) and pass it to freeagent_complete_auth within 15 minutes."
	}
	return Obj{"url": login.URL, "state": login.State, "redirect_uri": login.RedirectURI, "next_step": next}, nil
}

// loginAnswered handles the client coming back from the login link. Accepting only means the
// user opened the link, so the call waits for the redirect, until the login expires or the
// client cancels the call.
func (c *Context) loginAnswered(ctx context.Context, req *mcp.CallToolRequest, answer mcp.InputResponse) (any, error) {
	// The answer arrives in the same call on older protocols, which was marked as waiting for
	// it; this call does log in, so it goes in the audit log.
	noteConfirmation(ctx, "")
	s, err := c.confirmer.open(req.Params.RequestState, "login", "freeagent_start_auth")
	if err != nil {
		return nil, err
	}
	wait := loginTimeout
	if res, _ := answer.(*mcp.ElicitResult); res == nil || res.Action != "accept" {
		wait = 0 // the user gave up, unless the login finished anyway
	}
	if r, ok := c.logins.wait(ctx, s.Login, wait); ok {
		if r.err != nil {
			return nil, r.err
		}
		return r.res, nil
	}
	if wait == 0 {
		c.logins.stop() // so a later Approve of this login doesn't log in after all
		return Obj{"logged_in": false, "note": "The login was cancelled. Nothing changed."}, nil
	}
	if c.logins.listening(s.Login) {
		return Obj{
			"logged_in": false,
			"next_step": "The server is still listening for FreeAgent's redirect, so if the user clicks Approve the login finishes by itself: check with freeagent_get_auth_status. If the page after Approve doesn't load, ask the user for the whole address it shows (it contains code=...) and pass it to freeagent_complete_auth.",
		}, nil
	}
	return Obj{
		"logged_in": false,
		"next_step": "The login wasn't finished in time. If the user clicked Approve and the page didn't load, ask for the whole address it shows (it contains code=...) and pass it to freeagent_complete_auth; otherwise call freeagent_start_auth to start again.",
	}, nil
}
