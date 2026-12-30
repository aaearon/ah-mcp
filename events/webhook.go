package events

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxWebhooks = 32
	minTTL      = time.Minute
	// maxTTL is short because subscriptions live in memory. After a restart they
	// return, with their cursor, when the client refreshes.
	maxTTL         = time.Hour
	verifiedFor    = 24 * time.Hour
	secretGrace    = 10 * time.Minute
	attemptTimeout = 10 * time.Second
)

// webhooks holds the events/subscribe subscriptions.
type webhooks struct {
	s       *Server
	client  *http.Client
	backoff []time.Duration // waits between delivery attempts

	mu       sync.Mutex
	subs     map[string]*webhook
	verified map[string]time.Time // callback URL → end of the verification
}

func newWebhooks(s *Server) *webhooks {
	return &webhooks{
		s:        s,
		client:   newCallbackClient(),
		backoff:  []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute},
		subs:     map[string]*webhook{},
		verified: map[string]time.Time{},
	}
}

// webhook is a live subscription. webhooks.mu guards the fields below stop.
type webhook struct {
	id, url string
	sub     subscription
	stop    context.CancelFunc

	expires     time.Time
	expiry      *time.Timer
	secret      []byte
	oldSecret   []byte // also signs until oldUntil, after a rotation
	oldUntil    time.Time
	cursor      string // everything up to here was delivered or given up on
	lastSuccess time.Time
	lastError   string
	failedSince time.Time
}

