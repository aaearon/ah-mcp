package main

import (
	"bytes"
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
)

// Who may use the HTTP server without OAuth. With OAuth, see package oauth.

// rebindingGuard protects a server without a token against DNS rebinding, where a
// website points its own domain at this machine to read data through the user's
// browser. Over loopback it accepts only a loopback host name or that of baseURL,
// which a reverse proxy on this machine may pass on.
func rebindingGuard(baseURL string, next http.Handler) http.Handler {
	publicHost := ""
	if u, err := url.Parse(baseURL); err == nil {
		publicHost = u.Hostname()
	}
	isLoopback := func(host string) bool {
		ip, err := netip.ParseAddr(host)
		return strings.EqualFold(host, "localhost") || err == nil && ip.Unmap().IsLoopback()
	}
	hostname := func(hostport string) string { return (&url.URL{Host: hostport}).Hostname() }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
		host := hostname(r.Host)
		if local != nil && isLoopback(hostname(local.String())) && !isLoopback(host) && !strings.EqualFold(host, publicHost) {
			http.Error(w, "Forbidden: unexpected Host header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hasToken reports whether a request carries the token, as a bearer token or as the
// query parameter token.
func hasToken(r *http.Request, token string) bool {
	equal := func(s string) bool { return subtle.ConstantTimeCompare([]byte(s), []byte(token)) == 1 }
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && equal(bearer) || equal(r.URL.Query().Get("token"))
}

// requireToken answers 401 to a request without the token.
func requireToken(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hasToken(r, token) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireTokenSSE is requireToken for the SSE transport, whose clients do not send the
// token with their messages. The session ID that they got over an authorized /sse
// stream does instead, as long as the stream is open.
func requireTokenSSE(token string, next http.Handler) http.Handler {
	var sessions sync.Map // session ID -> struct{}
	authorized := requireToken(token, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/sse") {
			next.ServeHTTP(w, r)
			return
		}
		capture := &sessionCapture{ResponseWriter: w, sessions: &sessions}
		defer func() { sessions.Delete(capture.id) }()
		next.ServeHTTP(capture, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := r.URL.Query().Get("sessionId"); id != "" && strings.HasPrefix(r.URL.Path, "/message") {
			if _, ok := sessions.Load(id); ok {
				next.ServeHTTP(w, r)
				return
			}
		}
		authorized.ServeHTTP(w, r)
	})
}

// sessionCapture adds the session ID in the first event of an SSE stream to sessions.
type sessionCapture struct {
	http.ResponseWriter
	sessions *sync.Map
	id       string
}

func (c *sessionCapture) Write(b []byte) (int, error) {
	if _, rest, ok := bytes.Cut(b, []byte("sessionId=")); ok && c.id == "" {
		if end := bytes.IndexAny(rest, "& \n\r"); end >= 0 {
			rest = rest[:end]
		}
		if len(rest) > 0 {
			c.id = string(rest)
			c.sessions.Store(c.id, struct{}{})
		}
	}
	return c.ResponseWriter.Write(b)
}

func (c *sessionCapture) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
