// Package oauth makes the MCP server its own OAuth 2.1 authorization server, as the
// MCP authorization specification describes, so that clients such as claude.ai show
// a Connect button. Signing in is left to [Config.SignIn].
//
// The server has one signed-in account at a time. A client's tokens work only while
// the account that it connected with is that account.
package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aaearon/ah-mcp/internal/atomicfile"
)

const (
	metadataPath = "/.well-known/oauth-protected-resource"
	serverPath   = "/.well-known/oauth-authorization-server"
	csrfCookie   = "ah_mcp_consent"

	codeTTL    = 2 * time.Minute
	accessTTL  = time.Hour
	refreshTTL = 90 * 24 * time.Hour
	// retryGrace is how long a used refresh token keeps working, for clients that
	// refresh twice at once or miss a response.
	retryGrace = time.Minute

	maxGrants      = 50
	maxUsedRefresh = 50
	maxBody        = 64 << 10
)

// Config configures a [Server].
type Config struct {
	// BaseURL is the public origin of the server, without a path.
	BaseURL string
	// MCPPath is the path of the MCP endpoint.
	MCPPath string
	// StatePath is the file for the signing key and the issued tokens.
	StatePath string
	// StaticToken is accepted too, if it is not empty.
	StaticToken string
	// SignIn starts a sign-in and returns the URL to send the browser to. It calls
	// complete with the account after a successful sign-in, and sends the browser to the result.
	SignIn func(complete func(account string) string) (string, error)
	// Account returns the ID of the account that is signed in now, or "". Clients
	// that connected with another account are told to connect again.
	Account func(context.Context) string
	Logf    func(format string, args ...any)
}

// Server is the authorization server and the guard of the MCP endpoint.
type Server struct {
	Config
	resource string

	mu    sync.Mutex
	state state
	codes map[string]authCode // by hash
}

// state is stored on disk. It holds hashes of tokens, not tokens.
type state struct {
	Key    []byte            `json:"key"`
	Grants map[string]*grant `json:"grants"`
}

// grant is one connected client.
type grant struct {
	ClientID string               `json:"client_id"`
	Account  string               `json:"account"`
	LastUsed time.Time            `json:"last_used"`
	Access   map[string]time.Time `json:"access"`  // hash → expiry
	Refresh  map[string]refresh   `json:"refresh"` // by hash
}

type refresh struct {
	Expires time.Time `json:"expires"`
	Used    time.Time `json:"used,omitzero"`
}

type authCode struct {
	authRequest
	account string
	expires time.Time
}

type authRequest struct{ clientID, redirectURI, challenge, state string }

// New returns a server with the state in cfg.StatePath, if there is any.
func New(cfg Config) (*Server, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return nil, fmt.Errorf("base URL %q must be an https origin without a path", cfg.BaseURL)
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	s := &Server{Config: cfg, resource: cfg.BaseURL + cfg.MCPPath, codes: map[string]authCode{}}
	data, err := os.ReadFile(cfg.StatePath)
	if err == nil {
		err = json.Unmarshal(data, &s.state)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read OAuth state: %w", err)
	}
	if s.state.Grants == nil {
		s.state.Grants = map[string]*grant{}
	}
	if len(s.state.Key) == 0 {
		s.state.Key = make([]byte, 32)
		_, _ = rand.Read(s.state.Key) // never fails
		if err := s.save(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// save stores the state. The caller holds s.mu.
func (s *Server) save() error {
	data, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.StatePath, data); err != nil {
		return fmt.Errorf("write OAuth state: %w", err)
	}
	return nil
}

// Handler serves the OAuth endpoints, and passes authorized requests for the MCP
// endpoint on to mcp. Everything else goes to other, without authorization.
func (s *Server) Handler(mcp, other http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+metadataPath, s.serveResourceMetadata)
	mux.HandleFunc("GET "+metadataPath+s.MCPPath, s.serveResourceMetadata)
	mux.HandleFunc("GET "+serverPath, s.serveServerMetadata)
	mux.HandleFunc("POST /register", s.register)
	mux.HandleFunc("GET /authorize", s.authorize)
	mux.HandleFunc("POST /authorize", s.approve)
	mux.HandleFunc("POST /token", s.token)
	mux.Handle(s.MCPPath, s.guard(mcp))
	mux.Handle("/", other)
	return mux
}

func (s *Server) serveResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.resource,
		"authorization_servers":    []string{s.BaseURL},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Albert Heijn",
	})
}

func (s *Server) serveServerMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         s.BaseURL,
		"authorization_endpoint":                         s.BaseURL + "/authorize",
		"token_endpoint":                                 s.BaseURL + "/token",
		"registration_endpoint":                          s.BaseURL + "/register",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"authorization_response_iss_parameter_supported": true,
	})
}

