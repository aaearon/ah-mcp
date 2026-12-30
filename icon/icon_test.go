package icon

import (
	"bytes"
	"encoding/json"
	"image"
	_ "image/png"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Claude ignores icons over 10 KB, or not between 64 and 128 px.
func TestIconFitsClaudesLimits(t *testing.T) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(png))
	if err != nil || format != "png" || cfg.Width != 128 || cfg.Height != 128 {
		t.Errorf("got %s %dx%d, %v", format, cfg.Width, cfg.Height, err)
	}
	if b, _ := json.Marshal(Icon()); len(png) > 10<<10 || len(b) > 15000 {
		t.Errorf("icon takes %d bytes, %d as JSON", len(png), len(b))
	}
}

func TestHandler(t *testing.T) {
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	for path, want := range map[string]string{"/favicon.ico": "image/x-icon", "/icon.png": "image/png", "/mcp": ""} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if got := w.Header().Get("Content-Type"); got != want {
			t.Errorf("%s: got %q", path, got)
		}
	}
}
