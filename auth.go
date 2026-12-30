package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// AH hosts; variables so that tests can point them at a fake.
var (
	ahAPIBase   = "https://api.ah.nl"
	ahLoginBase = "https://login.ah.nl"
)

const (
	ahClientID       = "appie-ios"
	ahClientVersion  = "9.28"
	ahUserAgent      = "Appie/9.28 (iPhone17,3; iPhone; CPU OS 26_1 like Mac OS X)"
	tokenRefreshBuf  = 60 * time.Second
)

// tokenFile is the on-disk format — matches appie-go's internal config type
// so that appie.NewWithConfig can load tokens written by our OAuth flow.
type tokenFile struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	MemberID     string    `json:"member_id,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
}

// tokenResponse matches the AH OAuth token API response.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	MemberID     string `json:"member_id,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
}

// refreshMu serialises token refreshes: AH may accept a refresh token only once.
var refreshMu sync.Mutex

// rejectedRefreshToken is the last refresh token that AH refused. It counts as
// logged out. The token stays on disk, in case AH was wrong.
var rejectedRefreshToken atomic.Pointer[string]

// TokensPath returns the path for storing OAuth tokens.
// Override with AH_TOKENS_PATH env var; otherwise uses XDG-compliant location.
func TokensPath() string {
	if p := os.Getenv("AH_TOKENS_PATH"); p != "" {
		return p
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		configDir = os.TempDir()
	}
	return filepath.Join(configDir, "ah-mcp", "tokens.json")
}

// LoadTokens reads tokens from disk. Returns nil (no error) if file does not exist.
func LoadTokens(path string) (*tokenFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read tokens: %w", err)
	}
	var tf tokenFile
	if err := json.Unmarshal(data, &tf); err != nil {
		return nil, fmt.Errorf("parse tokens: %w", err)
	}
	return &tf, nil
}

// SaveTokens writes tokens atomically (temp file + rename) with mode 0600.
func SaveTokens(path string, tf *tokenFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create token dir: %w", err)
	}
	data, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal tokens: %w", err)
	}
	// Write to temp file in same directory, then rename for atomicity.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("write temp tokens: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename tokens: %w", err)
	}
	return nil
}

// IsAuthenticated returns true if a refresh token is stored on disk that AH has not
// refused.
func IsAuthenticated(path string) bool {
	tf, err := LoadTokens(path)
	if err != nil || tf == nil {
		return false
	}
	rejected := rejectedRefreshToken.Load()
	return tf.RefreshToken != "" && (rejected == nil || *rejected != tf.RefreshToken)
}

