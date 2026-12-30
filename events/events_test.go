package events

import (
	"bufio"
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// source is an event type that counts up: state n means that events 1..n happened.
type source struct {
	mu  sync.Mutex
	n   int
	err error
	age time.Duration

	next    time.Duration
	account string
	// during runs in a check, after the state was read.
	during func(*source)
}

func (s *source) set(f func(*source)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

func (s *source) eventType() Type {
	return Type{
		Name: "test.counted", Interval: 10 * time.Millisecond,
		InputSchema: map[string]any{"type": "object"}, PayloadSchema: map[string]any{"type": "object"},
		ParseArgs: func(raw json.RawMessage) (json.RawMessage, error) {
			if string(raw) != "{}" {
				return nil, errors.New("no arguments expected")
			}
			return raw, nil
		},
		Check: func(_ context.Context, _ json.RawMessage, prev State) (Result, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.err != nil {
				return Result{}, s.err
			}
			res := Result{State: State{"n": strconv.Itoa(s.n)}, Next: s.next}
			if s.during != nil {
				s.during(s)
			}
			if prev == nil {
				return res, nil
			}
			old, _ := strconv.Atoi(prev["n"])
			for i := old + 1; i <= s.n; i++ {
				res.Changes = append(res.Changes, Change{Key: "n", Value: strconv.Itoa(i), Time: time.Now().Add(-s.age), Data: map[string]any{"i": i}})
			}
			return res, nil
		},
	}
}

// config returns the configuration of a server for src.
func (s *source) config(t *testing.T) Config {
	return Config{
		Types: []Type{s.eventType()},
		Logf:  t.Logf,
		Account: func(context.Context) string {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.account
		},
		Dialect: func(ctx context.Context) Dialect {
			d, _ := ctx.Value(dialectKey{}).(Dialect)
			return d
		},
	}
}

func withWebhooks(c *Config) { c.Webhooks = true }

func testServer(t *testing.T, options ...func(*Config)) (*Server, *source) {
	src := &source{account: "me"}
	cfg := src.config(t)
	for _, option := range options {
		option(&cfg)
	}
	return NewServer(cfg), src
}

// dialectKey is the context key for the X-Dialect header, which stands for the
// authentication that tells clients apart.
type dialectKey struct{}

var openAI = []string{"X-Dialect", string(OpenAI)}

// message is any JSON-RPC message that the server sends.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		EventID   string         `json:"eventId"`
		Data      map[string]int `json:"data"`
		Cursor    string         `json:"cursor"`
		Truncated bool           `json:"truncated"`
		Error     *Error         `json:"error"`
		Meta      map[string]any `json:"_meta"`
	} `json:"params"`
	Result map[string]any `json:"result"`
	Error  *Error         `json:"error"`
}

func post(t *testing.T, url, body string, header ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func rpc(t *testing.T, url, method, params string, header ...string) message {
	t.Helper()
	var m message
	resp := post(t, url, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params), header...)
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func httpServer(t *testing.T, s *Server) string {
	return httpServerWith(t, s, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "next:%s", body)
	})
}

func httpServerWith(t *testing.T, s *Server, next http.HandlerFunc) string {
	h := s.HTTP("/mcp", next)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), dialectKey{}, Dialect(r.Header.Get("X-Dialect")))
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(func() { ts.CloseClientConnections(); ts.Close() })
	return ts.URL + "/mcp"
}

func TestHTTPPassesOtherRequestsOn(t *testing.T) {
	s, _ := testServer(t)
	url := httpServer(t, s)
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, `not json`, `[]`,
		`{"jsonrpc":"2.0","id":1,"method":"x","params":"` + strings.Repeat("a", maxRequestBody) + `"}`,
	} {
		got, _ := io.ReadAll(post(t, url, body).Body)
		if string(got) != "next:"+body {
			t.Errorf("request of %d bytes was not passed on intact", len(body))
		}
	}
}

func TestList(t *testing.T) {
	for _, tc := range []struct {
		webhooks bool
		header   []string
		want     string
	}{
		{false, nil, "[poll push]"},
		{true, nil, "[poll push webhook]"},
		{true, openAI, "[webhook]"},
	} {
		s, _ := testServer(t, func(c *Config) { c.Webhooks = tc.webhooks })
		events := rpc(t, httpServer(t, s), "events/list", `{}`, tc.header...).Result["events"].([]any)
		if got := fmt.Sprint(events[0].(map[string]any)["delivery"]); got != tc.want {
			t.Errorf("webhooks %v, %v: delivery %s, want %s", tc.webhooks, tc.header, got, tc.want)
		}
	}
}

