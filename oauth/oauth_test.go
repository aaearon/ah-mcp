package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const (
	base     = "https://mcp.example.com"
	callback = "https://claude.ai/api/mcp/auth_callback"
	verifier = "a-verifier-that-is-long-enough-for-the-specification"
)

type fixture struct {
	t        *testing.T
	s        *Server
	h        http.Handler
	account  string
	complete func(string) string
	host     string // ClientHost of the last request to the MCP endpoint
}

func newFixture(t *testing.T, statePath string) *fixture {
	f := &fixture{t: t, account: "me"}
	s, err := New(Config{
		BaseURL: base, MCPPath: "/mcp", StatePath: statePath, StaticToken: "static", Logf: t.Logf,
		SignIn: func(complete func(string) string) (string, error) {
			f.complete = complete
			return "https://login.example.com/start", nil
		},
		Account: func(context.Context) string { return f.account },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	f.h = s.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.host = ClientHost(r.Context())
		w.WriteHeader(http.StatusTeapot)
	}), http.NotFoundHandler())
	return f
}

func (f *fixture) do(method, target, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, base+target, strings.NewReader(body))
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func (f *fixture) mcp(token string) int {
	return f.do("POST", "/mcp", "{}", "Authorization", "Bearer "+token).Code
}

func (f *fixture) register(redirectURI string) (string, int) {
	body, _ := json.Marshal(map[string]any{"redirect_uris": []string{redirectURI}, "client_name": "x"})
	w := f.do("POST", "/register", string(body))
	var resp struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return resp.ClientID, w.Code
}

func challengeOf(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (f *fixture) request(redirectURI string) url.Values {
	f.t.Helper()
	id, status := f.register(redirectURI)
	if status != http.StatusCreated {
		f.t.Fatalf("register: %d", status)
	}
	return url.Values{
		"client_id": {id}, "redirect_uri": {redirectURI}, "response_type": {"code"}, "state": {"s&t"},
		"code_challenge": {challengeOf(verifier)}, "code_challenge_method": {"S256"}, "resource": {base + "/mcp"},
	}
}

// connect does everything up to the authorization code.
func (f *fixture) connect(v url.Values) string {
	f.t.Helper()
	page := f.do("GET", "/authorize?"+v.Encode(), "")
	if page.Code != 200 {
		f.t.Fatalf("authorize: %d %s", page.Code, page.Body)
	}
	cookie := page.Result().Cookies()[0]
	form := url.Values{"csrf": {cookie.Value}}
	for k, x := range v {
		form[k] = x
	}
	w := f.do("POST", "/authorize", form.Encode(), "Content-Type", "application/x-www-form-urlencoded", "Cookie", cookie.Name+"="+cookie.Value)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "https://login.example.com/start" {
		f.t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	u, err := url.Parse(f.complete(f.account))
	if err != nil || !strings.HasPrefix(u.String(), v.Get("redirect_uri")+"?") || u.Query().Get("state") != "s&t" || u.Query().Get("iss") != base {
		f.t.Fatalf("redirect: %v %v", u, err)
	}
	return u.Query().Get("code")
}

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Error   string `json:"error"`
}

func (f *fixture) token(v url.Values) tokens {
	w := f.do("POST", "/token", v.Encode(), "Content-Type", "application/x-www-form-urlencoded")
	var got tokens
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if (w.Code == 200) != (got.Error == "") {
		f.t.Errorf("status %d with %+v", w.Code, got)
	}
	return got
}

func codeGrant(v url.Values, code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "client_id": v["client_id"], "redirect_uri": v["redirect_uri"]}
}

func refreshGrant(v url.Values, token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": v["client_id"]}
}

