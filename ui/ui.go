// Package ui is the web interface, built from src with "make ui".
package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed all:dist
var files embed.FS

// Only this program's own files may run or be loaded, so that text from
// containers can never act as the person who reads it.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Handler serves the interface. It contains nothing secret.
func Handler() http.Handler {
	dist, _ := fs.Sub(files, "dist") // cannot fail for a constant
	server := http.FileServerFS(dist)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			if _, err := fs.Stat(dist, "index.html"); err != nil {
				http.Error(w, "This program was built without its web interface. Build it with: make ui build", http.StatusNotFound)
				return
			}
		} else if i, err := fs.Stat(dist, name); err != nil || i.IsDir() {
			http.NotFound(w, r)
			return
		}
		h.Set("Cache-Control", "no-cache")
		if strings.HasPrefix(name, "assets/") { // their names change with their content
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		server.ServeHTTP(w, r)
	})
}
