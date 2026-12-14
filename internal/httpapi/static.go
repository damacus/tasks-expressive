package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

type staticAsset struct {
	data        []byte
	etag        string
	contentType string
	cacheCtrl   string
}

type staticHandler struct {
	assets map[string]staticAsset
}

func newStaticHandler(assetsFS fs.FS) *staticHandler {
	h := &staticHandler{
		assets: make(map[string]staticAsset),
	}
	if assetsFS == nil {
		return h
	}

	_ = fs.WalkDir(assetsFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(assetsFS, p)
		if readErr != nil {
			return nil
		}
		cleanPath := "/" + strings.TrimPrefix(path.Clean(p), "/")
		sum := sha256.Sum256(data)
		etag := `"` + hex.EncodeToString(sum[:16]) + `"`

		ct := contentTypeForPath(cleanPath, data)
		cc := cacheControlForPath(cleanPath)

		h.assets[cleanPath] = staticAsset{
			data:        data,
			etag:        etag,
			contentType: ct,
			cacheCtrl:   cc,
		}
		return nil
	})
	return h
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}

	p := path.Clean(r.URL.Path)
	// Never serve SPA/static fallback for API, auth, or health namespaces.
	if p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/auth" || strings.HasPrefix(p, "/auth/") ||
		p == "/healthz" || p == "/readyz" {
		writeJSONError(w, http.StatusNotFound, "not_found", "Endpoint not found")
		return
	}

	if p == "/" {
		p = "/index.html"
	}

	asset, ok := h.assets[p]
	if !ok {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Cache-Control", asset.cacheCtrl)
	w.Header().Set("ETag", asset.etag)

	if match := r.Header.Get("If-None-Match"); match != "" && etagMatches(match, asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(asset.data)
	}
}

func contentTypeForPath(p string, data []byte) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json; charset=utf-8"
	case ".ico":
		return "image/x-icon"
	case ".png":
		return "image/png"
	}
	if ct := mime.TypeByExtension(path.Ext(p)); ct != "" {
		return ct
	}
	return http.DetectContentType(data)
}

func cacheControlForPath(p string) string {
	switch {
	case strings.HasPrefix(p, "/fonts/"):
		return "public, max-age=31536000, immutable"
	case strings.HasPrefix(p, "/css/"), strings.HasPrefix(p, "/js/"):
		return "public, max-age=0, must-revalidate"
	case p == "/index.html":
		return "no-cache"
	default:
		return "public, max-age=0, must-revalidate"
	}
}

func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		p = strings.TrimPrefix(p, "W/")
		if p == "*" || p == etag {
			return true
		}
	}
	return false
}