func TestPoll(t *testing.T) {
	s, src := testServer(t)
	url := httpServer(t, s)
	poll := func(cursor any, extra string) map[string]any {
		t.Helper()
		c, _ := json.Marshal(cursor)
		m := rpc(t, url, "events/poll", fmt.Sprintf(`{"name":"test.counted","cursor":%s%s}`, c, extra))
		if m.Error != nil {
			t.Fatal(m.Error)
		}
		return m.Result
	}
	ids := func(r map[string]any) (ids []string) {
		for _, e := range r["events"].([]any) {
			ids = append(ids, e.(map[string]any)["eventId"].(string))
		}
		return ids
	}

	start := poll(nil, "")
	if len(ids(start)) != 0 || start["truncated"] != false {
		t.Fatalf("a new subscription starts now, got %v", start)
	}
	src.set(func(s *source) { s.n = 3 })
	all := poll(start["cursor"], "")
	if len(ids(all)) != 3 || all["hasMore"] != false {
		t.Fatalf("got %v", all)
	}
	first := poll(start["cursor"], `,"maxEvents":2`)
	if len(ids(first)) != 2 || first["hasMore"] != true {
		t.Fatalf("got %v", first)
	}
	rest := poll(first["cursor"], "")
	if got := append(ids(first), ids(rest)...); fmt.Sprint(got) != fmt.Sprint(ids(all)) {
		t.Errorf("event IDs differ between polls: %v and %v", got, ids(all))
	}
	if again := poll(rest["cursor"], ""); len(ids(again)) != 0 {
		t.Errorf("events were repeated: %v", again)
	}
	if bad := poll("nonsense", ""); bad["truncated"] != true || bad["cursor"] == "" || len(ids(bad)) != 0 {
		t.Errorf("unusable cursor: got %v", bad)
	}
	for next, want := range map[time.Duration]time.Duration{
		0: 10 * time.Millisecond, time.Second: minNext, 2 * time.Hour: 2 * time.Hour, 48 * time.Hour: maxNext,
	} {
		src.set(func(s *source) { s.next = next })
		if got := poll(nil, "")["nextPollMs"]; got != float64(want.Milliseconds()) {
			t.Errorf("next check in %v: got %v ms, want %v", next, got, want)
		}
	}
	src.set(func(s *source) { s.age = time.Hour })
	if old := poll(start["cursor"], `,"maxAgeMs":60000`); old["truncated"] != true || len(ids(old)) != 0 {
		t.Errorf("maxAgeMs: got %v", old)
	}
}

func TestErrors(t *testing.T) {
	s, src := testServer(t)
	url := httpServer(t, s)
	for _, tc := range []struct {
		method, params string
		code           int
	}{
		{"events/poll", `{"name":"nope"}`, codeNotFound},
		{"events/poll", `{"name":"test.counted","arguments":{"x":1}}`, codeInvalidParams},
		{"events/stream", `{"name":"nope"}`, codeNotFound},
		{"events/subscribe", `{"name":"test.counted"}`, codeForbidden},
		{"events/nope", `{}`, codeMethodNotFound},
	} {
		if m := rpc(t, url, tc.method, tc.params); m.Error == nil || m.Error.Code != tc.code {
			t.Errorf("%s %s: got %v, want %d", tc.method, tc.params, m.Error, tc.code)
		}
	}
	src.set(func(s *source) { s.err = ErrForbidden })
	if m := rpc(t, url, "events/poll", `{"name":"test.counted"}`); m.Error == nil || m.Error.Code != codeForbidden {
		t.Errorf("logged out: got %v", m.Error)
	}
	src.set(func(s *source) { s.err = errors.New("secret detail") })
	if m := rpc(t, url, "events/poll", `{"name":"test.counted"}`); m.Error == nil || m.Error.Code != codeInternal || strings.Contains(fmt.Sprint(m.Error), "secret") {
		t.Errorf("upstream error: got %v", m.Error)
	}
}

