package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/aaearon/ah-mcp/events"
	"github.com/aaearon/ah-mcp/oauth"
)

type fakeLogin struct {
	blockRefresh chan struct{} // if set, a refresh signals here, and then waits for it
	refreshes    atomic.Int32
	refuse       atomic.Bool // refuse to refresh
}

// startFakeLogin replaces AH by a fake whose login, like the real one, hands out the
// code once in page data. It also points the tokens file to a new place.
func startFakeLogin(t *testing.T) (f *fakeLogin, tokensPath string) {
	f = &fakeLogin{}
	ah := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), loginCookie) {
			t.Error("our cookie was sent to AH")
		}
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/secure/oauth/authorize":
			if r.Header.Get("x-fraud-detection-installation-id") == "" {
				t.Error("authorize request has no installation id")
			}
			http.SetCookie(w, &http.Cookie{Name: "AH", Value: "1", Secure: true})
		case "/login/ingelogd":
			w.Header().Set("Content-Type", "text/x-component")
			_, _ = io.WriteString(w, `NEXT_REDIRECT;replace;appie://login-exit?code=c0de;307;`)
		case "/mobile-auth/v1/auth/token":
			if !strings.Contains(string(body), "c0de") {
				t.Errorf("exchanged %s", body)
			}
			_, _ = io.WriteString(w, `{"access_token":"a","refresh_token":"r0","expires_in":3600}`)
		case "/mobile-auth/v1/auth/token/refresh":
			if f.refuse.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if f.blockRefresh != nil {
				f.blockRefresh <- struct{}{}
				<-f.blockRefresh
			}
			fmt.Fprintf(w, `{"access_token":"a","refresh_token":"r%d","expires_in":3600}`, f.refreshes.Add(1))
		case "/graphql":
			_, _ = io.WriteString(w, `{"data":{"member":{"id":1,"emailAddress":"me@example.com"}}}`)
		default:
			_, _ = io.WriteString(w, "AH page")
		}
	}))
	t.Cleanup(ah.Close)
	oldAPI, oldLogin := ahAPIBase, ahLoginBase
	ahAPIBase, ahLoginBase = ah.URL, ah.URL
	t.Cleanup(func() { ahAPIBase, ahLoginBase = oldAPI, oldLogin })
	tokensPath = filepath.Join(t.TempDir(), "tokens.json")
	t.Setenv("AH_TOKENS_PATH", tokensPath)
	return f, tokensPath
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func startRelay(t *testing.T, tokensPath string) *loginRelay {
	port := freePort(t)
	r := newLoginRelay(fmt.Sprintf("http://127.0.0.1:%d", port), port, acceptLogin(tokensPath, ""))
	t.Cleanup(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.server != nil {
			_ = r.server.Close()
		}
	})
	return r
}

// browser keeps cookies and follows redirects.
type browser struct {
	t *testing.T
	*http.Client
}

func newBrowser(t *testing.T) browser {
	jar, _ := cookiejar.New(nil)
	return browser{t, &http.Client{Jar: jar}}
}

func (b browser) get(url string) (int, string) {
	b.t.Helper()
	resp, err := b.Get(url)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestLoginRelay(t *testing.T) {
	_, tokens := startFakeLogin(t)
	r := startRelay(t, tokens)
	loginURL, done, err := r.begin(nil)
	if err != nil {
		t.Fatal(err)
	}

	stranger := newBrowser(t)
	for _, path := range []string{"/", "/login", "/callback?code=stolen", "/start/guess"} {
		if status, body := stranger.get(r.host + path); status != 404 {
			t.Errorf("without the login URL, %s answers %d %q", path, status, body)
		}
	}

	b := newBrowser(t)
	if status, _ := b.get(loginURL); status != 200 {
		t.Fatalf("login URL: %d", status)
	}
	b.get(r.host + "/login/ingelogd")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !IsAuthenticated(tokens) || currentAccount(context.Background(), tokens) != "1" {
		t.Error("tokens were not saved with their account")
	}
	if status, page := b.get(r.host + "/login/ingelogd"); status != 200 || !strings.Contains(page, "Login successful") {
		t.Errorf("browser ends on %d %q", status, page)
	}
	key := strings.TrimPrefix(loginURL, r.host+loginStartPath)
	r.end(key)
	if _, err := http.Get(loginURL); err == nil {
		t.Error("the relay still listens after the last login")
	}
}

func TestLoginRelayReportsFailure(t *testing.T) {
	_, tokens := startFakeLogin(t)
	r := startRelay(t, tokens)
	r.accept = func(context.Context, *tokenFile) error { return errors.New("no") }
	loginURL, done, err := r.begin(func(string) string { t.Error("login went on"); return "" })
	if err != nil {
		t.Fatal(err)
	}
	b := newBrowser(t)
	b.get(loginURL)
	b.get(r.host + "/login/ingelogd")
	if err := <-done; err == nil {
		t.Error("no error")
	}
	if status, page := b.get(r.host + "/callback"); status != 403 || !strings.Contains(page, "Login failed") {
		t.Errorf("browser ends on %d %q", status, page)
	}
}

func TestRefresh(t *testing.T) {
	f, tokens := startFakeLogin(t)
	ctx := context.Background()
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "old", RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error)
	for range 10 {
		go func() { errs <- RefreshIfNeeded(ctx, tokens) }()
	}
	for range 10 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if n := f.refreshes.Load(); n != 1 {
		t.Errorf("refreshed %d times at once", n)
	}

	f.refuse.Store(true)
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "old", RefreshToken: "dead", MemberID: "1"}); err != nil {
		t.Fatal(err)
	}
	if currentAccount(ctx, tokens) != "" {
		t.Error("a refused refresh token counts as logged in")
	}
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "a", RefreshToken: "new"}); err != nil {
		t.Fatal(err)
	}
	if !IsAuthenticated(tokens) {
		t.Error("a new login does not count")
	}
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "a", RefreshToken: "new", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got := subscriberAccount(ctx, tokens); got != unknownAccount || currentAccount(ctx, tokens) != "" {
		t.Errorf("a login without a member ID has account %q", got)
	}
}

