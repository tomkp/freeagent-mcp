package freeagent

// Catching the browser's redirect back from FreeAgent after a login, so the user
// doesn't have to copy the URL from the address bar.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// RedirectCatcher listens for the browser's redirect back from FreeAgent after the user
// clicks Approve, for one login.
type RedirectCatcher struct {
	results chan string
	servers []*http.Server
	addrs   []string
	closed  chan struct{}
	once    sync.Once
}

// CatchRedirect starts listening for the redirect of the login with this state: on
// FREEAGENT_LOGIN_LISTEN if set, or else on the redirect URI's port on loopback, when the
// redirect URI points at this machine. It fails when the redirect URI points elsewhere or
// nothing could listen; the user can still paste the URL from the address bar.
func (a *Auth) CatchRedirect(state string) (*RedirectCatcher, error) {
	redirect, err := url.Parse(a.cfg.RedirectURI)
	if err != nil {
		return nil, err
	}
	listens := []string{a.cfg.LoginListen}
	if a.cfg.LoginListen == "" {
		switch host := redirect.Hostname(); host {
		case "localhost":
			// localhost may resolve to either loopback address in the browser, so listen on both.
			listens = []string{net.JoinHostPort("127.0.0.1", redirect.Port()), net.JoinHostPort("::1", redirect.Port())}
		case "127.0.0.1", "::1":
			listens = []string{net.JoinHostPort(host, redirect.Port())}
		default:
			return nil, fmt.Errorf("the redirect URI %s isn't on this machine, so the server can't catch it; set FREEAGENT_LOGIN_LISTEN to listen for it", a.cfg.RedirectURI)
		}
	}
	r := &RedirectCatcher{results: make(chan string, 1), closed: make(chan struct{})}
	handler := a.callbackMux(redirect.Path, state, r.results)
	var firstErr error
	for _, listen := range listens {
		ln, err := net.Listen("tcp", listen)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		r.servers = append(r.servers, srv)
		r.addrs = append(r.addrs, ln.Addr().String())
	}
	if len(r.servers) == 0 {
		return nil, fmt.Errorf("could not listen on %s for the redirect: %w", listens[0], firstErr)
	}
	return r, nil
}

// Results delivers the URL the browser was redirected to, once.
func (r *RedirectCatcher) Results() <-chan string { return r.results }

// Addrs lists the addresses the catcher listens on.
func (r *RedirectCatcher) Addrs() []string { return r.addrs }

// Closed is closed when the catcher stops listening.
func (r *RedirectCatcher) Closed() <-chan struct{} { return r.closed }

// Close stops listening. The port is free when it returns; a response still being written
// (the page the browser lands on) gets a moment to finish.
func (r *RedirectCatcher) Close() {
	r.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for _, s := range r.servers {
			_ = s.Shutdown(ctx)
		}
		close(r.closed)
	})
}

// callbackMux catches the redirect at path. Only a redirect carrying the state of this
// login (still pending) is passed on, so other pages or local processes can't feed it a
// code or an error.
func (a *Auth) callbackMux(path, state string, results chan<- string) *http.ServeMux {
	if path == "" {
		path = "/" // a redirect URI such as http://127.0.0.1:8976 has no path
	}
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		// The listener closes once the login is caught, so the browser shouldn't keep the connection.
		w.Header().Set("Connection", "close")
		q := r.URL.Query()
		if q.Get("state") != state || !a.PendingState(state) {
			http.Error(w, "This isn't the redirect for the login freeagent-mcp is waiting for (the state is missing, doesn't match or has expired).", http.StatusBadRequest)
			return
		}
		if q.Get("code") == "" && q.Get("error") == "" {
			http.Error(w, "No authorisation code in this request.", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><title>freeagent-mcp</title><body style="font-family:system-ui;padding:3rem;max-width:36rem"><h1>Thanks!</h1><p>freeagent-mcp received the authorisation. You can close this tab.</p>`)
		select {
		case results <- r.URL.String():
		default: // a result is already waiting
		}
	})
	return mux
}
