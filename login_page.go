package main

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// rewriteLoginResponse intercepts login.ah.nl responses and:
//   - rewrites appie:// Location redirects to localOrigin/callback
//   - strips security headers that block the proxy
//   - sanitizes cookies for HTTP use on localhost
//   - replaces appie:// and login.ah.nl URLs in HTML/JS/JSON bodies
func rewriteLoginResponse(resp *http.Response, localOrigin, targetHost string) error {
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
