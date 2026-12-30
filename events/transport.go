package events

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

const (
	modernProtocol = "2026-07-28"
	maxRequestBody = 1 << 20
)

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// isCall reports whether r is an events/* request, as opposed to a message for the
// MCP server behind this package.
func (r request) isCall() bool {
	return strings.HasPrefix(r.Method, "events/") && len(r.ID) > 0 && string(r.ID) != "null"
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// HTTP handles events/* requests to the MCP endpoint at path, and passes everything
// else to next. It adds the capability that ChatGPT looks for to the answer to
// initialize and server/discover. It does not authenticate; put authentication in
// front of it.
func (s *Server) HTTP(path string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != path {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody))
		if err != nil {
			http.Error(w, "cannot read request body", http.StatusBadRequest)
			return
		}
		var req request
		if json.Unmarshal(body, &req) != nil || !req.isCall() {
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
			if s.webhooks != nil && (req.Method == "initialize" || req.Method == "server/discover") {
				serveWithCapability(w, r, next)
			} else {
				next.ServeHTTP(w, r)
			}
			return
		}
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return
		}

		if e := checkHeaders(r.Header, req); e != nil {
			writeResponse(w, http.StatusBadRequest, response{JSONRPC: "2.0", ID: req.ID, Error: e})
			return
		}
		if req.Method == "events/stream" {
			s.streamHTTP(w, r, req)
			return
		}
		result, e := s.call(r.Context(), req.Method, req.Params)
		writeResponse(w, statusFor(e), response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: s.dialect(r.Context()).translate(e)})
	})
}

func (s *Server) streamHTTP(w http.ResponseWriter, r *http.Request, req request) {
	rc := http.NewResponseController(w)
	started := false
	send := func(v any) error {
		if !started {
			started = true
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return err
		}
		return rc.Flush()
	}
	if e := s.stream(r.Context(), req.ID, req.Params, send); e != nil {
		writeResponse(w, statusFor(e), response{JSONRPC: "2.0", ID: req.ID, Error: s.dialect(r.Context()).translate(e)})
	} else if r.Context().Err() == nil {
		_ = send(streamResult(req.ID))
	}
}

// checkHeaders applies the routing header rules of protocol 2026-07-28. Clients on
// an earlier version do not send these headers.
func checkHeaders(h http.Header, req request) *Error {
	var p struct {
		Name string `json:"name"`
		Meta struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
	}
	_ = json.Unmarshal(req.Params, &p) // reported by Server.parse
	version := h.Get("Mcp-Protocol-Version")
	if max(version, p.Meta.Version) < modernProtocol {
		return nil
	}
	mismatch := func(name string) *Error {
		return &Error{Code: codeHeaderMismatch, Message: name + " header is missing or does not match the request body"}
	}
	if version != p.Meta.Version {
		return mismatch("Mcp-Protocol-Version")
	}
	if h.Get("Mcp-Method") != req.Method {
		return mismatch("Mcp-Method")
	}
	if req.Method != "events/list" && decodeHeader(h.Get("Mcp-Name")) != p.Name {
		return mismatch("Mcp-Name")
	}
	return nil
}

// decodeHeader undoes the transport's =?base64?...?= encoding.
func decodeHeader(v string) string {
	if enc, ok := strings.CutPrefix(v, "=?base64?"); ok {
		if enc, ok = strings.CutSuffix(enc, "?="); ok {
			if b, err := base64.StdEncoding.DecodeString(enc); err == nil {
				return string(b)
			}
		}
	}
	return v
}

func statusFor(e *Error) int {
	switch {
	case e == nil:
		return http.StatusOK
	case e.Code == codeMethodNotFound:
		return http.StatusNotFound
	case e.Code == codeInvalidParams:
		return http.StatusBadRequest
	}
	return http.StatusOK
}

func writeResponse(w http.ResponseWriter, status int, v response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Stdio handles events/* messages from in, and runs serve with everything else.
func (s *Server) Stdio(ctx context.Context, in io.Reader, out io.Writer, serve func(context.Context, io.Reader, io.Writer) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &lineWriter{w: out}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(s.route(ctx, in, pw, w))
	}()
	err := serve(ctx, pr, w)
	pr.CloseWithError(io.ErrClosedPipe)
	return err
}

func (s *Server) route(ctx context.Context, in io.Reader, rest io.Writer, out *lineWriter) error {
	ctx, cancel := context.WithCancel(ctx)
	var calls sync.WaitGroup
	defer calls.Wait()
	defer cancel()

	var mu sync.Mutex
	streams := map[string]context.CancelFunc{}

	r := bufio.NewReader(in)
	for {
		line, readErr := r.ReadBytes('\n')
		var req request
		_ = json.Unmarshal(line, &req) // invalid messages are for the MCP server
		switch {
		case req.isCall():
			key := string(req.ID)
			callCtx, stop := context.WithCancel(ctx)
			if req.Method == "events/stream" {
				mu.Lock()
				_, duplicate := streams[key]
				if !duplicate {
					streams[key] = stop
				}
				mu.Unlock()
				if duplicate {
					stop()
					out.send(response{JSONRPC: "2.0", ID: req.ID, Error: &Error{Code: -32600, Message: "request id is in use"}})
					break
				}
			}
			calls.Go(func() {
				defer stop()
				if req.Method != "events/stream" {
					result, e := s.call(callCtx, req.Method, req.Params)
					out.send(response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: e})
					return
				}
				e := s.stream(callCtx, req.ID, req.Params, out.send)
				mu.Lock()
				delete(streams, key)
				mu.Unlock()
				if e != nil {
					out.send(response{JSONRPC: "2.0", ID: req.ID, Error: e})
				} else if callCtx.Err() == nil {
					out.send(streamResult(req.ID))
				}
			})
		case req.Method == "notifications/cancelled" && stopStream(&mu, streams, req.Params):
		case len(line) > 0:
			if _, err := rest.Write(line); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		} else if readErr != nil {
			return readErr
		}
	}
}

func stopStream(mu *sync.Mutex, streams map[string]context.CancelFunc, raw json.RawMessage) bool {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return false
	}
	mu.Lock()
	defer mu.Unlock()
	stop, ok := streams[string(p.RequestID)]
	if ok {
		stop()
	}
	return ok
}

// lineWriter lets the MCP server and event streams share stdout: it writes whole
// lines only.
type lineWriter struct {
	mu  sync.Mutex
	w   io.Writer
	buf []byte // start of a line from Write
}

func (lw *lineWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	lw.buf = append(lw.buf, p...)
	if i := bytes.LastIndexByte(lw.buf, '\n'); i >= 0 {
		if _, err := lw.w.Write(lw.buf[:i+1]); err != nil {
			return 0, err
		}
		lw.buf = append(lw.buf[:0], lw.buf[i+1:]...)
	}
	return len(p), nil
}

func (lw *lineWriter) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	lw.mu.Lock()
	defer lw.mu.Unlock()
	_, err = lw.w.Write(append(b, '\n'))
	return err
}
