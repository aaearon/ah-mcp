package events

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
)

// serveWithCapability lets next answer a discovery request, and adds the "events"
// capability to the answer. mcp-go can only declare extensions.
// ChatGPT needs it, but [Server.HTTP] calls this for every client, whatever its
// [Dialect], if webhooks are on.
func serveWithCapability(w http.ResponseWriter, r *http.Request, next http.Handler) {
	b := &bufferedResponse{ResponseWriter: w}
	next.ServeHTTP(b, r)
	body := b.body.Bytes()
	if changed := addCapability(body); !bytes.Equal(changed, body) {
		body = changed
		if w.Header().Get("Content-Length") != "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
	}
	if b.status != 0 {
		w.WriteHeader(b.status)
	}
	if len(body) > 0 {
		_, _ = w.Write(body)
	}
}

// bufferedResponse keeps the status and the body back until they are complete.
type bufferedResponse struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.body.Write(p)
}

// Flush does nothing. It is here because mcp-go checks for a [http.Flusher].
func (b *bufferedResponse) Flush() {}

// addCapability adds the capability to the discovery result in body, which is JSON or
// an SSE stream. It returns everything else unchanged.
func addCapability(body []byte) []byte {
	if changed, ok := addToMessage(body); ok {
		return changed
	}
	var out []byte
	for line := range bytes.SplitAfterSeq(body, []byte("\n")) {
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if changed, ok := addToMessage(data); ok {
				out = append(out, "data: "...)
				out = append(out, changed...)
				out = append(out, line[len(bytes.TrimRight(line, "\r\n")):]...)
				continue
			}
		}
		out = append(out, line...)
	}
	return out
}

func addToMessage(message []byte) ([]byte, bool) {
	var msg, result, capabilities map[string]json.RawMessage
	if json.Unmarshal(message, &msg) != nil ||
		json.Unmarshal(msg["result"], &result) != nil ||
		json.Unmarshal(result["capabilities"], &capabilities) != nil || capabilities == nil {
		return nil, false
	}
	if _, ok := capabilities["events"]; ok {
		return nil, false
	}
	capabilities["events"] = json.RawMessage("{}")
	var err error
	if result["capabilities"], err = json.Marshal(capabilities); err != nil {
		return nil, false
	}
	if msg["result"], err = json.Marshal(result); err != nil {
		return nil, false
	}
	changed, err := json.Marshal(msg)
	return changed, err == nil
}
