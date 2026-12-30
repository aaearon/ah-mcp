package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aaearon/ah-mcp/tools"
)

const (
	loginCookie      = "ah_mcp_login"
	loginStartPath   = "/start/"
	loginDonePath    = "/login-done"
	loginTimeout     = 10 * time.Minute
	loginDoneGrace   = 30 * time.Second // for the browser to reach the final page
	maxLoginSessions = 20
)

// loginRelay lets a browser log in to Albert Heijn and catches the resulting
// authorization code.
//
// AH sends the code only to appie://login-exit, the custom URL scheme of its app,
// and has no other way to log in for third parties. So the browser uses AH's login
// page through this reverse proxy, which reads the code from AH's response.
//
// The relay answers only the browser that opened the URL of a login in progress. It is
// a handler of the MCP server, or, with a port, listens there during a login.
type loginRelay struct {
	host   string                                  // public base URL
	port   int                                     // 0: do not listen
	accept func(context.Context, *tokenFile) error // stores the tokens

	mu       sync.Mutex
	sessions map[string]*loginSession
	server   *http.Server
}

type loginSession struct {
	installationID string
	code           chan string
	codeTaken      atomic.Bool

	finished chan struct{} // closed when the fields below are set
	err      error
	next     string // where the browser goes after the login; "" shows a page
}

func newLoginRelay(host string, port int, accept func(context.Context, *tokenFile) error) *loginRelay {
	return &loginRelay{host: strings.TrimSuffix(host, "/"), port: port, accept: accept, sessions: map[string]*loginSession{}}
}

// begin starts a login. It returns the URL to open in the browser and a channel that
// receives the outcome. onLogin, if not nil, runs after a successful login with
// the ID of its account, and returns the URL to send the browser to.
func (r *loginRelay) begin(onLogin func(account string) string) (loginURL string, done <-chan error, err error) {
	s := &loginSession{installationID: newInstallationID(), code: make(chan string, 1), finished: make(chan struct{})}
	key := rand.Text() + rand.Text()

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sessions) >= maxLoginSessions {
		return "", nil, errors.New("too many logins in progress; try again in a few minutes")
	}
	if r.port != 0 && r.server == nil {
		listener, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", r.port))
		if err != nil {
			return "", nil, fmt.Errorf("start login server on port %d: %w", r.port, err)
		}
		r.server = &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
		go func(srv *http.Server) { _ = srv.Serve(listener) }(r.server)
	}
	r.sessions[key] = s

	doneCh := make(chan error, 1)
	go func() {
		select {
		case code := <-s.code:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			tokens, err := exchangeCode(ctx, code)
			if err == nil {
				err = r.accept(ctx, tokens)
			}
			if s.err = err; err == nil && onLogin != nil {
				s.next = onLogin(tokens.MemberID)
			}
		case <-time.After(loginTimeout):
			s.err = fmt.Errorf("login timed out after %v", loginTimeout)
		}
		if s.err != nil {
			tools.LogWarn("login", "%v", s.err)
		}
		close(s.finished)
		doneCh <- s.err
		time.Sleep(loginDoneGrace)
		r.end(key)
	}()
	return r.host + loginStartPath + key, doneCh, nil
}

// end forgets a login, and stops listening if it was the last one.
func (r *loginRelay) end(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, key)
	if len(r.sessions) == 0 && r.server != nil {
		_ = r.server.Close()
		r.server = nil
	}
}

func (r *loginRelay) session(key string) *loginSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions[key]
}

func (r *loginRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if key, ok := strings.CutPrefix(req.URL.Path, loginStartPath); ok && r.session(key) != nil {
		http.SetCookie(w, &http.Cookie{
			Name: loginCookie, Value: key, Path: "/", MaxAge: int(loginTimeout.Seconds()),
			HttpOnly: true, Secure: strings.HasPrefix(r.host, "https://"), SameSite: http.SameSiteLaxMode,
		})
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, req, fmt.Sprintf(
			"/secure/oauth/authorize?client_id=%s&response_type=code&redirect_uri=appie://login-exit", ahClientID,
		), http.StatusFound)
		return
	}
	var s *loginSession
	if c, err := req.Cookie(loginCookie); err == nil {
		s = r.session(c.Value)
	}
	if s == nil {
		http.NotFound(w, req)
		return
	}
	switch req.URL.Path {
	case "/callback":
		if code := req.URL.Query().Get("code"); code != "" {
			s.takeCode(code)
		}
		s.serveDone(w, req)
	case loginDonePath:
		s.serveDone(w, req)
	default:
		r.proxy(s).ServeHTTP(w, req)
	}
}

