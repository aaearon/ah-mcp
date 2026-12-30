// Package icon holds the icon that clients show for the server: the Albert Heijn
// logo, a trademark of Albert Heijn (from Wikimedia Commons).
package icon

import (
	_ "embed"
	"encoding/base64"
	"net/http"

	"github.com/mark3labs/mcp-go/mcp"
)

//go:embed icon.png
var png []byte

//go:embed favicon.ico
var favicon []byte

// Icon returns the icon for the server info. It is inline, because Claude does not
// fetch icons from a URL.
func Icon() mcp.Icon {
	return mcp.Icon{
		Src:      "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
		MIMEType: "image/png",
		Sizes:    []string{"128x128"},
	}
}

// Handler serves the icon as a website icon, for clients that look for that, and
// passes other requests on to next.
func Handler(next http.Handler) http.Handler {
	serve := func(contentType string, data []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Cache-Control", "public, max-age=86400")
			_, _ = w.Write(data)
		}
	}
	mux := http.NewServeMux()
	mux.Handle("GET /favicon.ico", serve("image/x-icon", favicon))
	mux.Handle("GET /icon.png", serve("image/png", png))
	mux.Handle("/", next)
	return mux
}