func TestDiscovery(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "s"))
	w := f.do("POST", "/mcp", "{}")
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") != `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp"` {
		t.Errorf("got %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	_ = json.Unmarshal(f.do("GET", "/.well-known/oauth-protected-resource/mcp", "").Body.Bytes(), &resource)
	if resource.Resource != base+"/mcp" || len(resource.Servers) != 1 || resource.Servers[0] != base {
		t.Errorf("got %+v", resource)
	}
	var meta map[string]any
	_ = json.Unmarshal(f.do("GET", "/.well-known/oauth-authorization-server", "").Body.Bytes(), &meta)
	if meta["issuer"] != base || meta["registration_endpoint"] != base+"/register" {
		t.Errorf("got %v", meta)
	}
}

func TestGuard(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "s"))
	v := f.request(callback)
	tok := f.token(codeGrant(v, f.connect(v)))
	for token, want := range map[string]int{tok.Access: 418, "static": 418, "": 401, "nope": 401, tok.Refresh: 401} {
		if got := f.mcp(token); got != want {
			t.Errorf("token %q: got %d, want %d", token, got, want)
		}
	}
	if got := f.do("POST", "/mcp?token="+tok.Access, "{}").Code; got != 401 {
		t.Errorf("access token in the URL: got %d", got)
	}
	f.account = "other" // someone else logs in, and connects a client
	other := f.token(codeGrant(v, f.connect(v)))
	if got := f.mcp(other.Access); got != 418 {
		t.Errorf("other account: got %d", got)
	}
	if got := f.mcp(tok.Access); got != 401 {
		t.Errorf("client of the previous account: got %d", got)
	}
	f.account = "me"
	if got := f.mcp(other.Access); got != 401 {
		t.Errorf("client of the other account reaches this one: got %d", got)
	}
	if got := f.token(refreshGrant(v, other.Refresh)); got.Error != "invalid_grant" {
		t.Errorf("client of the other account reaches this one: got %+v", got)
	}
	f.account = ""
	if got := f.mcp(tok.Access); got != 401 {
		t.Errorf("after the AH login ended: got %d", got)
	}
	if got := f.token(refreshGrant(v, tok.Refresh)); got.Error != "invalid_grant" {
		t.Errorf("after the AH login ended: got %+v", got)
	}
	if got := f.mcp("static"); got != 418 {
		t.Errorf("static token after the AH login ended: got %d", got)
	}
}

func TestClientHost(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "s"))
	for uri, want := range map[string]string{
		"https://chatgpt.com/connector/oauth/x": "chatgpt.com", callback: "claude.ai", "http://localhost:1/callback": "localhost",
	} {
		v := f.request(uri)
		if f.mcp(f.token(codeGrant(v, f.connect(v))).Access); f.host != want {
			t.Errorf("%s: got host %q", uri, f.host)
		}
	}
	if f.mcp("static"); f.host != "" {
		t.Errorf("static token: got host %q", f.host)
	}
	w := f.do("POST", "/register", `{"redirect_uris":["https://chatgpt.com/connector/oauth/x","`+callback+`"]}`)
	var client struct {
		ID string `json:"client_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &client)
	if host := f.s.clientHost(client.ID); host != "" {
		t.Errorf("client of two hosts: got %q", host)
	}
}

func TestRegisterLimitsRedirects(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "s"))
	for uri, ok := range map[string]bool{
		callback: true, "https://claude.com/api/mcp/auth_callback": true, "http://localhost/callback": true, "http://127.0.0.1:8/cb": true,
		"https://chatgpt.com/connector_platform_oauth_redirect": true, "https://chatgpt.com/connector/oauth/aB3_-x": true,
		"https://grok.com/connectors-oauth-exchange-code/": true, "https://www.cursor.com/agents/mcp/oauth/callback": true,
		"https://chatgpt.com/": false, "https://chatgpt.com/connector/oauth/x/../../y": false, "https://chatgpt.com/connector/oauth/": false,
		"https://grok.com/other": false, "https://grokXcom/connectors-oauth-exchange-code/": false, "cursor://anysphere.cursor-mcp/oauth/callback": false,
		"https://claude.ai/other": false, callback + "?x=1": false, callback + "\n": false,
		"https://evil.example/": false, "https://claude.ai.evil.example/": false, "https://claude.ai@evil.example/": false,
		"http://claude.ai/": false, "javascript:alert(1)": false, "https://claude.ai:444/": false, "http://localhost.evil.example/": false, "": false,
	} {
		if _, status := f.register(uri); (status == http.StatusCreated) != ok {
			t.Errorf("%s: got %d", uri, status)
		}
	}
}

