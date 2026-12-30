// Package events implements the server side of the MCP Events extension
// (io.modelcontextprotocol/events, SEP-3415, Beta) for all three delivery modes.
//
// mcp-go has no support for it yet, so this package handles the events/* methods
// in front of the mcp-go transports; see [Server.HTTP] and [Server.Stdio].
//
// Albert Heijn offers no event feed. An event [Type] therefore compares the current
// state with an earlier one, and the cursor holds that earlier state. The client
// keeps the cursor, so poll and push need no stored state and survive a restart.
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
}

// Type is an event type that clients can subscribe to.
type Type struct {
	Name, Title, Description   string
	InputSchema, PayloadSchema map[string]any
	// Interval is the time between two checks.
	Interval time.Duration
	// ParseArgs validates subscription arguments and returns their canonical form.
	ParseArgs func(json.RawMessage) (json.RawMessage, error)
	// Check compares the current state with prev, which is nil for a new
	// subscription. A new subscription starts now, so it gets no changes.
	Check func(ctx context.Context, args json.RawMessage, prev State) (Result, error)
}

// Server answers events/* requests.
type Server struct {
	types     []Type
	principal string
	webhooks  *webhooks
	logf      func(format string, args ...any)
	streams   atomic.Int32
}

// NewServer returns a server for the given event types. principal names the
// authenticated caller. Without one, webhook delivery is off, as the extension
// requires.
func NewServer(types []Type, principal string, logf func(format string, args ...any)) *Server {
	s := &Server{types: types, principal: principal, logf: logf}
	if principal != "" {
		s.webhooks = newWebhooks(s)
	}
	return s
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

// subscription is what a client listens for: an event type with arguments.
type subscription struct {
	Type
	args json.RawMessage
}

func (s *Server) parse(raw json.RawMessage) (params, subscription, *Error) {
	var p params
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, subscription{}, &Error{Code: codeInvalidParams, Message: "invalid params: " + err.Error()}
	}
	for _, t := range s.types {
		if t.Name != p.Name {
			continue
		}
		if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
			p.Arguments = json.RawMessage("{}")
		}
		args, err := t.ParseArgs(p.Arguments)
		if err != nil {
			return p, subscription{}, &Error{Code: codeInvalidParams, Message: "invalid arguments: " + err.Error()}
		}
		return p, subscription{t, args}, nil
	}
	return p, subscription{}, &Error{Code: codeNotFound, Message: fmt.Sprintf("unknown event %q", p.Name), Data: map[string]any{"kind": "event"}}
}

// call answers every events/* request except events/stream.
func (s *Server) call(ctx context.Context, method string, raw json.RawMessage) (any, *Error) {
	switch method {
	case "events/list":
		return s.list(), nil
	case "events/poll":
		return s.poll(ctx, raw)
	case "events/subscribe", "events/unsubscribe":
		p, sub, e := s.parse(raw)
		if e != nil {
			return nil, e
		}
		if s.webhooks == nil {
			return nil, &Error{Code: codeForbidden, Message: "webhook delivery needs an HTTP server with AH_MCP_TOKEN set"}
		}
		if method == "events/subscribe" {
			return s.webhooks.subscribe(ctx, p, sub)
		}
		return s.webhooks.unsubscribe(p, sub)
	}
	return nil, &Error{Code: codeMethodNotFound, Message: "method not found: " + method}
}

func (s *Server) list() any {
	delivery := []string{"poll", "push"}
	if s.webhooks != nil {
		delivery = append(delivery, "webhook")
	}
	list := make([]map[string]any, 0, len(s.types))
	for _, t := range s.types {
		list = append(list, map[string]any{
			"name": t.Name, "title": t.Title, "description": t.Description, "delivery": delivery,
			"inputSchema": t.InputSchema, "payloadSchema": t.PayloadSchema,
		})
	}
	return map[string]any{"resultType": "complete", "events": list}
}

func (s *Server) poll(ctx context.Context, raw json.RawMessage) (any, *Error) {
	p, sub, e := s.parse(raw)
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
		"truncated": b.truncated, "hasMore": hasMore, "nextPollMs": sub.Interval.Milliseconds(),
	}, nil
}

// batch is the result of one check of a subscription.
type batch struct {
	events     []occurrence
	start, end string // cursors before the first event and after everything
	truncated  bool
}

type cursor struct {
	// Epoch makes event IDs unique to a subscription.
	Epoch string `json:"e"`
	State State  `json:"s"`
}

func (c cursor) String() string {
	b, _ := json.Marshal(c) // cannot fail: only strings
	return base64.RawURLEncoding.EncodeToString(b)
}

func parseCursor(s string) (cursor, bool) {
	var c cursor
	if len(s) > maxCursorLen {
		return c, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Epoch == "" || c.State == nil {
		return cursor{}, false
	}
	return c, true
}

// check finds the events since the cursor from.
func (s *Server) check(ctx context.Context, sub subscription, from *string, maxAgeMs *int64) (batch, *Error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	b := batch{events: []occurrence{}}
	var prev cursor
	if from != nil {
		var ok bool
		prev, ok = parseCursor(*from)
		b.truncated = !ok
	}
	if prev.Epoch == "" {
		prev.Epoch = randomID()
	}
	res, err := sub.Check(ctx, sub.args, prev.State)
	if errors.Is(err, ErrForbidden) {
		return b, &Error{Code: codeForbidden, Message: "Forbidden", Data: map[string]any{"reason": err.Error()}}
	}
	if err != nil {
		s.logf("check %s: %v", sub.Name, err)
		return b, &Error{Code: codeInternal, Message: "UpstreamError", Data: map[string]any{"reason": "the Albert Heijn API request failed"}}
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
	at := cursor{prev.Epoch, state}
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
	b.end = cursor{prev.Epoch, res.State}.String()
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
	p, sub, e := s.parse(raw)
	if e != nil {
		return e
	}
	defer s.streams.Add(-1)
	if s.streams.Add(1) > maxStreams {
		return &Error{Code: codeResourceExhausted, Message: "too many event streams", Data: map[string]any{"limit": "subscriptions", "max": maxStreams}}
	}
	heartbeat := defaultHeartbeat
	if p.HeartbeatMs != nil {
		heartbeat = clampMs(*p.HeartbeatMs, minHeartbeat, maxHeartbeat)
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
	next := time.NewTimer(sub.Interval)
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
			next.Reset(sub.Interval)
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