func (h *webhooks) subscribe(ctx context.Context, p params, sub subscription) (any, *Error) {
	target, e := callbackURL(p)
	if e != nil {
		return nil, e
	}
	if p.Delivery.Mode != "" && p.Delivery.Mode != "webhook" {
		return nil, &Error{Code: codeUnsupported, Message: "unsupported delivery mode", Data: map[string]any{"feature": "deliveryMode", "value": p.Delivery.Mode}}
	}
	encoded, ok := strings.CutPrefix(p.Delivery.Secret, "whsec_")
	secret, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil || len(secret) < 24 || len(secret) > 64 {
		return nil, &Error{Code: codeInvalidParams, Message: "delivery.secret must be whsec_ followed by the base64 of 24 to 64 bytes"}
	}
	ttl := maxTTL
	if p.TTLMs != nil {
		ttl = clampMs(*p.TTLMs, minTTL, maxTTL)
	}
	id := h.id(target, sub)

	h.mu.Lock()
	w, live := h.subs[id]
	full := !live && len(h.subs) >= maxWebhooks
	verified := time.Now().Before(h.verified[target])
	h.mu.Unlock()
	if full {
		return nil, &Error{Code: codeResourceExhausted, Message: "too many webhook subscriptions", Data: map[string]any{"limit": "subscriptions", "max": maxWebhooks}}
	}
	if !verified {
		if reason := h.verify(ctx, id, target, secret); reason != "" {
			return nil, &Error{Code: codeCallbackEndpoint, Message: "callback endpoint verification failed", Data: map[string]any{"reason": reason}}
		}
	}
	var b batch
	if !live {
		if b, e = h.s.check(ctx, sub, p.Cursor, p.MaxAgeMs); e != nil {
			return nil, e
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.verified[target] = time.Now().Add(verifiedFor)
	result := map[string]any{"resultType": "complete", "id": id, "truncated": false}
	if current, ok := h.subs[id]; ok {
		w = current
		if !hmac.Equal(w.secret, secret) {
			w.oldSecret, w.oldUntil, w.secret = w.secret, time.Now().Add(secretGrace), secret
		}
		result["deliveryStatus"] = w.status()
	} else {
		if live { // it expired during this call
			return nil, &Error{Code: codeInternal, Message: "subscription expired during the refresh; subscribe again"}
		}
		runCtx, stop := context.WithCancel(context.Background())
		w = &webhook{id: id, url: target, sub: sub, stop: stop, secret: secret, cursor: b.start}
		h.subs[id] = w
		w.expiry = time.AfterFunc(ttl, func() { h.expire(w) })
		go h.run(runCtx, w, b)
		result["truncated"] = b.truncated
	}
	w.expires = time.Now().Add(ttl)
	w.expiry.Reset(ttl)
	result["refreshBefore"] = w.expires.UTC().Format(time.RFC3339)
	result["cursor"] = w.cursor
	return result, nil
}

func (h *webhooks) unsubscribe(p params, sub subscription) (any, *Error) {
	target, e := callbackURL(p)
	if e != nil {
		return nil, e
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	w, ok := h.subs[h.id(target, sub)]
	if !ok {
		return nil, &Error{Code: codeNotFound, Message: "no such subscription", Data: map[string]any{"kind": "subscription"}}
	}
	h.remove(w)
	return map[string]any{"resultType": "complete"}, nil
}

// id derives the subscription ID from the subscription key.
func (h *webhooks) id(target string, sub subscription) string {
	return "sub_" + hash(h.s.principal, target, sub.Name, string(sub.args))
}

func callbackURL(p params) (string, *Error) {
	if p.Delivery == nil {
		return "", &Error{Code: codeInvalidParams, Message: "delivery is required"}
	}
	u, err := url.Parse(p.Delivery.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", &Error{Code: codeInvalidParams, Message: "delivery.url must be an https URL without credentials or fragment"}
	}
	return p.Delivery.URL, nil
}

// remove ends w. The caller holds h.mu.
func (h *webhooks) remove(w *webhook) {
	w.stop()
	w.expiry.Stop()
	if h.subs[w.id] == w {
		delete(h.subs, w.id)
	}
}

func (h *webhooks) expire(w *webhook) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !time.Now().Before(w.expires) { // else it was refreshed just now
		h.remove(w)
	}
}

func (w *webhook) status() map[string]any {
	status := map[string]any{"active": true, "lastError": nil}
	if !w.lastSuccess.IsZero() {
		status["lastDeliveryAt"] = w.lastSuccess.UTC().Format(time.RFC3339)
	}
	if w.lastError != "" {
		status["lastError"] = w.lastError
		status["failedSince"] = w.failedSince.UTC().Format(time.RFC3339)
	}
	return status
}

// run delivers the events in b and then those of later checks, until ctx ends.
// Events go out one at a time, so an event's cursor is always safe to store.
func (h *webhooks) run(ctx context.Context, w *webhook, b batch) {
	for {
		for _, ev := range b.events {
			h.deliver(ctx, w, "msg_"+randomID(), ev)
			if ctx.Err() != nil {
				return
			}
			h.setCursor(w, ev.Cursor)
		}
		h.setCursor(w, b.end)

		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.sub.Interval):
			}
			from := b.end
			next, e := h.s.check(ctx, w.sub, &from, nil)
			if ctx.Err() != nil {
				return
			}
			if e != nil && e.Code == codeForbidden {
				h.deliver(ctx, w, "msg_terminated_"+randomID(), map[string]any{"type": "terminated", "error": e})
				h.mu.Lock()
				h.remove(w)
				h.mu.Unlock()
				return
			}
			if e == nil {
				b = next
				break
			}
		}
		if b.truncated {
			h.deliver(ctx, w, "msg_gap_"+randomID(), map[string]any{"type": "gap", "cursor": b.start})
		}
	}
}

func (h *webhooks) setCursor(w *webhook, cursor string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	w.cursor = cursor
}