// startConnectable starts a server like that of main, with mcpHandler behind OAuth.
func startConnectable(t *testing.T, tokens string, mcpHandler http.Handler) (string, *loginRelay) {
	var handler http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	relay := newLoginRelay(ts.URL, 0, acceptLogin(tokens, "")) // on the address of the MCP server
	auth, err := oauth.New(oauth.Config{
		BaseURL: ts.URL, MCPPath: "/mcp", StatePath: filepath.Join(t.TempDir(), "oauth.json"), StaticToken: "static", Logf: t.Logf,
		SignIn:  func(complete func(string) string) (string, error) { u, _, err := relay.begin(complete); return u, err },
		Account: func(ctx context.Context) string { return currentAccount(ctx, tokens) },
	})
	if err != nil {
		t.Fatal(err)
	}
	handler = auth.Handler(mcpHandler, relay)
	return ts.URL, relay
}

// approve agrees on the consent page, which leads to the AH login.
func (b browser) approve(baseURL, authorizeURL string) {
	b.t.Helper()
	_, page := b.get(authorizeURL)
	form := url.Values{}
	for _, m := range regexp.MustCompile(`name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		form.Set(m[1], strings.NewReplacer("&#43;", "+", "&amp;", "&").Replace(m[2]))
	}
	resp, err := b.PostForm(baseURL+"/authorize", form)
	if err != nil {
		b.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/secure/oauth/authorize" {
		b.t.Fatalf("consent leads to %d %s", resp.StatusCode, resp.Request.URL)
	}
}

// login finishes the AH login, and returns the link back to the client.
func (b browser) login(relay *loginRelay) *url.URL {
	b.t.Helper()
	b.get(relay.host + "/login/ingelogd")
	_, page := b.get(relay.host + "/login/ingelogd")
	m := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		b.t.Fatalf("no way back to the client in %q", page)
	}
	callback, err := url.Parse(strings.ReplaceAll(m[1], "&amp;", "&"))
	if err != nil {
		b.t.Fatal(err)
	}
	return callback
}

// TestConnect connects like claude.ai does, with the OAuth client of mcp-go: from a
// 401, through discovery, registration, consent and the AH login, to a tool call.
func TestConnect(t *testing.T) {
	f, tokens := startFakeLogin(t)

	mcpServer := server.NewMCPServer("test", "1")
	mcpServer.AddTool(mcp.NewTool("hello"), func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("hi"), nil
	})
	baseURL, relay := startConnectable(t, tokens, server.NewStreamableHTTPServer(mcpServer, server.WithEndpointPath("/mcp")))

	ctx := context.Background()
	store := client.NewMemoryTokenStore()
	c, err := client.NewOAuthStreamableHttpClient(baseURL+"/mcp", client.OAuthConfig{
		RedirectURI: "http://localhost:3118/callback", PKCEEnabled: true, TokenStore: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	initialize := func() error {
		if err := c.Start(ctx); err != nil {
			return err
		}
		_, err := c.Initialize(ctx, mcp.InitializeRequest{})
		return err
	}
	err = initialize()
	if !client.IsOAuthAuthorizationRequiredError(err) {
		t.Fatalf("got %v, want a request to authorize", err)
	}
	oauthClient := client.GetOAuthHandler(err)
	if err := oauthClient.RegisterClient(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	verifier, _ := client.GenerateCodeVerifier()
	authorizeURL, err := oauthClient.GetAuthorizationURL(ctx, "the-state", client.GenerateCodeChallenge(verifier))
	if err != nil {
		t.Fatal(err)
	}

	b := newBrowser(t)
	b.approve(baseURL, authorizeURL)
	if _, page := b.get(baseURL + "/r1NL1DA-S/any/path"); page != "AH page" {
		t.Errorf("the login page cannot load its files: %q", page)
	}
	if status, _ := b.get(baseURL + "/mcp"); status != 401 {
		t.Errorf("during a login, /mcp answers %d", status)
	}
	if status, _ := newBrowser(t).get(baseURL + "/login"); status != 404 {
		t.Errorf("a stranger gets %d from the login page", status)
	}
	callback := b.login(relay)
	if callback.Host != "localhost:3118" {
		t.Fatalf("got %v", callback)
	}
	if err := oauthClient.ProcessAuthorizationCallback(ctx, callback.Query(), verifier); err != nil {
		t.Fatal(err)
	}
	if err := initialize(); err != nil {
		t.Fatal(err)
	}
	call := mcp.CallToolRequest{}
	call.Params.Name = "hello"
	if _, err := c.CallTool(ctx, call); err != nil {
		t.Fatal(err)
	}

	// The end of the AH login asks the client to connect again.
	f.refuse.Store(true)
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "old", RefreshToken: "dead2", MemberID: "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CallTool(ctx, call); err == nil {
		t.Error("the tool still answers without an AH login")
	}
}

// TestChatGPTDialect connects a client with ChatGPT's redirect URI, and one with the
// static token, to the same MCP server.
func TestChatGPTDialect(t *testing.T) {
	_, tokens := startFakeLogin(t)
	eventServer := events.NewServer(events.Config{
		Types: []events.Type{{Name: "test.event"}}, Webhooks: true, Dialect: eventsDialect, Logf: t.Logf,
		Account: func(ctx context.Context) string { return subscriberAccount(ctx, tokens) },
	})
	mcpServer := server.NewStreamableHTTPServer(server.NewMCPServer("test", "1"), server.WithEndpointPath("/mcp"))
	baseURL, relay := startConnectable(t, tokens, eventServer.HTTP("/mcp", mcpServer))

	decode := func(resp *http.Response, err error, v any) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatal(err)
		}
	}
	const redirectURI = "https://chatgpt.com/connector/oauth/abc"
	var client struct {
		ID string `json:"client_id"`
	}
	resp, err := http.Post(baseURL+"/register", "application/json", strings.NewReader(`{"redirect_uris":["`+redirectURI+`"]}`))
	decode(resp, err, &client)
	verifier := strings.Repeat("v", 43)
	challenge := sha256.Sum256([]byte(verifier))
	b := newBrowser(t)
	b.approve(baseURL, baseURL+"/authorize?"+url.Values{
		"client_id": {client.ID}, "redirect_uri": {redirectURI}, "response_type": {"code"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}.Encode())
	callback := b.login(relay)
	if callback.Host != "chatgpt.com" {
		t.Fatalf("got %v", callback)
	}
	var token struct {
		Access string `json:"access_token"`
	}
	resp, err = http.PostForm(baseURL+"/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {callback.Query().Get("code")}, "code_verifier": {verifier}, "client_id": {client.ID},
	})
	decode(resp, err, &token)

	type answer struct {
		Result struct {
			Capabilities map[string]any
			Events       []struct{ Delivery []string }
		}
	}
	call := func(token, version, method, params string) (a answer) {
		t.Helper()
		req, _ := http.NewRequest("POST", baseURL+"/mcp", strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		if version != "" {
			req.Header.Set("Mcp-Protocol-Version", version)
			req.Header.Set("Mcp-Method", method)
		}
		resp, err := http.DefaultClient.Do(req)
		decode(resp, err, &a)
		return a
	}
	const modern = "2026-07-28"
	for token, want := range map[string]string{token.Access: "[webhook]", "static": "[poll push webhook]"} {
		if a := call(token, "", "events/list", `{}`); len(a.Result.Events) != 1 || fmt.Sprint(a.Result.Events[0].Delivery) != want {
			t.Errorf("got %+v, want %s", a, want)
		}
		for name, a := range map[string]answer{
			"initialize": call(token, "", "initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"1"}}`),
			"server/discover": call(token, modern, "server/discover", `{"_meta":{"io.modelcontextprotocol/protocolVersion":"`+modern+
				`","io.modelcontextprotocol/clientInfo":{"name":"x","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}`),
		} {
			if a.Result.Capabilities["events"] == nil {
				t.Errorf("%s: got %+v", name, a)
			}
		}
	}
}