func TestRegisterLeavesOutUnknownRedirects(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "s"))
	w := f.do("POST", "/register", `{"redirect_uris":["cursor://anysphere.cursor-mcp/oauth/callback","https://www.cursor.com/agents/mcp/oauth/callback"]}`)
	var got struct {
		RedirectURIs []string `json:"redirect_uris"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 201 || len(got.RedirectURIs) != 1 || got.RedirectURIs[0] != "https://www.cursor.com/agents/mcp/oauth/callback" {
		t.Errorf("got %d %v", w.Code, got)
	}
}

func TestAuthorizeRejects(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "s"))
	good := f.request(callback)
	with := func(k, v string) string {
		c := url.Values{}
		for k, x := range good {
			c[k] = x
		}
		c.Set(k, v)
		return "/authorize?" + c.Encode()
	}
	for _, target := range []string{
		with("client_id", "x"), with("client_id", good.Get("client_id")+"x"),
		with("redirect_uri", "https://claude.ai/other"), with("redirect_uri", "https://evil.example/"),
	} {
		if w := f.do("GET", target, ""); w.Code != 400 || w.Header().Get("Location") != "" {
			t.Errorf("%s: got %d to %q, want an error page", target, w.Code, w.Header().Get("Location"))
		}
	}
	for target, want := range map[string]string{
		with("code_challenge_method", "plain"): "invalid_request", with("code_challenge", ""): "invalid_request",
		with("response_type", "token"): "unsupported_response_type", with("resource", "https://other.example/mcp"): "invalid_target",
	} {
		u, _ := url.Parse(f.do("GET", target, "").Header().Get("Location"))
		if u.Host != "claude.ai" || u.Query().Get("error") != want {
			t.Errorf("%s: got %v, want %s", target, u, want)
		}
	}
	if w := f.do("POST", "/authorize", good.Encode(), "Content-Type", "application/x-www-form-urlencoded"); w.Code != 403 || f.complete != nil {
		t.Errorf("approval without the consent page: got %d", w.Code)
	}
	// A client on this computer may use any port.
	local := f.request("http://localhost/callback")
	local.Set("redirect_uri", "http://localhost:54321/callback")
	if f.connect(local) == "" {
		t.Error("no code for a loopback client")
	}
}

func TestCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, filepath.Join(t.TempDir(), "s"))
		v := f.request(callback)
		for name, change := range map[string]func(url.Values){
			"wrong verifier": func(g url.Values) { g.Set("code_verifier", "x") },
			"other client":   func(g url.Values) { g.Set("client_id", f.request("http://localhost/x").Get("client_id")) },
			"other redirect": func(g url.Values) { g.Set("redirect_uri", "https://claude.ai/x") },
			"expired":        func(url.Values) { time.Sleep(codeTTL + time.Second) },
		} {
			g := codeGrant(v, f.connect(v))
			change(g)
			if got := f.token(g); got.Error != "invalid_grant" {
				t.Errorf("%s: got %+v", name, got)
			}
		}
		g := codeGrant(v, f.connect(v))
		if got := f.token(g); got.Error != "" {
			t.Fatal(got)
		}
		if got := f.token(g); got.Error != "invalid_grant" {
			t.Errorf("second use: got %+v", got)
		}
	})
}

func TestRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s")
		f := newFixture(t, path)
		v := f.request(callback)
		first := f.token(codeGrant(v, f.connect(v)))
		time.Sleep(accessTTL + time.Second)
		if got := f.mcp(first.Access); got != 401 {
			t.Errorf("expired access token: got %d", got)
		}

		second := f.token(refreshGrant(v, first.Refresh))
		retry := f.token(refreshGrant(v, first.Refresh)) // the client refreshed twice at once
		f = newFixture(t, path)                          // the server restarts
		for _, tok := range []tokens{second, retry} {
			if got := f.mcp(tok.Access); got != 418 {
				t.Errorf("new access token: got %d", got)
			}
		}
		third := f.token(refreshGrant(v, second.Refresh))
		if third.Error != "" {
			t.Fatal(third)
		}
		if got := f.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {third.Refresh}, "client_id": {"other"}}); got.Error != "invalid_grant" {
			t.Errorf("other client: got %+v", got)
		}

		time.Sleep(retryGrace + time.Second)
		if got := f.token(refreshGrant(v, first.Refresh)); got.Error != "invalid_grant" {
			t.Errorf("reuse: got %+v", got)
		}
		if got := f.mcp(third.Access); got != 401 {
			t.Errorf("after the reuse of an old refresh token: got %d", got)
		}

		data, err := os.ReadFile(path)
		info, _ := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 || strings.Contains(string(data), third.Refresh) {
			t.Errorf("state file: %v, mode %v", err, info.Mode())
		}
	})
}

func TestNewNeedsHTTPS(t *testing.T) {
	for baseURL, ok := range map[string]bool{
		"https://mcp.example.com": true, "https://mcp.example.com/": true, "http://localhost:3000": true,
		"http://mcp.example.com": false, "https://mcp.example.com/x": false, "": false,
	} {
		if _, err := New(Config{BaseURL: baseURL, StatePath: filepath.Join(t.TempDir(), "s")}); (err == nil) != ok {
			t.Errorf("%q: got %v", baseURL, err)
		}
	}
}
