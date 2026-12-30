package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRebindingGuard(t *testing.T) {
	ts := httptest.NewServer(rebindingGuard("https://ah.example.com", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	defer ts.Close()
	for host, want := range map[string]int{
		"": 200, "localhost:3000": 200, "[::1]:3000": 200, "ah.example.com": 200, "evil.example": 403, "localhost.evil.example": 403,
	} {
		req, _ := http.NewRequest("POST", ts.URL, nil)
		if host != "" {
			req.Host = host
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("host %q: got %d, want %d", host, resp.StatusCode, want)
		}
	}
}

func TestRequireToken(t *testing.T) {
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for name, h := range map[string]http.Handler{"http": requireToken("secret", ok), "sse": requireTokenSSE("secret", ok)} {
		for _, tc := range []struct {
			target, header string
			want           int
		}{
			{"/mcp", "Bearer secret", 200}, {"/mcp?token=secret", "", 200},
			{"/mcp", "", 401}, {"/mcp", "secret", 401}, {"/mcp", "Bearer secre", 401}, {"/mcp?token=", "Bearer ", 401},
			{"/message?sessionId=guess", "", 401}, {"/sse", "", 401},
		} {
			r := httptest.NewRequest("GET", tc.target, nil)
			r.Header.Set("Authorization", tc.header)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Errorf("%s: %s with %q: got %d, want %d", name, tc.target, tc.header, w.Code, tc.want)
			}
		}
	}
}

func TestRequireTokenSSESession(t *testing.T) {
	var h http.Handler
	message := func() int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/message?sessionId=abc", nil))
		return w.Code
	}
	h = requireTokenSSE("secret", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/sse") {
			return
		}
		fmt.Fprint(w, "event: endpoint\ndata: /message?sessionId=abc\r\n\r\n")
		fmt.Fprint(w, "data: sessionId=other\n\n") // from a tool, not the server
		if got := message(); got != 200 {
			t.Errorf("message during the stream: got %d", got)
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/sse?token=secret", nil))
	if got := message(); got != 401 {
		t.Errorf("message after the stream: got %d", got)
	}
}
