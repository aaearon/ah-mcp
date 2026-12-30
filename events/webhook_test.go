package events

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestDialects subscribes two clients, one of each dialect, to the same events.
func TestDialects(t *testing.T) {
	for _, tc := range []struct {
		dialect Dialect
		codes   map[string]int
	}{
		{Current, map[string]int{"callback": -32027, "event": -32023, "mode": -32026, "limit": -32025, "forbidden": -32024, "params": -32602}},
		{OpenAI, map[string]int{"callback": -32015, "event": -32011, "mode": -32014, "limit": -32013, "forbidden": -32012, "params": -32602}},
	} {
		t.Run("dialect "+string(tc.dialect), func(t *testing.T) {
			// Its own server: that remembers which callback URLs are verified, and a
			// receiver can get the port of an earlier one.
			s, src := testServer(t, withWebhooks)
			url := httpServer(t, s)
			r := newReceiver(t, s)
			call := func(method, params string) message {
				t.Helper()
				return rpc(t, url, method, params, "X-Dialect", string(tc.dialect))
			}
			wantError := func(name, method, params string) {
				t.Helper()
				if m := call(method, params); m.Error == nil || m.Error.Code != tc.codes[name] {
					t.Errorf("%s: got %+v, want %d", name, m.Error, tc.codes[name])
				}
			}

			r.set(func(r *receiver) { r.mute = true })
			wantError("callback", "events/subscribe", subscribeParams(r.url, ""))
			r.next(t)
			r.set(func(r *receiver) { r.mute = false })
			wantError("event", "events/subscribe", strings.Replace(subscribeParams(r.url, ""), "test.counted", "nope", 1))
			wantError("mode", "events/subscribe", strings.Replace(subscribeParams(r.url, ""), `"webhook"`, `"push"`, 1))
			wantError("params", "events/subscribe", `{"name":"test.counted"}`)
			src.set(func(s *source) { s.account = "" })
			wantError("forbidden", "events/subscribe", subscribeParams(r.url, ""))
			src.set(func(s *source) { s.account = "me" })
			s.webhooks.mu.Lock()
			for i := range maxWebhooks {
				s.webhooks.subs[fmt.Sprint(i)] = nil
			}
			s.webhooks.mu.Unlock()
			wantError("limit", "events/subscribe", subscribeParams(r.url, ""))
			s.webhooks.mu.Lock()
			clear(s.webhooks.subs)
			s.webhooks.mu.Unlock()

			if m := call("events/subscribe", subscribeParams(r.url, "")); m.Error != nil {
				t.Fatal(m.Error)
			}
			if m := r.next(t); m["type"] != "verification" || !strings.HasPrefix(m["webhook-id"].(string), "msg_verification_") {
				t.Errorf("got %v", m)
			}
			r.set(func(r *receiver) { r.status = 503 })
			src.set(func(s *source) { s.n = 1 })
			first := r.next(t)
			r.set(func(r *receiver) { r.status = 200 })
			retry := r.next(t)
			if first["webhook-id"] != retry["webhook-id"] {
				t.Errorf("webhook-id changed from %v to %v", first["webhook-id"], retry["webhook-id"])
			}
			if same := first["webhook-id"] == first["eventId"]; same != (tc.dialect == OpenAI) {
				t.Errorf("webhook-id %v, eventId %v", first["webhook-id"], first["eventId"])
			}
			time.Sleep(50 * time.Millisecond)
			for len(r.bodies) > 0 {
				<-r.bodies // a third attempt, if the status changed late
			}

			src.set(func(s *source) { s.err = ErrForbidden })
			if tc.dialect == OpenAI {
				r.quiet(t)
			} else if m := r.next(t); m["type"] != "terminated" {
				t.Errorf("got %v", m)
			}
			time.Sleep(50 * time.Millisecond)
			m := call("events/unsubscribe", subscribeParams(r.url, ""))
			if tc.dialect == OpenAI && (m.Error != nil || m.Result == nil) {
				t.Errorf("unsubscribe is not idempotent: %+v", m.Error)
			}
			if tc.dialect == Current && (m.Error == nil || m.Error.Code != codeNotFound) {
				t.Errorf("unknown subscription: got %+v", m)
			}
		})
	}
}

func TestGap(t *testing.T) {
	for _, dialect := range []Dialect{Current, OpenAI} {
		var mu sync.Mutex
		gap := false
		s, _ := testServer(t, withWebhooks, func(c *Config) {
			check := c.Types[0].Check
			c.Types[0].Check = func(ctx context.Context, args json.RawMessage, prev State) (Result, error) {
				res, err := check(ctx, args, prev)
				mu.Lock()
				defer mu.Unlock()
				res.Gap, gap = gap && prev != nil, gap && prev == nil
				return res, err
			}
		})
		r := newReceiver(t, s)
		rpc(t, httpServer(t, s), "events/subscribe", subscribeParams(r.url, ""), "X-Dialect", string(dialect))
		r.next(t) // verification
		mu.Lock()
		gap = true
		mu.Unlock()
		if dialect == OpenAI {
			r.quiet(t)
		} else if m := r.next(t); m["type"] != "gap" || m["cursor"] == nil {
			t.Errorf("got %v", m)
		}
	}
}