// guard lets a request through if it has the static token or an access token.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		if s.isStatic(token) || s.isStatic(r.URL.Query().Get("token")) {
			next.ServeHTTP(w, r)
			return
		}
		if clientID, ok := s.validAccess(r.Context(), token); ok {
			ctx := context.WithValue(r.Context(), clientHostKey{}, s.clientHost(clientID))
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		challenge := fmt.Sprintf(`Bearer resource_metadata="%s%s%s"`, s.BaseURL, metadataPath, s.MCPPath)
		if token != "" {
			challenge += `, error="invalid_token"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	})
}

type clientHostKey struct{}

// ClientHost returns the host that the client of an authorized request registered for
// its redirects, such as "claude.ai". It is "" for the static token, and for a client
// that registered several hosts.
func ClientHost(ctx context.Context) string {
	host, _ := ctx.Value(clientHostKey{}).(string)
	return host
}

func (s *Server) clientHost(clientID string) string {
	host := ""
	for _, uri := range s.redirectURIs(clientID) {
		u, err := url.Parse(uri)
		if err != nil || host != "" && host != u.Hostname() {
			return ""
		}
		host = u.Hostname()
	}
	return host
}

func (s *Server) isStatic(token string) bool {
	return s.StaticToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.StaticToken)) == 1
}

// validAccess returns the client that an access token was issued to, if the token's
// account is signed in.
func (s *Server) validAccess(ctx context.Context, token string) (clientID string, ok bool) {
	clientID, account := s.grantOf(token)
	return clientID, account != "" && account == s.Account(ctx)
}

// grantOf returns the client and the account that an access token belongs to, or "".
func (s *Server) grantOf(token string) (clientID, account string) {
	h := hash(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.state.Grants {
		if expires, ok := g.Access[h]; ok && time.Now().Before(expires) {
			return g.ClientID, g.Account
		}
	}
	return "", ""
}

// register handles dynamic client registration (RFC 7591). The client ID itself
// holds the signed redirect URIs, so nothing is stored.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON")
		return
	}
	// Some clients also register URIs for their apps, such as cursor://. Leave those
	// out instead of refusing the client; the response tells it what is registered.
	req.RedirectURIs = slices.DeleteFunc(req.RedirectURIs, func(uri string) bool { return len(uri) > 300 || !allowedRedirect(uri) })
	if n := len(req.RedirectURIs); n == 0 || n > 10 {
		s.Logf("refused to register client %.100q: %d usable redirect URIs", req.ClientName, n)
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "no known redirect URI; see the README of ah-mcp")
		return
	}
	payload, err := json.Marshal(req.RedirectURIs)
	if err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid redirect URI")
		return
	}
	id := base64.RawURLEncoding.EncodeToString(payload)
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": id + "." + s.sign(id), "client_id_issued_at": time.Now().Unix(),
		"client_name": req.ClientName, "redirect_uris": req.RedirectURIs,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

func (s *Server) sign(v string) string {
	mac := hmac.New(sha256.New, s.state.Key) // the key never changes
	mac.Write([]byte(v))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// redirectURIs returns the redirect URIs in a client ID, or nil if it is not ours.
func (s *Server) redirectURIs(clientID string) []string {
	id, signature, _ := strings.Cut(clientID, ".")
	if !hmac.Equal([]byte(signature), []byte(s.sign(id))) {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(id)
	var uris []string
	if err != nil || json.Unmarshal(payload, &uris) != nil {
		return nil
	}
	return uris
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// callbacks holds the hosted clients that may connect. They are exact, because any
// other page on these sites could leak a code.
var callbacks = []*regexp.Regexp{
	// Claude: https://claude.com/docs/connectors/building/authentication
	regexp.MustCompile(`^https://claude\.(ai|com)/api/mcp/auth_callback$`),
	// ChatGPT: https://developers.openai.com/plugins/build/auth
	regexp.MustCompile(`^https://chatgpt\.com/(connector_platform_oauth_redirect|connector/oauth/[A-Za-z0-9_-]+)$`),
	// Grok connectors. Not documented; reported by several MCP servers.
	regexp.MustCompile(`^https://grok\.com/connectors-oauth-exchange-code/?$`),
	// Grok Build and Grok Bot: https://docs.grok.com/build/agents-window/mcp
	regexp.MustCompile(`^https://www\.cursor\.com/agents/mcp/oauth/callback$`),
}

// allowedRedirect limits where codes can go: to a known hosted client, or to a
// program on the computer of the browser.
func allowedRedirect(uri string) bool {
	if slices.ContainsFunc(callbacks, func(re *regexp.Regexp) bool { return re.MatchString(uri) }) {
		return true
	}
	u, err := url.Parse(uri)
	return err == nil && u.Scheme == "http" && u.User == nil && u.Fragment == "" && isLoopback(u.Hostname())
}

// matchRedirect compares a redirect URI with a registered one. On loopback any port
// matches (RFC 8252 section 7.3).
func matchRedirect(registered, uri string) bool {
	if registered == uri {
		return true
	}
	a, errA := url.Parse(registered)
	b, errB := url.Parse(uri)
	if errA != nil || errB != nil || a.Scheme != "http" || !isLoopback(a.Hostname()) || a.Hostname() != b.Hostname() {
		return false
	}
	a.Host, b.Host = a.Hostname(), b.Hostname()
	return a.String() == b.String()
}

// parseAuthorize checks an authorization request. It reports errors to the browser,
// or to the client once its redirect URI is known to be good.
func (s *Server) parseAuthorize(w http.ResponseWriter, r *http.Request, v url.Values) (authRequest, bool) {
	req := authRequest{v.Get("client_id"), v.Get("redirect_uri"), v.Get("code_challenge"), v.Get("state")}
	registered := s.redirectURIs(req.clientID)
	if !allowedRedirect(req.redirectURI) || !slices.ContainsFunc(registered, func(uri string) bool { return matchRedirect(uri, req.redirectURI) }) {
		http.Error(w, "Unknown client or redirect URI. Remove the connector and add it again.", http.StatusBadRequest)
		return req, false
	}
	code, description := "", ""
	challenge, err := base64.RawURLEncoding.DecodeString(req.challenge)
	switch {
	case v.Get("response_type") != "code":
		code, description = "unsupported_response_type", "response_type must be code"
	case v.Get("code_challenge_method") != "S256" || err != nil || len(challenge) != sha256.Size:
		code, description = "invalid_request", "an S256 code_challenge is required"
	case !s.validResource(v):
		code, description = "invalid_target", "unknown resource"
	default:
		return req, true
	}
	http.Redirect(w, r, s.redirect(req, "error", code, "error_description", description), http.StatusFound)
	return req, false
}

func (s *Server) validResource(v url.Values) bool {
	for _, resource := range v["resource"] {
		if resource = strings.TrimSuffix(resource, "/"); resource != s.resource && resource != s.BaseURL {
			return false
		}
	}
	return true
}

// redirect returns the client's redirect URI with an authorization response.
func (s *Server) redirect(req authRequest, params ...string) string {
	u, err := url.Parse(req.redirectURI)
	if err != nil {
		return s.BaseURL // not reached: parseAuthorize checked it
	}
	q := u.Query()
	for i := 0; i < len(params); i += 2 {
		q.Set(params[i], params[i+1])
	}
	if req.state != "" {
		q.Set("state", req.state)
	}
	q.Set("iss", s.BaseURL)
	u.RawQuery = q.Encode()
	return u.String()
}

var consentPage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Connect Albert Heijn</title>
<style>body{font-family:system-ui;max-width:460px;margin:60px auto;padding:0 16px;line-height:1.5}
button{font:inherit;padding:10px 18px;border:0;border-radius:8px;background:#0070b8;color:#fff;cursor:pointer}</style></head>
<body><h1>Connect Albert Heijn</h1>
<p><strong>{{.Client}}</strong> wants to use your Albert Heijn account: your shopping list, cart, orders and receipts.</p>
<p>Next you log in to Albert Heijn. The login page is Albert Heijn's, but it reaches you through this private server ({{.Server}}). Continue only if this is your server and you just chose to connect.</p>
<p>Use your password; passkeys do not work here.</p>
<form method="post" action="/authorize">
{{range $name, $value := .Fields}}<input type="hidden" name="{{$name}}" value="{{$value}}">
{{end}}<button>Continue to login</button></form>
</body></html>`))

// authorize shows the page that starts a sign-in.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	req, ok := s.parseAuthorize(w, r, r.URL.Query())
	if !ok {
		return
	}
	csrf := rand.Text()
	if c, err := r.Cookie(csrfCookie); err == nil && len(c.Value) == len(csrf) {
		csrf = c.Value // keeps the page in another tab valid
	}
	http.SetCookie(w, &http.Cookie{
		Name: csrfCookie, Value: csrf, Path: "/authorize", MaxAge: 3600,
		HttpOnly: true, Secure: strings.HasPrefix(s.BaseURL, "https:"), SameSite: http.SameSiteLaxMode,
	})
	fields := map[string]string{"csrf": csrf}
	for _, name := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "resource"} {
		if v := r.URL.Query().Get(name); v != "" {
			fields[name] = v
		}
	}
	redirectURI, _ := url.Parse(req.redirectURI) // checked above
	client := redirectURI.Hostname()
	if isLoopback(client) {
		client = "A program on this computer (" + client + ")"
	}
	server, _ := url.Parse(s.BaseURL) // checked in New
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	_ = consentPage.Execute(w, map[string]any{"Client": client, "Server": server.Host, "Fields": fields})
}

// approve starts the sign-in after the user agreed.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	c, err := r.Cookie(csrfCookie)
	if err != nil || c.Value == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(r.PostForm.Get("csrf"))) != 1 {
		http.Error(w, "This page has expired. Go back to your assistant and connect again.", http.StatusForbidden)
		return
	}
	req, ok := s.parseAuthorize(w, r, r.PostForm)
	if !ok {
		return
	}
	target, err := s.SignIn(func(account string) string { return s.redirect(req, "code", s.newCode(req, account)) })
	if err != nil {
		s.Logf("start sign-in: %v", err)
		http.Error(w, "The login could not be started. Try again in a few minutes.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) newCode(req authRequest, account string) string {
	code := newToken()
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.codes, func(_ string, c authCode) bool { return time.Now().After(c.expires) })
	s.codes[hash(code)] = authCode{req, account, time.Now().Add(codeTTL)}
	return code
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "invalid form")
		return
	}
	v := r.PostForm
	if !s.validResource(v) {
		oauthError(w, http.StatusBadRequest, "invalid_target", "unknown resource")
		return
	}
	switch v.Get("grant_type") {
	case "authorization_code":
		s.exchangeCode(w, v)
	case "refresh_token":
		s.exchangeRefresh(w, v, s.Account(r.Context()))
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "")
	}
}

func (s *Server) exchangeCode(w http.ResponseWriter, v url.Values) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := hash(v.Get("code"))
	code, ok := s.codes[h]
	delete(s.codes, h) // single use
	verifier := sha256.Sum256([]byte(v.Get("code_verifier")))
	switch {
	case !ok || time.Now().After(code.expires),
		v.Get("client_id") != code.clientID,
		v.Has("redirect_uri") && v.Get("redirect_uri") != code.redirectURI,
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(verifier[:])), []byte(code.challenge)) != 1:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the authorization code is not valid")
		return
	}
	for len(s.state.Grants) >= maxGrants {
		oldest := slices.MinFunc(slices.Collect(maps.Keys(s.state.Grants)), func(a, b string) int {
			return s.state.Grants[a].LastUsed.Compare(s.state.Grants[b].LastUsed)
		})
		delete(s.state.Grants, oldest)
	}
	g := &grant{ClientID: code.clientID, Account: code.account, Access: map[string]time.Time{}, Refresh: map[string]refresh{}}
	s.state.Grants[rand.Text()] = g
	s.issue(w, g)
}

func (s *Server) exchangeRefresh(w http.ResponseWriter, v url.Values, account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, now := hash(v.Get("refresh_token")), time.Now()
	for id, g := range s.state.Grants {
		t, ok := g.Refresh[h]
		if !ok || g.ClientID != v.Get("client_id") || g.Account == "" || g.Account != account || now.After(t.Expires) {
			continue
		}
		if !t.Used.IsZero() && now.Sub(t.Used) > retryGrace {
			// A token that was replaced long ago is probably stolen, and it is not
			// known which side has the replacement. So end the connection.
			s.Logf("refresh token reused; disconnecting that client")
			delete(s.state.Grants, id)
			if err := s.save(); err != nil {
				s.Logf("%v", err)
			}
			break
		}
		if t.Used.IsZero() {
			t.Used = now
			g.Refresh[h] = t
		}
		s.issue(w, g)
		return
	}
	oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is not valid")
}

// issue adds new tokens to g and sends them. The caller holds s.mu.
func (s *Server) issue(w http.ResponseWriter, g *grant) {
	now := time.Now()
	access, refreshToken := newToken(), newToken()
	maps.DeleteFunc(g.Access, func(_ string, expires time.Time) bool { return now.After(expires) })
	maps.DeleteFunc(g.Refresh, func(_ string, t refresh) bool { return now.After(t.Expires) })
	var used []string
	for h, t := range g.Refresh {
		if !t.Used.IsZero() {
			used = append(used, h)
		}
	}
	slices.SortFunc(used, func(a, b string) int { return g.Refresh[b].Used.Compare(g.Refresh[a].Used) })
	for _, h := range used[min(len(used), maxUsedRefresh):] {
		delete(g.Refresh, h)
	}
	g.LastUsed = now
	g.Access[hash(access)] = now.Add(accessTTL)
	g.Refresh[hash(refreshToken)] = refresh{Expires: now.Add(refreshTTL)}
	if err := s.save(); err != nil {
		s.Logf("%v", err) // the tokens work until a restart
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": int(accessTTL.Seconds()), "refresh_token": refreshToken,
	})
}

func newToken() string { return rand.Text() + rand.Text() }

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	body := map[string]any{"error": code}
	if description != "" {
		body["error_description"] = description
	}
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
