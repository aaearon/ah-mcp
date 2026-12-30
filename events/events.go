// Package events implements the server side of the MCP Events extension
// (io.modelcontextprotocol/events, SEP-3415, Beta) for all three delivery modes.
//
// mcp-go has no support for it yet, so this package handles the events/* methods
// in front of the mcp-go transports; see [Server.HTTP] and [Server.Stdio].
//
// Albert Heijn offers no event feed. An event [Type] therefore compares the current
// state with an earlier one, and the cursor holds that earlier state. The client
// keeps the cursor, so poll and push need no stored state and survive a restart.
// Webhook subscriptions are stored in [Config.WebhookFile].
//
// ChatGPT speaks an earlier draft of the extension; see [OpenAI].
package events

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"time"
)

// ExtensionID is the key under which a server advertises the extension.
const ExtensionID = "io.modelcontextprotocol/events"

const (
	subscriptionIDKey = "io.modelcontextprotocol/subscriptionId"

	defaultMaxEvents = 50
	maxCursorLen     = 16 << 10
	maxStreams       = 32
	checkTimeout     = time.Minute

	minNext = time.Minute
	maxNext = 24 * time.Hour

	defaultHeartbeat = 30 * time.Second
	minHeartbeat     = 5 * time.Second
	maxHeartbeat     = time.Minute
)

// JSON-RPC error codes, from the extension's error table.
const (
	codeMethodNotFound    = -32601
	codeInvalidParams     = -32602
	codeInternal          = -32603
	codeHeaderMismatch    = -32020
	codeNotFound          = -32023
	codeForbidden         = -32024
	codeResourceExhausted = -32025
	codeUnsupported       = -32026
	codeCallbackEndpoint  = -32027
)

// Dialect is a version of the extension. It decides what a client receives.
// [Config.Dialect] tells the dialect of a request; ah-mcp takes [OpenAI] for the
// OAuth clients of chatgpt.com (eventsDialect in main.go).
//
// [OpenAI] differs from [Current] in that
//   - over HTTP, the error codes in draftCodes replace those of the published
//     extension in the error response to a request (translate);
//   - events/list offers webhook delivery only, or none without webhooks. A poll or
//     stream request is still answered;
//   - events/unsubscribe succeeds if there is no such subscription, instead of
//     reporting NotFound;
//   - the webhook-id of an event's webhook message is the eventId, instead of a
//     random ID per message;
//   - a webhook gets no "gap" or "terminated" message, which are only logged.
//     Verification is sent in both.
//
// The last two follow the dialect of the webhook, which is fixed when it is created
// and stored with it: a refresh does not change it. The others follow the dialect of
// the request.
type Dialect string

const (
	// Current is the published extension.
	Current Dialect = ""
	// OpenAI is what ChatGPT implements: webhooks only, from docs/design-sketch-proposal.md
	// in modelcontextprotocol/experimental-ext-triggers-events, before its error codes
	// were renumbered.
	OpenAI Dialect = "openai"
)

// draftCodes maps the error codes of the extension to those of the draft.
var draftCodes = map[int]int{
	codeNotFound:          -32011,
	codeForbidden:         -32012,
	codeResourceExhausted: -32013,
	codeUnsupported:       -32014,
	codeCallbackEndpoint:  -32015,
}

// translate returns e with the error code of the dialect.
func (d Dialect) translate(e *Error) *Error {
	if e == nil || d != OpenAI {
		return e
	}
	code, ok := draftCodes[e.Code]
	if !ok {
		return e
	}
	return &Error{Code: code, Message: e.Message, Data: e.Data}
}

// ErrForbidden is returned by [Type.Check] if the account has no access (any more).
var ErrForbidden = errors.New("not logged in to Albert Heijn; call ah_login first")

// Error is a JSON-RPC error.
type Error struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// State is what a [Type] remembers between two checks. It ends up in the cursor,
// which clients store and can read, so keep it small.
type State map[string]string

// Change is one event: State[Key] became Value.
type Change struct {
	Key, Value string
	// ID identifies the event across subscriptions. If it is empty, the event gets
	// an ID that is unique to the subscription.
	ID   string
	Time time.Time
	Data map[string]any
}

// Result is the outcome of [Type.Check].
type Result struct {
	State   State
	Changes []Change // oldest first
	// Gap says that prev is too old to tell which events happened since.
	Gap bool
	// Next is the time until the next check, if it is not Type.Interval.
	Next time.Duration
}