// restart ends s as a crash would, and returns a new server on the same file.
func restart(t *testing.T, s *Server, r *receiver, options ...func(*Config)) *Server {
	h := s.webhooks
	h.mu.Lock()
	cfg := s.Config
	s.WebhookFile = "" // stops saving
	for _, w := range h.subs {
		w.stop()
		w.expiry.Stop()
	}
	h.mu.Unlock()
	for _, option := range options {
		option(&cfg)
	}
	fresh := &Server{Config: cfg}
	fresh.webhooks = newWebhooks(fresh)
	r.attach(fresh)
	fresh.webhooks.resume()
	return fresh
}

func subscriptions(s *Server) int {
	s.webhooks.mu.Lock()
	defer s.webhooks.mu.Unlock()
	return len(s.webhooks.subs)
}

func TestRestart(t *testing.T) {
	for _, dialect := range []Dialect{Current, OpenAI} {
		var mu sync.Mutex
		var logs strings.Builder
		path := filepath.Join(t.TempDir(), "webhooks.json")
		s, src := testServer(t, withWebhooks, func(c *Config) {
			c.WebhookFile = path
			c.Logf = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				fmt.Fprintf(&logs, format+"\n", args...)
			}
		})
		r := newReceiver(t, s)
		header := []string{"X-Dialect", string(dialect)}
		sub := rpc(t, httpServer(t, s), "events/subscribe", subscribeParams(r.url, ""), header...)
		if sub.Error != nil {
			t.Fatal(sub.Error)
		}
		if granted, _ := time.Parse(time.RFC3339, sub.Result["refreshBefore"].(string)); time.Until(granted) < maxTTL-time.Minute {
			t.Errorf("granted until %v by default", granted)
		}
		r.next(t) // verification
		src.set(func(s *source) { s.n = 1 })
		first := r.next(t)
		time.Sleep(50 * time.Millisecond) // the cursor is stored after the answer
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("got %v, %v", info, err)
		}

		s = restart(t, s, r)
		src.set(func(s *source) { s.n = 2 })
		second := r.next(t)
		if second["data"].(map[string]any)["i"] != 2.0 || second["sub"] != first["sub"] {
			t.Errorf("after the restart: got %v, want event 2", second)
		}
		if same := second["webhook-id"] == second["eventId"]; same != (dialect == OpenAI) {
			t.Errorf("the dialect did not survive: %v", second)
		}
		r.quiet(t)

		// The endpoint stays verified, and the client can refresh.
		refresh := rpc(t, httpServer(t, s), "events/subscribe", subscribeParams(r.url, ""), header...)
		if refresh.Error != nil || refresh.Result["id"] != sub.Result["id"] || refresh.Result["deliveryStatus"] == nil {
			t.Errorf("refresh: got %+v", refresh)
		}
		r.quiet(t)

		// An event that happens while the server is down is not lost.
		s = restart(t, s, r, func(*Config) { src.set(func(s *source) { s.n = 3 }) })
		if m := r.next(t); m["data"].(map[string]any)["i"] != 3.0 {
			t.Errorf("got %v, want event 3", m)
		}
		r.quiet(t)

		changed := restart(t, s, r, func(c *Config) {
			c.Types = []Type{c.Types[0]}
			c.Types[0].Name = "test.renamed"
		})
		if n := subscriptions(changed); n != 0 {
			t.Errorf("%d subscriptions to an unknown event type", n)
		}
		mu.Lock()
		if secret := base64.StdEncoding.EncodeToString(testSecret); strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), string(testSecret)) {
			t.Errorf("a secret was logged: %s", logs.String())
		}
		mu.Unlock()
	}
}

func TestRestartKeepsRotationAndDropsExpired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webhooks.json")
	s, _ := testServer(t, withWebhooks, func(c *Config) { c.WebhookFile = path })
	r := newReceiver(t, s)
	rpc(t, httpServer(t, s), "events/subscribe", subscribeParams(r.url, ""))
	replacement := base64.StdEncoding.EncodeToString([]byte("another secret of 32 characters!"))
	old := base64.StdEncoding.EncodeToString(testSecret)
	rpc(t, httpServer(t, s), "events/subscribe", strings.Replace(subscribeParams(r.url, ""), old, replacement, 1))
	s = restart(t, s, r)
	h := s.webhooks
	h.mu.Lock()
	for _, w := range h.subs {
		if string(w.OldSecret) != string(testSecret) || w.OldUntil.IsZero() || string(w.Secret) == string(testSecret) {
			t.Errorf("the rotation was lost: %+v", w.record)
		}
		w.Expires = time.Now().Add(-time.Second)
	}
	h.save()
	h.mu.Unlock()
	if n := subscriptions(s); n != 1 {
		t.Fatalf("got %d subscriptions", n)
	}
	if s = restart(t, s, r); subscriptions(s) != 0 {
		t.Error("an expired subscription returned")
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), replacement) {
		t.Error("the expired subscription is still stored")
	}
}

