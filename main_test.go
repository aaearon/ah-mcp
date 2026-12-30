package main

import (
	"net/http"
	"net/http/httptest"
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