// takeCode passes on the first code; AH can expose the same login more than once.
func (s *loginSession) takeCode(code string) {
	if s.codeTaken.CompareAndSwap(false, true) {
		s.code <- code
	}
}

var loginDonePage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
{{if .Next}}<meta http-equiv="refresh" content="0;url={{.Next}}">{{end}}
<title>{{.Title}}</title></head>
<body style="font-family:system-ui;max-width:500px;margin:80px auto;padding:0 16px;text-align:center">
<h1>{{.Title}}</h1>
{{if .Next}}<p><a href="{{.Next}}">Continue</a></p>
{{else}}<p>{{.Text}}</p>{{end}}
</body></html>`))

// serveDone waits for the end of the login and shows the outcome. It is a page and
// not a redirect, because AH's login page also fetches it from a script, and a
// script must not use up the one-time code in the next URL.
func (s *loginSession) serveDone(w http.ResponseWriter, req *http.Request) {
	if !s.codeTaken.Load() {
		http.Error(w, "missing code", http.StatusBadRequest)
		return
	}
	select {
	case <-s.finished:
	case <-req.Context().Done():
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	page := struct{ Title, Text, Next string }{"Login successful", "You can close this tab and return to your AI assistant.", s.next}
	if s.err != nil {
		page.Title, page.Text = "Login failed", "Something went wrong at Albert Heijn. Close this tab and try again."
		if errors.Is(s.err, errOtherAccount) {
			page.Text = "This server is tied to another Albert Heijn account. Log in with that account."
		}
		w.WriteHeader(http.StatusForbidden)
	}
	_ = loginDonePage.Execute(w, page)
}

// proxy relays requests to AH's login site.
func (r *loginRelay) proxy(s *loginSession) http.Handler {
	target, err := url.Parse(ahLoginBase)
	if err != nil {
		panic(err) // a constant
	}
	doneURL := r.host + loginDonePath
	return &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.Host = target.Host
			req.Header.Del("Accept-Encoding")
			removeCookie(req, loginCookie)
			// AH only issues the app's authorization code to a request that carries
			// the app's installation id. Without it the login ends on the "already
			// logged in" page.
			if req.URL.Path == "/secure/oauth/authorize" {
				req.Header.Set("x-fraud-detection-installation-id", s.installationID)
			}
			// Rewrite Origin and Referer so AH's API doesn't reject the request
			// because it sees our proxy hostname instead of login.ah.nl.
			if origin := req.Header.Get("Origin"); origin != "" {
				req.Header.Set("Origin", target.Scheme+"://"+target.Host)
			}
			if referer := req.Header.Get("Referer"); referer != "" {
				req.Header.Set("Referer", strings.Replace(referer, r.host, target.Scheme+"://"+target.Host, 1))
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// The login page delivers the appie:// redirect in a data response that
			// it does not follow itself. So take the code from there, and send the
			// page to our final page when it asks for "ingelogd" again.
			if !s.codeTaken.Load() {
				code, err := sniffAuthCode(resp)
				if err != nil {
					return err
				}
				if code != "" {
					tools.LogInfo("login", "code found in response of %s", resp.Request.URL.Path)
					s.takeCode(code)
				}
			} else if resp.Request.URL.Path == "/login/ingelogd" {
				setBody(resp, nil)
				resp.StatusCode, resp.Status = http.StatusFound, "302 Found"
				resp.Header = http.Header{"Location": {doneURL}}
				return nil
			}
			if s.codeTaken.Load() && strings.HasSuffix(resp.Request.URL.Path, "/ingelogd.json") {
				body, err := json.Marshal(map[string]any{"pageProps": map[string]any{
					"__N_REDIRECT": doneURL, "__N_REDIRECT_STATUS": http.StatusFound,
				}})
				if err != nil {
					return err
				}
				setBody(resp, body)
				return nil
			}
			return rewriteLoginResponse(resp, r.host, target.Host)
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, proxyErr error) {
			tools.LogWarn("login", "proxy error %s %s: %v", req.Method, req.URL.Path, proxyErr)
			http.Error(w, "proxy error", http.StatusBadGateway)
		},
	}
}

func removeCookie(req *http.Request, name string) {
	cookies := req.Cookies()
	req.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name != name {
			req.AddCookie(c)
		}
	}
}
