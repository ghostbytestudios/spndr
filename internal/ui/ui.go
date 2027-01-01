package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
)

//go:embed all:*
var embedded embed.FS

const contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self' data:; connect-src 'self'; manifest-src 'self'; worker-src 'self' blob:; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

var types = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".json":  "application/json; charset=utf-8",
	".woff2": "font/woff2",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".txt":   "text/plain; charset=utf-8",
}

func root() fs.FS {
	if dir := os.Getenv("SPNDR_UI_DIR"); dir != "" {
		if _, err := os.Stat(path.Join(dir, "index.html")); err == nil {
			return os.DirFS(dir)
		}
	}
	dist, err := fs.Sub(embedded, "dist")
	if err != nil {
		return nil
	}
	if _, err := fs.Stat(dist, "index.html"); err != nil {
		return nil
	}
	return dist
}

func Built() bool { return root() != nil }

func Serve(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == "/ui" {
		w.Header().Set("Location", "/ui/")
		w.WriteHeader(http.StatusFound)
		return true
	}
	if !strings.HasPrefix(r.URL.Path, "/ui/") {
		return false
	}
	files := root()
	if files == nil {
		body, _ := embedded.ReadFile("placeholder.html")
		write(w, r, http.StatusServiceUnavailable, ".html", body)
		return true
	}
	name := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/ui/")), "/")
	body, err := fs.ReadFile(files, name)
	if name == "" || err != nil {
		name = "index.html"
		body, err = fs.ReadFile(files, name)
	}
	if err != nil {
		http.Error(w, "The dashboard file could not be read.", http.StatusInternalServerError)
		return true
	}
	write(w, r, http.StatusOK, path.Ext(name), body)
	return true
}

func write(w http.ResponseWriter, r *http.Request, status int, extension string, body []byte) {
	kind, ok := types[extension]
	if !ok {
		kind = "application/octet-stream"
	}
	cache := "public, max-age=3600"
	if extension == ".html" {
		cache = "no-store"
	}
	header := w.Header()
	header.Set("Content-Type", kind)
	header.Set("Cache-Control", cache)
	header.Set("Content-Security-Policy", contentPolicy)
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Cross-Origin-Opener-Policy", "same-origin")
	header.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
