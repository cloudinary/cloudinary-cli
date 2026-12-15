package signin

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// DefaultWait is how long cld login waits for the browser to come back.
const DefaultWait = 300 * time.Second

// CallbackPath is the loopback redirect's path.
const CallbackPath = "/callback"

// Port returns the redirect port for this run: PortEnv when set (0 is any free port), else
// DefaultPort. A value that is not a port number is USAGE.
func Port(getenv func(string) string) (int, error) {
	raw := ""
	if getenv != nil {
		raw = strings.TrimSpace(getenv(PortEnv))
	}
	if raw == "" {
		return DefaultPort, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > 65535 {
		e := clierr.New(clierr.Usage, PortEnv+" is not a port number.")
		e.Fix = "Set " + PortEnv + " to a port from 1 to 65535, or 0 for any free port, or unset it to use " + strconv.Itoa(DefaultPort) + "."
		return 0, e
	}
	return n, nil
}

// Listener is the loopback redirect: one HTTP server on 127.0.0.1 that accepts exactly one
// callback.
type Listener struct {
	ln       net.Listener
	redirect string
}

// Listen opens the redirect listener on 127.0.0.1:port (never another interface). A port in
// use is CONFLICT naming PortEnv.
func Listen(port int) (*Listener, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) || isAddrInUse(err) {
			e := clierr.New(clierr.Conflict, fmt.Sprintf("Port %d on 127.0.0.1, where the browser returns after signing in, is in use.", port))
			e.Fix = fmt.Sprintf("Close what uses port %d (another cld login, or the old CLI's) and run cld login again; or use an API key instead: cld config -n <name> <address>.", port)
			return nil, e
		}
		e := clierr.New(clierr.IO, fmt.Sprintf("Could not listen on 127.0.0.1 port %d for the browser's return.", port))
		e.Fix = "Check that this machine allows programs to listen on 127.0.0.1, or set " + PortEnv + " to another port."
		return nil, e
	}
	addr := ln.Addr().(*net.TCPAddr)
	return &Listener{ln: ln, redirect: fmt.Sprintf("http://127.0.0.1:%d%s", addr.Port, CallbackPath)}, nil
}

// isAddrInUse reports whether err is an address-in-use error on a system whose error is not
// syscall.EADDRINUSE itself (Windows' WSAEADDRINUSE).
func isAddrInUse(err error) bool {
	var se syscall.Errno
	return errors.As(err, &se) && se == 10048
}

// Redirect is the redirect URI: http://127.0.0.1:<port>/callback.
func (l *Listener) Redirect() string { return l.redirect }

// Close closes the listener; Wait closes it too.
func (l *Listener) Close() error { return l.ln.Close() }

// page is the answer the browser shows. It holds no code and no token.
func page(title, text string) string {
	return "<!doctype html><html><head><meta charset=\"utf-8\"><title>" + title + "</title></head>" +
		"<body style=\"font-family:sans-serif;margin:3em\"><h1>" + title + "</h1><p>" + text + "</p></body></html>\n"
}

// callback is what the first callback brought.
type callback struct {
	code string
	err  error
}

// Wait serves the redirect until the first request to CallbackPath, then closes: it returns
// that request's authorization code when its state is state, and a typed error for anything
// else (the sign-in page's error, a wrong or missing state, no code). Requests to other paths
// are answered 404 and change nothing. No answer within wait is TIMEOUT; a cancelled ctx
// returns its error. The code is passed to declare before anything else sees it. The listener
// is closed on every path, so no second callback is accepted.
func (l *Listener) Wait(ctx context.Context, state string, wait time.Duration, declare func(string)) (string, error) {
	results := make(chan callback, 1)
	var once sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc(CallbackPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "close")
		first := false
		once.Do(func() { first = true })
		if !first {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(page("Sign-in already finished", "This sign-in has already been answered. Return to the terminal.")))
			return
		}
		q := r.URL.Query()
		code := q.Get("code")
		if code != "" && declare != nil {
			declare(code)
		}
		var res callback
		switch {
		case subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1:
			// The state is never quoted: a wrong one may be an attacker's. It is checked
			// first, so a forged callback cannot even report an error to the command.
			e := clierr.New(clierr.AuthInvalid, "The browser came back with a state that does not belong to this sign-in; nothing was saved.")
			e.Fix = "Run cld login again, and use only the address it prints."
			res.err = e
		case q.Get("error") != "":
			reason := q.Get("error")
			if !isWord(reason) {
				reason = "an error"
			}
			e := clierr.New(clierr.AuthInvalid, "The sign-in was not approved: the sign-in page answered "+reason+".")
			e.Fix = "Run cld login again and approve the sign-in in the browser."
			res.err = e
		case code == "":
			e := clierr.New(clierr.AuthInvalid, "The browser came back without an authorization code; nothing was saved.")
			e.Fix = "Run cld login again and approve the sign-in in the browser."
			res.err = e
		default:
			res.code = code
		}
		if res.err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(page("Sign-in failed", "The sign-in did not complete. Return to the terminal to see why.")))
		} else {
			_, _ = w.Write([]byte(page("Signed in", "You can close this tab and return to the terminal.")))
		}
		results <- res
	})
	mux.HandleFunc("/", http.NotFound)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(l.ln)
	}()
	stop := func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		_ = srv.Close()
		<-served
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case res := <-results:
		stop()
		return res.code, res.err
	case <-ctx.Done():
		stop()
		return "", fmt.Errorf("sign-in stopped: %w", ctx.Err())
	case <-timer.C:
		stop()
		e := clierr.New(clierr.Timeout, fmt.Sprintf("No answer came back from the browser within %d seconds; nothing was saved.", int(wait/time.Second)))
		e.Fix = "Run cld login again and approve the sign-in sooner, or allow longer with --wait <seconds>."
		return "", e
	}
}