func TestRoutingHeaders(t *testing.T) {
	s, _ := testServer(t)
	url := httpServer(t, s)
	body := `{"jsonrpc":"2.0","id":1,"method":"events/poll","params":{"name":"test.counted","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	version := []string{"Mcp-Protocol-Version", "2026-07-28", "Mcp-Method", "events/poll"}
	for _, tc := range []struct {
		header []string
		want   int
	}{
		{append(version, "Mcp-Name", "test.counted"), 200},
		{append(version, "Mcp-Name", "=?base64?"+base64.StdEncoding.EncodeToString([]byte("test.counted"))+"?="), 200},
		{append(version, "Mcp-Name", "other"), 400},
		{version, 400},
		{nil, 400},
	} {
		if resp := post(t, url, body, tc.header...); resp.StatusCode != tc.want {
			t.Errorf("%v: got %d, want %d", tc.header, resp.StatusCode, tc.want)
		}
	}
}

func next(t *testing.T, messages <-chan message, method string) message {
	t.Helper()
	select {
	case m := <-messages:
		if m.Method != method {
			t.Fatalf("got %+v, want %s", m, method)
		}
		return m
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s", method)
	}
	return message{}
}

// checkStream runs through the life of a subscription in push mode.
func checkStream(t *testing.T, src *source, messages <-chan message, id any) {
	t.Helper()
	next(t, messages, "notifications/events/active")
	src.set(func(s *source) { s.n = 2 })
	for i := 1; i <= 2; i++ {
		m := next(t, messages, "notifications/events/event")
		if m.Params.Data["i"] != i || m.Params.Cursor == "" || m.Params.Meta[subscriptionIDKey] != id {
			t.Errorf("event %d: got %+v", i, m.Params)
		}
	}
	src.set(func(s *source) { s.err = errors.New("down") })
	if m := next(t, messages, "notifications/events/error"); m.Params.Error.Code != codeInternal {
		t.Errorf("got %+v", m.Params.Error)
	}
	src.set(func(s *source) { s.err = ErrForbidden })
	for {
		m := <-messages
		if m.Method == "notifications/events/error" {
			continue // more than one check can fail
		}
		if m.Method != "notifications/events/terminated" || m.Params.Error.Code != codeForbidden {
			t.Fatalf("got %+v, want terminated", m)
		}
		break
	}
	if m := next(t, messages, ""); m.Result["resultType"] != "complete" {
		t.Errorf("got %+v, want the final result", m)
	}
}

func TestStreamHTTP(t *testing.T) {
	s, src := testServer(t)
	resp := post(t, httpServer(t, s), `{"jsonrpc":"2.0","id":"s1","method":"events/stream","params":{"name":"test.counted"}}`)
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("got %s", ct)
	}
	messages := make(chan message, 100)
	go func() {
		for sc := bufio.NewScanner(resp.Body); sc.Scan(); {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var m message
				_ = json.Unmarshal([]byte(data), &m)
				messages <- m
			}
		}
	}()
	checkStream(t, src, messages, "s1")
}

func TestStreamHeartbeatAndLimit(t *testing.T) {
	s, _ := testServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.minHeartbeat = 50 * time.Millisecond
	s.streams.Store(maxStreams)
	raw := json.RawMessage(`{"name":"test.counted","heartbeatMs":1}`)
	if e := s.stream(ctx, json.RawMessage("1"), raw, nil); e == nil || e.Code != codeResourceExhausted {
		t.Errorf("got %v", e)
	}
	s.streams.Store(0)
	start := time.Now()
	e := s.stream(ctx, json.RawMessage("1"), raw, func(v any) error {
		n := v.(notification)
		if n.Method == "notifications/events/active" {
			if got := n.Params.(map[string]any)["heartbeatMs"]; got != s.minHeartbeat.Milliseconds() {
				t.Errorf("granted %v", got)
			}
		}
		if n.Method == "notifications/events/heartbeat" {
			if d := time.Since(start); d < s.minHeartbeat || n.Params.(map[string]any)["cursor"] == "" {
				t.Errorf("heartbeat after %v: %+v", d, n)
			}
			return io.ErrClosedPipe // the client is gone
		}
		return nil
	})
	if e != nil || s.streams.Load() != 0 {
		t.Errorf("got %v, %d streams left", e, s.streams.Load())
	}
}

func TestStdio(t *testing.T) {
	s, src := testServer(t)
	inR, in := io.Pipe()
	outR, out := io.Pipe()
	done := make(chan error, 1)
	go func() {
		// The MCP server behind the events: it echoes each line, in two writes.
		done <- s.Stdio(context.Background(), inR, out, func(_ context.Context, r io.Reader, w io.Writer) error {
			for sc := bufio.NewScanner(r); sc.Scan(); {
				_, _ = w.Write(sc.Bytes())
				_, _ = w.Write([]byte("\n"))
			}
			return nil
		})
	}()
	messages := make(chan message, 100)
	go func() {
		for sc := bufio.NewScanner(outR); sc.Scan(); {
			var m message
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Errorf("broken line %q", sc.Text())
			}
			messages <- m
		}
	}()
	send := func(line string) { fmt.Fprintln(in, line) }

	send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	next(t, messages, "tools/list")
	send(`{"jsonrpc":"2.0","id":2,"method":"events/list"}`)
	if m := next(t, messages, ""); m.Result["events"] == nil {
		t.Errorf("got %+v", m)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":99}}`) // not a stream
	next(t, messages, "notifications/cancelled")

	const stream = `{"jsonrpc":"2.0","id":7,"method":"events/stream","params":{"name":"test.counted"}}`
	send(stream)
	next(t, messages, "notifications/events/active")
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	for deadline := time.Now().Add(5 * time.Second); s.streams.Load() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("cancelling did not end the stream")
		}
	}
	send(strings.Replace(stream, "7", "8", 1))
	checkStream(t, src, messages, 8.0)

	_ = in.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running after the end of the input")
	}
}