// RefreshIfNeeded refreshes the access token if it expires within tokenRefreshBuf.
// Saves updated tokens on success.
func RefreshIfNeeded(ctx context.Context, path string) error {
	refreshMu.Lock()
	defer refreshMu.Unlock()
	tf, err := LoadTokens(path)
	if err != nil {
		return fmt.Errorf("load tokens for refresh: %w", err)
	}
	if tf == nil || tf.RefreshToken == "" {
		return fmt.Errorf("no refresh token available")
	}

	if !tf.ExpiresAt.IsZero() && time.Until(tf.ExpiresAt) > tokenRefreshBuf {
		return nil // still valid
	}

	reqBody := map[string]string{
		"clientId":     ahClientID,
		"refreshToken": tf.RefreshToken,
	}
	var tok tokenResponse
	if err := doAHPost(ctx, "/mobile-auth/v1/auth/token/refresh", reqBody, &tok); err != nil {
		var statusErr *ahStatusError
		if errors.As(err, &statusErr) && statusErr.status == http.StatusUnauthorized {
			rejectedRefreshToken.Store(&tf.RefreshToken)
		}
		return fmt.Errorf("refresh token: %w", err)
	}

	tf.AccessToken = tok.AccessToken
	tf.RefreshToken = tok.RefreshToken
	if tok.ExpiresIn > 0 {
		tf.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	if err := SaveTokens(path, tf); err != nil {
		return err
	}
	_, err = ReloadClient() // the client in use still has the old token
	return err
}

// exchangeCode exchanges an auth code for tokens.
func exchangeCode(ctx context.Context, code string) (*tokenFile, error) {
	reqBody := map[string]string{
		"clientId": ahClientID,
		"code":     code,
	}
	var tok tokenResponse
	if err := doAHPost(ctx, "/mobile-auth/v1/auth/token", reqBody, &tok); err != nil {
		return nil, fmt.Errorf("exchange code: %w", err)
	}

	tf := &tokenFile{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		MemberID:     tok.MemberID,
	}
	if tok.ExpiresIn > 0 {
		tf.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	return tf, nil
}

// ahStatusError is an error response of the AH API.
type ahStatusError struct {
	status int
	body   string
}

func (e *ahStatusError) Error() string { return fmt.Sprintf("AH API error %d: %s", e.status, e.body) }

// doAHPost posts JSON to an AH API path and decodes the response into result.
func doAHPost(ctx context.Context, path string, body, result any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ahAPIBase+path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", ahUserAgent)
	req.Header.Set("x-client-name", ahClientID)
	req.Header.Set("x-client-version", ahClientVersion)
	req.Header.Set("x-application", "AHWEBSHOP")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return &ahStatusError{resp.StatusCode, string(respBody)}
	}
	if result != nil {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// rewriteOAuthResponse intercepts login.ah.nl responses and:
//   - rewrites appie:// Location redirects to localOrigin/callback
//   - strips security headers that block the proxy
//   - sanitizes cookies for HTTP use on localhost
//   - replaces appie:// and login.ah.nl URLs in HTML/JS/JSON bodies
func rewriteOAuthResponse(resp *http.Response, localOrigin, targetHost string) error {
	// Intercept server-side redirects to appie://
	loc := resp.Header.Get("Location")
	if strings.HasPrefix(loc, "appie://") {
		u, err := url.Parse(loc)
		if err != nil {
			return fmt.Errorf("parse appie URL %q: %w", loc, err)
		}
		resp.Header.Set("Location", fmt.Sprintf("%s/callback?%s", localOrigin, u.Query().Encode()))
		return nil
	}
	if strings.Contains(loc, targetHost) {
		resp.Header.Set("Location", strings.ReplaceAll(loc, "https://"+targetHost, localOrigin))
	}

	// Strip security headers that would break the proxy
	resp.Header.Del("Content-Security-Policy")
	resp.Header.Del("Strict-Transport-Security")
	resp.Header.Del("X-Frame-Options")

	// Sanitize cookies: strip Secure/SameSite/Domain so they work over HTTP
	if cookies := resp.Header.Values("Set-Cookie"); len(cookies) > 0 {
		resp.Header.Del("Set-Cookie")
		for _, c := range cookies {
			resp.Header.Add("Set-Cookie", sanitizeCookie(c))
		}
	}

	// Only rewrite bodies for text content types
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/html") &&
		!strings.Contains(ct, "javascript") &&
		!strings.Contains(ct, "json") &&
		!strings.Contains(ct, "text/x-component") {
		return nil
	}

	body, err := readBody(resp)
	if err != nil {
		return err
	}
	body = bytes.ReplaceAll(body, []byte("appie://login-exit"), []byte(localOrigin+"/callback"))
	body = bytes.ReplaceAll(body, []byte("https://"+targetHost), []byte(localOrigin))

	setBody(resp, body)
	return nil
}

// setBody replaces the body of resp with already decoded bytes.
func setBody(resp *http.Response, body []byte) {
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
}

// newInstallationID returns a random uppercase UUID, the format of the app's
// installation id.
func newInstallationID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%X-%X-%X-%X-%X", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// appieRedirectRe matches an appie://login-exit redirect and its query, also with
// JSON-escaped slashes and ampersands.
var appieRedirectRe = regexp.MustCompile(`appie:(?:\\?/){2}login-exit\?((?:[^"'\s;<>\\]|\\u0026)*)`)

// sniffAuthCode returns the authorization code from an appie:// redirect in the
// headers of resp, or in its body if that is page data (JSON or a React Server
// Component), or "" if there is none. The body stays readable.
func sniffAuthCode(resp *http.Response) (string, error) {
	for _, values := range resp.Header {
		for _, v := range values {
			if code := authCodeIn(v); code != "" {
				return code, nil
			}
		}
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/x-component") && !strings.Contains(ct, "json") {
		return "", nil
	}
	body, err := readBody(resp)
	if err != nil {
		return "", err
	}
	setBody(resp, body)
	return authCodeIn(string(body)), nil
}

func authCodeIn(s string) string {
	m := appieRedirectRe.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	q, err := url.ParseQuery(strings.ReplaceAll(m[1], `\u0026`, "&"))
	if err != nil {
		return ""
	}
	return q.Get("code")
}

// sanitizeCookie strips Secure, SameSite, and Domain from a Set-Cookie value.
func sanitizeCookie(cookie string) string {
	parts := strings.Split(cookie, ";")
	out := parts[:1]
	for _, p := range parts[1:] {
		attr := strings.ToLower(strings.TrimSpace(p))
		if attr == "secure" ||
			strings.HasPrefix(attr, "samesite") ||
			strings.HasPrefix(attr, "domain") {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, ";")
}

// readBody reads and returns the response body, handling gzip encoding.
func readBody(resp *http.Response) ([]byte, error) {
	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		reader = gz
	}
	data, err := io.ReadAll(reader)
	resp.Body.Close()
	return data, err
}
