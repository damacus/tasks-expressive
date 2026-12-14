package web

import "embed"

// Assets holds all embedded static frontend files served by the HTTP server.
//
//go:embed index.html css js fonts
var Assets embed.FS