var testSecret = []byte("0123456789abcdef0123456789abcdef")

// receiver is a webhook endpoint that verifies signatures like a real one.
type receiver struct {
	url    string
	client *http.Client
	bodies chan map[string]any
	mu     sync.Mutex
	status int // answer to deliveries
	mute   bool
}

func (r *receiver) set(f func(*receiver)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f(r)
}

func newReceiver(t *testing.T, s *Server) *receiver {
	r := &receiver{bodies: make(chan map[string]any, 100), status: 200}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		id, ts := req.Header.Get("webhook-id"), req.Header.Get("webhook-timestamp")
		if want := sign(testSecret, id, ts, body); !hmac.Equal([]byte(want), []byte(strings.Fields(req.Header.Get("webhook-signature"))[0])) {
			t.Errorf("bad signature on %s", body)
		}
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		m["webhook-id"], m["sub"] = id, req.Header.Get("X-MCP-Subscription-Id")
		r.mu.Lock()
		status, mute := r.status, r.mute
		r.mu.Unlock()
		if m["type"] == "verification" && !mute {
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": m["challenge"]})
		} else {
			w.WriteHeader(status)
		}
		r.bodies <- m
	}))
	t.Cleanup(ts.Close)
	r.url = ts.URL
	r.client = ts.Client()
	r.attach(s)
	return r
}

// attach makes s trust the receiver.
func (r *receiver) attach(s *Server) {
	s.webhooks.client = r.client
	s.webhooks.backoff = []time.Duration{time.Millisecond, time.Millisecond}
}

