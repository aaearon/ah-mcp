package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func loginResponse(path, contentType, body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	return &http.Response{
		StatusCode: 200,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    &http.Request{URL: &url.URL{Path: path}},
	}
}

func TestSniffAuthCode(t *testing.T) {
	for name, tc := range map[string]struct {
		resp *http.Response
		want string
	}{
		"location header":        {loginResponse("/login", "", "", http.Header{"Location": {"appie://login-exit?code=abc"}}), "abc"},
		"next redirect header":   {loginResponse("/login/ingelogd", "text/x-component", "", http.Header{"X-Action-Redirect": {"appie://login-exit?code=a%2Fb;push"}}), "a/b"},
		"rsc body":               {loginResponse("/login/ingelogd", "text/x-component", `1:E{"digest":"NEXT_REDIRECT;replace;appie://login-exit?state=x&code=abc;307;"}`, nil), "abc"},
		"json-escaped ampersand": {loginResponse("/login/ingelogd", "text/x-component", `"appie://login-exit?state=x\u0026code=abc"`, nil), "abc"},
		"ingelogd.json":          {loginResponse("/_next/data/x/ingelogd.json", "application/json", `{"pageProps":{"__N_REDIRECT":"appie:\/\/login-exit?code=abc"}}`, nil), "abc"},
		"script without a code":  {loginResponse("/_next/app.js", "application/javascript", `"appie://login-exit?code="+c`, nil), ""},
		"unrelated page":         {loginResponse("/login", "text/html", "<html></html>", nil), ""},
	} {
		got, err := sniffAuthCode(tc.resp)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

func TestSniffAuthCodeKeepsBody(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte("payload"))
	_ = gz.Close()
	resp := loginResponse("/login/ingelogd", "text/x-component", buf.String(), http.Header{"Content-Encoding": {"gzip"}})
	if _, err := sniffAuthCode(resp); err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "payload" || resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("body %q, encoding %q", body, resp.Header.Get("Content-Encoding"))
	}
}

func TestNewInstallationID(t *testing.T) {
	id := newInstallationID()
	if !regexp.MustCompile(`^[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}$`).MatchString(id) {
		t.Errorf("%q is not an uppercase UUID", id)
	}
	if id == newInstallationID() {
		t.Error("ids repeat")
	}
}
