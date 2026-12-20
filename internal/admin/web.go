package admin

import (
	"embed"
	"net/http"
)

//go:embed web/*
var web embed.FS

// Only these public, static assets are served before bearer authentication.
func serveUI(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	var file, kind string
	switch r.URL.Path {
	case "/":
		file, kind = "index.html", "text/html"
	case "/app.css":
		file, kind = "app.css", "text/css"
	case "/app.js":
		file, kind = "app.js", "text/javascript"
	default:
		return false
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; object-src 'none'")
	w.Header().Set("Content-Type", kind+"; charset=utf-8")
	data, err := web.ReadFile("web/" + file)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	w.Write(data)
	return true
}