// quiet fails if a delivery arrives.
func (r *receiver) quiet(t *testing.T) {
	t.Helper()
	select {
	case m := <-r.bodies:
		t.Errorf("unexpected delivery: %v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

func (r *receiver) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case m := <-r.bodies:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
	}
	return nil
}

func subscribeParams(url string, extra string) string {
	return fmt.Sprintf(`{"name":"test.counted","delivery":{"mode":"webhook","url":%q,"secret":"whsec_%s"}%s}`,
		url, base64.StdEncoding.EncodeToString(testSecret), extra)
}

func TestWebhook(t *testing.T) {
	s, src := testServer(t, withWebhooks)
	r := newReceiver(t, s)
	url := httpServer(t, s)

	sub := rpc(t, url, "events/subscribe", subscribeParams(r.url, ""))
	if sub.Error != nil {
		t.Fatal(sub.Error)
	}
	id := sub.Result["id"]
	if m := r.next(t); m["type"] != "verification" || m["sub"] != id {
		t.Fatalf("got %v, want verification first", m)
	}

	// A failed delivery is retried as the same message.
	r.set(func(r *receiver) { r.status = 503 })
	src.set(func(s *source) { s.n = 1 })
	first := r.next(t)
	r.set(func(r *receiver) { r.status = 200 })
	again := r.next(t)
	if first["eventId"] == nil || first["webhook-id"] != again["webhook-id"] || first["eventId"] != again["eventId"] || first["sub"] != id {
		t.Errorf("retry differs: %v and %v", first, again)
	}

	// A refresh keeps the subscription, needs no new verification and returns a
	// cursor that is not behind what was delivered.
	for len(r.bodies) > 0 {
		<-r.bodies // the status may have changed only after the second attempt
	}
	time.Sleep(50 * time.Millisecond)
	refresh := rpc(t, url, "events/subscribe", subscribeParams(r.url, `,"ttlMs":1`)).Result
	if refresh["id"] != id || refresh["deliveryStatus"] == nil {
		t.Errorf("got %v", refresh)
	}
	if expires, _ := time.Parse(time.RFC3339, refresh["refreshBefore"].(string)); time.Until(expires) > minTTL {
		t.Errorf("ttlMs was ignored: %v", expires)
	}
	src.set(func(s *source) { s.n = 2 })
	second := r.next(t)
	if second["data"].(map[string]any)["i"] != 2.0 {
		t.Errorf("got %v", second)
	}

	// Losing access ends the subscription.
	src.set(func(s *source) { s.err = ErrForbidden })
	if m := r.next(t); m["type"] != "terminated" {
		t.Errorf("got %v", m)
	}
	time.Sleep(50 * time.Millisecond)
	if m := rpc(t, url, "events/unsubscribe", subscribeParams(r.url, "")); m.Error == nil || m.Error.Code != codeNotFound {
		t.Errorf("the subscription still exists: %+v", m)
	}

	// Resuming from a cursor replays what came after it.
	src.set(func(s *source) { s.err = nil })
	cursor, _ := json.Marshal(first["cursor"])
	resumed := rpc(t, url, "events/subscribe", subscribeParams(r.url, `,"cursor":`+string(cursor)))
	if m := r.next(t); m["eventId"] != second["eventId"] {
		t.Errorf("resumed %+v, got %v, want %v", resumed.Result, m, second)
	}
	if m := rpc(t, url, "events/unsubscribe", subscribeParams(r.url, "")); m.Error != nil {
		t.Error(m.Error)
	}
	src.set(func(s *source) { s.n = 9 })
	r.quiet(t)
}

func TestWebhookRejects(t *testing.T) {
	s, _ := testServer(t, withWebhooks)
	r := newReceiver(t, s)
	url := httpServer(t, s)
	r.set(func(r *receiver) { r.mute = true })
	for name, tc := range map[string]struct {
		params string
		code   int
	}{
		"endpoint without echo": {subscribeParams(r.url, ""), codeCallbackEndpoint},
		"http":                  {subscribeParams("http://example.com/", ""), codeInvalidParams},
		"credentials":           {subscribeParams("https://a:b@example.com/", ""), codeInvalidParams},
		"no delivery":           {`{"name":"test.counted"}`, codeInvalidParams},
		"short secret":          {`{"name":"test.counted","delivery":{"url":"https://example.com","secret":"whsec_YWJj"}}`, codeInvalidParams},
		"other mode":            {strings.Replace(subscribeParams(r.url, ""), `"webhook"`, `"push"`, 1), codeUnsupported},
	} {
		if m := rpc(t, url, "events/subscribe", tc.params); m.Error == nil || m.Error.Code != tc.code {
			t.Errorf("%s: got %v, want %d", name, m.Error, tc.code)
		}
	}
	if len(s.webhooks.subs) != 0 {
		t.Error("a rejected subscription was kept")
	}

	// The real client refuses the receiver, which listens on loopback.
	r.set(func(r *receiver) { r.mute = false })
	s.webhooks.client = newCallbackClient()
	if m := rpc(t, url, "events/subscribe", subscribeParams(r.url, "")); m.Error == nil || m.Error.Data["reason"] != "connection_refused" {
		t.Errorf("loopback callback: got %+v", m)
	}
}

func TestWebhookExpires(t *testing.T) {
	s, _ := testServer(t, withWebhooks)
	r := newReceiver(t, s)
	rpc(t, httpServer(t, s), "events/subscribe", subscribeParams(r.url, ""))
	h := s.webhooks
	h.mu.Lock()
	for _, w := range h.subs {
		w.Expires = time.Now()
		w.expiry.Reset(0)
	}
	h.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subs) != 0 {
		t.Error("the subscription outlived its TTL")
	}
}

func TestRequirePublic(t *testing.T) {
	for address, ok := range map[string]bool{
		"8.8.8.8:443": true, "[2606:4700::1111]:443": true,
		"127.0.0.1:443": false, "10.1.2.3:443": false, "192.168.1.1:443": false, "169.254.169.254:443": false,
		"100.64.0.1:443": false, "0.0.0.0:443": false, "[::1]:443": false, "[fd00::1]:443": false, "[fe80::1%eth0]:443": false,
		"[::ffff:127.0.0.1]:443": false, "[64:ff9b::7f00:1]:443": false,
	} {
		if err := requirePublic(address); (err == nil) != ok {
			t.Errorf("%s: got %v", address, err)
		}
	}
}

// The example of the Standard Webhooks specification.
func TestSign(t *testing.T) {
	secret, _ := base64.StdEncoding.DecodeString("MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	got := sign(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`))
	if want := "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