// deliver posts a message, with retries, and gives up on it after the last one.
func (h *webhooks) deliver(ctx context.Context, w *webhook, msgID string, message any) {
	body, err := json.Marshal(message)
	if err != nil {
		h.s.logf("webhook %s: %v", w.id, err)
		return
	}
	for attempt := 0; ; attempt++ {
		h.mu.Lock()
		secrets := [][]byte{w.secret}
		if time.Now().Before(w.oldUntil) {
			secrets = append(secrets, w.oldSecret)
		}
		h.mu.Unlock()

		status, _, reason := h.post(ctx, w.id, w.url, msgID, body, secrets...)
		if ctx.Err() != nil {
			return
		}
		h.mu.Lock()
		if reason == "" {
			w.lastSuccess, w.lastError, w.failedSince = time.Now(), "", time.Time{}
		} else {
			if w.lastError == "" {
				w.failedSince = time.Now()
			}
			w.lastError = reason
		}
		h.mu.Unlock()
		if reason == "" {
			return
		}
		final := status == http.StatusGone || status == http.StatusRequestEntityTooLarge
		if final || attempt == len(h.backoff) {
			h.s.logf("webhook %s: gave up on %s: %s", w.id, msgID, reason)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(h.backoff[attempt]):
		}
	}
}

// verify checks that the endpoint wants deliveries, by having it echo a nonce. It
// returns why not, or "".
func (h *webhooks) verify(ctx context.Context, id, target string, secret []byte) string {
	challenge := randomID() + randomID()
	body, _ := json.Marshal(map[string]string{"type": "verification", "challenge": challenge}) // cannot fail
	_, answer, reason := h.post(ctx, id, target, "msg_verification_"+randomID(), body, secret)
	if reason != "" {
		return reason
	}
	var echo struct {
		Challenge string `json:"challenge"`
	}
	if json.Unmarshal(answer, &echo) != nil || subtle.ConstantTimeCompare([]byte(echo.Challenge), []byte(challenge)) != 1 {
		return "challenge_failed"
	}
	return ""
}

// post sends one signed request. reason is the error category for the client, which
// must not reveal more about the endpoint; it is "" on success.
func (h *webhooks) post(ctx context.Context, subID, target, msgID string, body []byte, secrets ...[]byte) (status int, answer []byte, reason string) {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, "connection_refused"
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signatures := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		signatures = append(signatures, sign(secret, msgID, timestamp, body))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ah-mcp")
	req.Header.Set("webhook-id", msgID)
	req.Header.Set("webhook-timestamp", timestamp)
	req.Header.Set("webhook-signature", strings.Join(signatures, " "))
	req.Header.Set("X-MCP-Subscription-Id", subID)

	resp, err := h.client.Do(req)
	if err != nil {
		h.s.logf("webhook %s: %v", subID, err)
		return 0, nil, errorCategory(err)
	}
	defer resp.Body.Close()
	answer, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	switch {
	case resp.StatusCode >= 500:
		reason = "http_5xx"
	case resp.StatusCode >= 300: // redirects are not followed
		reason = "http_4xx"
	}
	return resp.StatusCode, answer, reason
}

// sign returns a Standard Webhooks signature.
func sign(secret []byte, msgID, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "%s.%s.", msgID, timestamp)
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func errorCategory(err error) string {
	var netErr net.Error
	var certErr *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	var alert tls.AlertError
	switch {
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &certErr), errors.As(err, &recordErr), errors.As(err, &alert):
		return "tls_error"
	}
	return "connection_refused"
}

// newCallbackClient returns a client that connects to public addresses only. The
// check runs on the address of each connection, so DNS cannot change in between.
func newCallbackClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: attemptTimeout,
		Control: func(_, address string, _ syscall.RawConn) error { return requirePublic(address) },
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: attemptTimeout,
			IdleConnTimeout:     time.Minute,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// notPublic lists the ranges of the IANA special-purpose registries that netip's
// own predicates do not cover.
var notPublic = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fec0::/10",
	} {
		prefixes = append(prefixes, netip.MustParsePrefix(s))
	}
	return prefixes
}()

func requirePublic(address string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap().WithZone("")
	blocked := !ip.IsGlobalUnicast() || ip.IsPrivate()
	for _, prefix := range notPublic {
		blocked = blocked || prefix.Contains(ip)
	}
	if blocked {
		return fmt.Errorf("callback address %s is not public", ip)
	}
	return nil
}
