package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// recordedRequest is a request that a tool sent to AH.
type recordedRequest struct {
	Method, Path string // Path has no query string, except in fakeAHLists
	Body         string
}

// startFakeAH starts a fake AH and returns a client for it. handler must be safe for
// concurrent requests.
func startFakeAH(t *testing.T, handler http.HandlerFunc) *appie.Client {
	t.Helper()
	GlobalCache.Invalidate("") // it would answer with products of another test
	t.Cleanup(func() { GlobalCache.Invalidate("") })
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(ts.Close)
	return appie.New(appie.WithBaseURL(ts.URL))
}

// loggedIn returns the dependencies of a server that is logged in with c.
func loggedIn(c *appie.Client) Deps {
	return Deps{
		GetClient:       func() (*appie.Client, error) { return c, nil },
		IsAuthenticated: func() bool { return true },
		RefreshIfNeeded: func(context.Context) error { return nil },
	}
}

func serverWithTools(c *appie.Client) *server.MCPServer {
	s := server.NewMCPServer("test", "test")
	Register(s, loggedIn(c))
	return s
}

// fakeAH is the usual way to test a tool. handle gets one request at a time and
// returns the status and the JSON body of AH's answer.
func fakeAH(t *testing.T, handle func(r recordedRequest) (int, string)) (*server.MCPServer, *[]recordedRequest) {
	t.Helper()
	return serializedAH(t, func(r *http.Request) string { return r.URL.Path }, handle)
}

// fakeAHLists is fakeAH, but the recorded paths include the query string.
func fakeAHLists(t *testing.T, handle func(r recordedRequest) (int, string)) (*server.MCPServer, *[]recordedRequest) {
	t.Helper()
	return serializedAH(t, func(r *http.Request) string { return r.URL.RequestURI() }, handle)
}

func serializedAH(t *testing.T, path func(*http.Request) string, handle func(r recordedRequest) (int, string)) (*server.MCPServer, *[]recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recordedRequest
	c := startFakeAH(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		rec := recordedRequest{r.Method, path(r), string(body)}
		reqs = append(reqs, rec)
		status, resp := handle(rec)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	})
	return serverWithTools(c), &reqs
}

// ordersAH is fakeAH for tests of concurrency: handle must be safe for concurrent use.
func ordersAH(t *testing.T, handle func(r recordedRequest) (int, string)) (*server.MCPServer, func() []recordedRequest) {
	t.Helper()
	c, reqs := recordingClient(t, handle)
	return serverWithTools(c), reqs
}

func recordingClient(t *testing.T, handle func(r recordedRequest) (int, string)) (*appie.Client, func() []recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recordedRequest
	c := startFakeAH(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec := recordedRequest{r.Method, r.URL.Path, string(body)}
		mu.Lock()
		reqs = append(reqs, rec)
		mu.Unlock()
		status, resp := handle(rec)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	})
	return c, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reqs)
	}
}

// callTool calls a tool and returns the text of the answer, and whether it is an error.
func callTool(t *testing.T, s *server.MCPServer, name string, args map[string]any) (string, bool) {
	t.Helper()
	tool := s.GetTool(name)
	if tool == nil {
		t.Fatalf("tool %s is not registered", name)
	}
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := tool.Handler(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(mcp.TextContent).Text, res.IsError
}

// TestConfirm checks that a tool with a confirm argument does nothing without it.
func TestConfirm(t *testing.T) {
	s, reqs := fakeAH(t, func(recordedRequest) (int, string) { return 200, `{}` })
	found := 0
	for name, tool := range s.ListTools() {
		if tool.Tool.InputSchema.Properties["confirm"] == nil {
			continue
		}
		found++
		for _, confirm := range []any{nil, "", "no", true} {
			args := map[string]any{"list_id": "l", "offer_ids": []any{"1"}, "confirm": confirm}
			if text, isErr := callTool(t, s, name, args); !isErr || !strings.Contains(text, "confirm") || len(*reqs) != 0 {
				t.Errorf("%s with confirm=%v: %d requests, %q", name, confirm, len(*reqs), text)
			}
		}
	}
	if found < 4 {
		t.Errorf("found only %d tools with confirm", found)
	}
}
