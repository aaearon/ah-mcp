package events

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"time"
)

// record is the part of a webhook subscription that survives a restart.
type record struct {
	ID        string          `json:"id"`
	URL       string          `json:"url"`
	Name      string          `json:"name"`
	Args      json.RawMessage `json:"arguments"`
	Account   string          `json:"account"`
	Dialect   Dialect         `json:"dialect,omitempty"`
	Expires   time.Time       `json:"expires"`
	Secret    []byte          `json:"secret"`
	OldSecret []byte          `json:"old_secret,omitempty"` // also signs until OldUntil, after a rotation
	OldUntil  time.Time       `json:"old_until,omitzero"`
	Cursor    string          `json:"cursor"` // everything up to here was delivered or given up on
}

// stored is the content of [Config.WebhookFile].
type stored struct {
	Subscriptions []record             `json:"subscriptions"`
	Verified      map[string]time.Time `json:"verified"`
}

// save stores the subscriptions. The caller holds h.mu.
func (h *webhooks) save() {
	path := h.s.WebhookFile
	if path == "" {
		return
	}
	maps.DeleteFunc(h.verified, func(_ string, until time.Time) bool { return time.Now().After(until) })
	state := stored{Subscriptions: []record{}, Verified: h.verified}
	for _, w := range h.subs {
		state.Subscriptions = append(state.Subscriptions, w.record)
	}
	data, err := json.Marshal(state)
	if err == nil {
		err = os.WriteFile(path+".tmp", data, 0o600)
	}
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		h.s.Logf("cannot store the webhook subscriptions: %v", err)
	}
}

// resume continues the stored subscriptions from their cursors.
func (h *webhooks) resume() {
	if h.s.WebhookFile == "" {
		return
	}
	var state stored
	data, err := os.ReadFile(h.s.WebhookFile)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(data, &state)
	}
	if err != nil {
		h.s.Logf("cannot read the webhook subscriptions: %v", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if state.Verified != nil {
		h.verified = state.Verified
	}
	for _, r := range state.Subscriptions {
		if !time.Now().Before(r.Expires) {
			continue
		}
		sub, e := h.s.subscription(r.Name, r.Args)
		sub.account = r.Account
		if e != nil || h.id(r.URL, sub) != r.ID {
			h.s.Logf("webhook %s: dropped, because the event %q or its arguments changed", r.ID, r.Name)
			continue
		}
		h.start(r, sub, nil)
	}
	h.save()
}
