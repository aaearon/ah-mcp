package events

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCapability(t *testing.T) {
	const (
		result  = `{"jsonrpc":"2.0","id":12345678901234567890,"result":{"capabilities":{"tools":{}},"n":1.10}}`
		changed = `{"id":12345678901234567890,"jsonrpc":"2.0","result":{"capabilities":{"events":{},"tools":{}},"n":1.10}}`
		rpcErr  = `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"no"}}`
		log     = "event: message\ndata: {\"method\":\"notifications/message\"}\n\n"
	)
	for name, tc := range map[string]struct {
		method, contentType string
		status              int
		body, want          string
	}{
		"initialize":       {"initialize", "application/json", 200, result, changed},
		"discover":         {"server/discover", "application/json", 200, result, changed},
		"SSE":              {"initialize", "text/event-stream", 200, log + "data: " + result + "\n\n", log + "data: " + changed + "\n\n"},
		"error":            {"initialize", "application/json", 400, rpcErr, rpcErr},
		"no JSON":          {"initialize", "text/plain", 500, "oops\n", "oops\n"},
		"no body":          {"initialize", "text/plain", 202, "", ""},
		"null":             {"initialize", "application/json", 200, `{"result":{"capabilities":null}}`, `{"result":{"capabilities":null}}`},
		"already there":    {"initialize", "application/json", 200, `{"result":{"capabilities":{"events":{"x":1}}}}`, `{"result":{"capabilities":{"events":{"x":1}}}}`},
		"any other method": {"tools/list", "application/json", 200, result, result},
	} {
		for _, declareLength := range []bool{true, false} {
			s, _ := testServer(t, withWebhooks)
			url := httpServerWith(t, s, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.Header().Set("Mcp-Session-Id", "s")
				if declareLength {
					w.Header().Set("Content-Length", fmt.Sprint(len(tc.body)))
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
				w.(http.Flusher).Flush()
			})
			resp := post(t, url, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q}`, tc.method))
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != tc.want {
				t.Errorf("%s: got %q, %v, want %q", name, body, err, tc.want)
			}
			if resp.StatusCode != tc.status || resp.Header.Get("Content-Type") != tc.contentType || resp.Header.Get("Mcp-Session-Id") != "s" {
				t.Errorf("%s: got %d %v", name, resp.StatusCode, resp.Header)
			}
		}
	}
}

func TestCapabilityNeedsWebhooks(t *testing.T) {
	s, _ := testServer(t)
	const body = `{"jsonrpc":"2.0","id":1,"result":{"capabilities":{}}}`
	url := httpServerWith(t, s, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
	if got, _ := io.ReadAll(post(t, url, `{"id":1,"method":"initialize"}`).Body); string(got) != body {
		t.Errorf("got %s", got)
	}
}

// Other methods stream, so they must reach the client before the handler returns.
func TestOtherMethodsAreNotBuffered(t *testing.T) {
	s, _ := testServer(t, withWebhooks)
	release := make(chan struct{})
	url := httpServerWith(t, s, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-release
	})
	resp := post(t, url, `{"id":1,"method":"tools/call"}`)
	got := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, got); err != nil || !strings.HasPrefix("first", string(got)) {
		t.Errorf("got %q, %v", got, err)
	}
	close(release)
}