func TestStoreFailureIsNotFatal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webhooks.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{path, filepath.Join(t.TempDir(), "missing", "webhooks.json")} {
		s, _ := testServer(t, withWebhooks, func(c *Config) { c.WebhookFile = path })
		r := newReceiver(t, s)
		if m := rpc(t, httpServer(t, s), "events/subscribe", subscribeParams(r.url, "")); m.Error != nil {
			t.Error(m.Error)
		}
	}
}

func TestWebhookEndsWithAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webhooks.json")
	s, src := testServer(t, withWebhooks, func(c *Config) { c.WebhookFile = path })
	r := newReceiver(t, s)
	url := httpServer(t, s)
	mine := rpc(t, url, "events/subscribe", subscribeParams(r.url, "")).Result["id"]
	r.next(t) // verification

	// Another account logs in while a check runs, which finds that account's event.
	src.set(func(s *source) { s.n = 1; s.during = func(s *source) { s.account = "other" } })
	if m := r.next(t); m["type"] != "terminated" {
		t.Errorf("got %v", m)
	}
	time.Sleep(50 * time.Millisecond)
	if n := subscriptions(s); n != 0 {
		t.Errorf("%d subscriptions left", n)
	}

	// The other account has its own subscription and verification.
	src.set(func(s *source) { s.during = nil })
	if theirs := rpc(t, url, "events/subscribe", subscribeParams(r.url, "")).Result["id"]; theirs == mine || theirs == nil {
		t.Errorf("both accounts have subscription %v", mine)
	}
	if m := r.next(t); m["type"] != "verification" {
		t.Errorf("got %v", m)
	}

	// The account changes back while the server is down.
	s = restart(t, s, r, func(*Config) { src.set(func(s *source) { s.n, s.account = 2, "me" }) })
	if m := r.next(t); m["type"] != "terminated" {
		t.Errorf("got %v", m)
	}
	r.quiet(t)
	if n := subscriptions(s); n != 0 {
		t.Errorf("%d subscriptions left", n)
	}
}

func TestWebhookWaitsForNext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webhooks.json")
	s, src := testServer(t, withWebhooks, func(c *Config) { c.WebhookFile = path })
	src.set(func(s *source) { s.next = time.Hour })
	r := newReceiver(t, s)
	rpc(t, httpServer(t, s), "events/subscribe", subscribeParams(r.url, ""))
	r.next(t) // verification
	src.set(func(s *source) { s.n = 1 })
	r.quiet(t)

	restart(t, s, r) // checks at once
	r.next(t)
	src.set(func(s *source) { s.n = 2 })
	r.quiet(t)
}

func TestStreamEndsWithAccount(t *testing.T) {
	s, src := testServer(t)
	var methods []string
	e := s.stream(t.Context(), json.RawMessage("1"), json.RawMessage(`{"name":"test.counted"}`), func(v any) error {
		methods = append(methods, strings.TrimPrefix(v.(notification).Method, "notifications/events/"))
		if len(methods) == 1 {
			src.set(func(s *source) { s.n = 1; s.during = func(s *source) { s.account = "other" } })
		}
		return nil
	})
	if e != nil || fmt.Sprint(methods) != "[active terminated]" {
		t.Errorf("got %v, %v", e, methods)
	}
}

func TestPollCursorBelongsToAccount(t *testing.T) {
	s, src := testServer(t)
	url := httpServer(t, s)
	mine := rpc(t, url, "events/poll", `{"name":"test.counted"}`).Result["cursor"]
	src.set(func(s *source) { s.n, s.account = 1, "other" })
	params := fmt.Sprintf(`{"name":"test.counted","cursor":%q}`, mine)
	got := rpc(t, url, "events/poll", params).Result
	if got["truncated"] != true || len(got["events"].([]any)) != 0 || got["cursor"] == mine {
		t.Errorf("cursor of another account: got %v", got)
	}
	src.set(func(s *source) { s.account = "me" })
	if got := rpc(t, url, "events/poll", params).Result; got["truncated"] != false || len(got["events"].([]any)) != 1 {
		t.Errorf("own cursor: got %v", got)
	}
	src.set(func(s *source) { s.during = func(s *source) { s.account = "other" } })
	if m := rpc(t, url, "events/poll", params); m.Error == nil || m.Error.Code != codeForbidden {
		t.Errorf("another login during the check: got %+v", m)
	}
}