// Type is an event type that clients can subscribe to.
type Type struct {
	Name, Title, Description   string
	InputSchema, PayloadSchema map[string]any
	// Interval is the time between two checks, unless Result.Next is set.
	Interval time.Duration
	// ParseArgs validates subscription arguments and returns their canonical form.
	ParseArgs func(json.RawMessage) (json.RawMessage, error)
	// Check compares the current state with prev, which is nil for a new
	// subscription. A new subscription starts now, so it gets no changes.
	Check func(ctx context.Context, args json.RawMessage, prev State) (Result, error)
}

// Config configures a [Server].
type Config struct {
	Types []Type
	// Account returns the ID of the account that is logged in now, or "". A
	// subscription ends when it is no longer the account that subscribed.
	Account func(context.Context) string
	// Webhooks turns on webhook delivery. The extension allows it only if callers are
	// authenticated.
	Webhooks bool
	// WebhookFile stores the webhook subscriptions, with their secrets. If it is
	// empty, they do not survive a restart.
	WebhookFile string
	// Dialect returns the dialect of the client that sent a request. Without it,
	// every client gets [Current].
	Dialect func(context.Context) Dialect
	Logf    func(format string, args ...any)
}

// Server answers events/* requests.
type Server struct {
	Config
	webhooks *webhooks
	streams  atomic.Int32
	// minHeartbeat is the constant, except in tests.
	minHeartbeat time.Duration
}

// NewServer returns a server that continues the webhook subscriptions in
// cfg.WebhookFile, if there are any.
func NewServer(cfg Config) *Server {
	s := &Server{Config: cfg, minHeartbeat: minHeartbeat}
	if cfg.Webhooks {
		s.webhooks = newWebhooks(s)
		s.webhooks.resume()
	}
	return s
}

func (s *Server) dialect(ctx context.Context) Dialect {
	if s.Dialect == nil {
		return Current
	}
	return s.Dialect(ctx)
}

type occurrence struct {
	EventID   string         `json:"eventId"`
	Name      string         `json:"name"`
	Timestamp string         `json:"timestamp"`
	Data      map[string]any `json:"data"`
	Cursor    string         `json:"cursor,omitempty"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

type params struct {
	Name        string          `json:"name"`
	Arguments   json.RawMessage `json:"arguments"`
	Cursor      *string         `json:"cursor"`
	MaxAgeMs    *int64          `json:"maxAgeMs"`
	MaxEvents   *int            `json:"maxEvents"`
	HeartbeatMs *int64          `json:"heartbeatMs"`
	TTLMs       *int64          `json:"ttlMs"`
	Delivery    *struct {
		Mode   string `json:"mode"`
		URL    string `json:"url"`
		Secret string `json:"secret"`
	} `json:"delivery"`
}

// subscription is what a client listens for: an event type with arguments, for the
// account that was logged in when it subscribed.
type subscription struct {
	Type
	args    json.RawMessage
	account string
}

func forbidden(reason string) *Error {
	return &Error{Code: codeForbidden, Message: "Forbidden", Data: map[string]any{"reason": reason}}
}

// checkAccount reports an error unless the account of sub is logged in.
func (s *Server) checkAccount(ctx context.Context, sub subscription) *Error {
	switch s.Account(ctx) {
	case "":
		return forbidden(ErrForbidden.Error())
	case sub.account:
		return nil
	}
	return forbidden("another Albert Heijn account logged in; subscribe again")
}

func (s *Server) parse(ctx context.Context, raw json.RawMessage) (params, subscription, *Error) {
	var p params
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, subscription{}, &Error{Code: codeInvalidParams, Message: "invalid params: " + err.Error()}
	}
	if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
		p.Arguments = json.RawMessage("{}")
	}
	sub, e := s.subscription(p.Name, p.Arguments)
	if e != nil {
		return p, sub, e
	}
	if sub.account = s.Account(ctx); sub.account == "" {
		return p, sub, forbidden(ErrForbidden.Error())
	}
	return p, sub, nil
}

// subscription returns the subscription to an event type, without an account.
func (s *Server) subscription(name string, rawArgs json.RawMessage) (subscription, *Error) {
	for _, t := range s.Types {
		if t.Name != name {
			continue
		}
		args, err := t.ParseArgs(rawArgs)
		if err != nil {
			return subscription{}, &Error{Code: codeInvalidParams, Message: "invalid arguments: " + err.Error()}
		}
		return subscription{Type: t, args: args}, nil
	}
	return subscription{}, &Error{Code: codeNotFound, Message: fmt.Sprintf("unknown event %q", name), Data: map[string]any{"kind": "event"}}
}

// call answers every events/* request except events/stream.
func (s *Server) call(ctx context.Context, method string, raw json.RawMessage) (any, *Error) {
	switch method {
	case "events/list":
		return s.list(s.dialect(ctx)), nil
	case "events/poll":
		return s.poll(ctx, raw)
	case "events/subscribe", "events/unsubscribe":
		p, sub, e := s.parse(ctx, raw)
		if e != nil {
			return nil, e
		}
		if s.webhooks == nil {
			return nil, &Error{Code: codeForbidden, Message: "webhook delivery needs an HTTP server with authentication"}
		}
		if method == "events/subscribe" {
			return s.webhooks.subscribe(ctx, p, sub)
		}
		return s.webhooks.unsubscribe(ctx, p, sub)
	}
	return nil, &Error{Code: codeMethodNotFound, Message: "method not found: " + method}
}

func (s *Server) list(dialect Dialect) any {
	delivery := []string{}
	if dialect != OpenAI {
		delivery = append(delivery, "poll", "push")
	}
	if s.webhooks != nil {
		delivery = append(delivery, "webhook")
	}
	list := make([]map[string]any, 0, len(s.Types))
	for _, t := range s.Types {
		list = append(list, map[string]any{
			"name": t.Name, "title": t.Title, "description": t.Description, "delivery": delivery,
			"inputSchema": t.InputSchema, "payloadSchema": t.PayloadSchema,
		})
	}
	return map[string]any{"resultType": "complete", "events": list}
}

func (s *Server) poll(ctx context.Context, raw json.RawMessage) (any, *Error) {
	p, sub, e := s.parse(ctx, raw)
	if e != nil {
		return nil, e
	}
	b, e := s.check(ctx, sub, p.Cursor, p.MaxAgeMs)
	if e != nil {
		return nil, e
	}
	limit := defaultMaxEvents
	if p.MaxEvents != nil && *p.MaxEvents > 0 {
		limit = min(limit, *p.MaxEvents)
	}
	events, cursor, hasMore := b.events, b.end, false
	if len(events) > limit {
		events, hasMore = events[:limit], true
		cursor = events[limit-1].Cursor
	}
	for i := range events {
		events[i].Cursor = "" // poll carries the cursor at the response level
	}
	return map[string]any{
		"resultType": "complete", "events": events, "cursor": cursor,
		"truncated": b.truncated, "hasMore": hasMore, "nextPollMs": b.next.Milliseconds(),
	}, nil
}

// batch is the result of one check of a subscription.
type batch struct {
	events     []occurrence
	start, end string // cursors before the first event and after everything
	truncated  bool
	next       time.Duration // until the next check
}

type cursor struct {
	// Account is a hash of the account whose state this is.
	Account string `json:"a"`
	// Epoch makes event IDs unique to a subscription.
	Epoch string `json:"e"`
	State State  `json:"s"`
}

func (c cursor) String() string {
	b, _ := json.Marshal(c) // cannot fail: only strings
	return base64.RawURLEncoding.EncodeToString(b)
}

// parseCursor returns the cursor in s if it is usable for the account.
func parseCursor(s, account string) (cursor, bool) {
	var c cursor
	if len(s) > maxCursorLen {
		return c, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Epoch == "" || c.State == nil || c.Account != hash(account) {
		return cursor{}, false
	}
	return c, true
}

// check finds the events since the cursor from. It returns nothing if another account
// logs in meanwhile.
func (s *Server) check(ctx context.Context, sub subscription, from *string, maxAgeMs *int64) (batch, *Error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	b := batch{events: []occurrence{}, next: sub.Interval}
	if e := s.checkAccount(ctx, sub); e != nil {
		return b, e
	}
	var prev cursor
	if from != nil {
		var ok bool
		prev, ok = parseCursor(*from, sub.account)
		b.truncated = !ok
	}
	if prev.Epoch == "" {
		prev.Epoch = randomID()
	}
	at := cursor{Account: hash(sub.account), Epoch: prev.Epoch}
	res, err := sub.Check(ctx, sub.args, prev.State)
	if e := s.checkAccount(ctx, sub); e != nil {
		return b, e
	}
	if errors.Is(err, ErrForbidden) {
		return b, forbidden(err.Error())
	}
	if err != nil {
		s.Logf("check %s: %v", sub.Name, err)
		return b, &Error{Code: codeInternal, Message: "UpstreamError", Data: map[string]any{"reason": "the Albert Heijn API request failed"}}
	}
	if res.Next != 0 {
		b.next = min(max(res.Next, minNext), maxNext)
	}
	if res.Gap {
		res.Changes, b.truncated = nil, true
	}

	changes := make([]Change, 0, len(res.Changes))
	for _, c := range res.Changes {
		if maxAgeMs != nil && time.Since(c.Time) > time.Duration(*maxAgeMs)*time.Millisecond {
			b.truncated = true
			continue
		}
		changes = append(changes, c)
	}

	// Each event's cursor is the final state without the changes that follow it.
	state := maps.Clone(res.State)
	for _, c := range changes {
		if old, ok := prev.State[c.Key]; ok {
			state[c.Key] = old
		} else {
			delete(state, c.Key)
		}
	}
	at.State = state
	b.start = at.String()
	for _, c := range changes {
		state[c.Key] = c.Value
		id := c.ID
		if id == "" {
			id = hash(prev.Epoch, c.Key, c.Value)
		}
		b.events = append(b.events, occurrence{
			EventID: "evt_" + hash(sub.Name, id), Name: sub.Name,
			Timestamp: c.Time.UTC().Format(time.RFC3339), Data: c.Data, Cursor: at.String(),
		})
	}
	at.State = res.State
	b.end = at.String()
	return b, nil
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// stream serves an events/stream request until ctx ends or the subscription does.
// It returns an error only before the first message.
func (s *Server) stream(ctx context.Context, id, raw json.RawMessage, send func(any) error) *Error {
	p, sub, e := s.parse(ctx, raw)
	if e != nil {
		return e
	}
	defer s.streams.Add(-1)
	if s.streams.Add(1) > maxStreams {
		return &Error{Code: codeResourceExhausted, Message: "too many event streams", Data: map[string]any{"limit": "subscriptions", "max": maxStreams}}
	}
	heartbeat := defaultHeartbeat
	if p.HeartbeatMs != nil {
		heartbeat = clampMs(*p.HeartbeatMs, s.minHeartbeat, maxHeartbeat)
	}
	b, e := s.check(ctx, sub, p.Cursor, p.MaxAgeMs)
	if e != nil {
		return e
	}

	meta := map[string]any{subscriptionIDKey: id}
	beat := time.NewTimer(heartbeat)
	defer beat.Stop()
	notify := func(kind string, params any) bool {
		beat.Reset(heartbeat)
		return send(notification{"2.0", "notifications/events/" + kind, params}) == nil
	}
	active := func(b batch) bool {
		return notify("active", map[string]any{
			"cursor": b.start, "truncated": b.truncated, "heartbeatMs": heartbeat.Milliseconds(), "_meta": meta,
		})
	}
	position := b.end
	deliver := func(b batch) bool {
		for _, ev := range b.events {
			ev.Meta = meta
			if !notify("event", ev) {
				return false
			}
		}
		position = b.end
		return true
	}
	if !active(b) || !deliver(b) {
		return nil
	}

	type outcome struct {
		batch
		err *Error
	}
	checked := make(chan outcome, 1)
	next := time.NewTimer(b.next)
	defer next.Stop()
	for {
		ok := true
		select {
		case <-ctx.Done():
			return nil
		case <-beat.C:
			ok = notify("heartbeat", map[string]any{"cursor": position, "_meta": meta})
		case <-next.C:
			// Checked in the background, so that a slow API does not stop heartbeats.
			from := position
			go func() {
				b, e := s.check(ctx, sub, &from, nil)
				checked <- outcome{b, e}
			}()
		case o := <-checked:
			next.Reset(o.next)
			switch {
			case ctx.Err() != nil:
				return nil
			case o.err != nil && o.err.Code == codeForbidden:
				notify("terminated", map[string]any{"error": o.err, "_meta": meta})
				return nil
			case o.err != nil:
				ok = notify("error", map[string]any{"error": o.err, "_meta": meta})
			default:
				ok = (!o.truncated || active(o.batch)) && deliver(o.batch)
			}
		}
		if !ok {
			return nil
		}
	}
}

// streamResult is the final response to an events/stream request.
func streamResult(id json.RawMessage) response {
	return response{JSONRPC: "2.0", ID: id, Result: map[string]any{
		"resultType": "complete", "_meta": map[string]any{subscriptionIDKey: id},
	}}
}

// clampMs converts client-supplied milliseconds without overflowing.
func clampMs(ms int64, lo, hi time.Duration) time.Duration {
	return time.Duration(min(max(ms, lo.Milliseconds()), hi.Milliseconds())) * time.Millisecond
}

func randomID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:12])
}
