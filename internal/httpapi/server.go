package httpapi

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/damacus/tasks-expressive/internal/auth"
	"github.com/damacus/tasks-expressive/internal/googlesync"
	"github.com/damacus/tasks-expressive/internal/store"
)

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' https: data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

// Option configures optional Server integrations.
type Option func(*Server)

// WithGoogleSync attaches an asynchronous Google Tasks sync service to the HTTP server.
func WithGoogleSync(gs *googlesync.Service) Option {
	return func(s *Server) {
		s.googleSync = gs
	}
}

// Server wires HTTP routes, middleware, authentication, and embedded frontend assets.
type Server struct {
	store      store.Store
	auth       *auth.Service
	googleSync *googlesync.Service
	logger     *slog.Logger
	handler    http.Handler
}

// NewServer builds the full net/http Handler for Tasks Expressive.
func NewServer(st store.Store, authSvc *auth.Service, assetsFS fs.FS, logger *slog.Logger, opts ...Option) *Server {
	if logger == nil {
		logger = slog.Default()
	}

	s := &Server{
		store:  st,
		auth:   authSvc,
		logger: logger,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	mux := http.NewServeMux()

	// Health & readiness probes
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)

	// Authentication endpoints
	mux.HandleFunc("GET /auth/login", authSvc.HandleLogin)
	mux.HandleFunc("GET /auth/callback", authSvc.HandleCallback)
	mux.Handle("POST /auth/logout", authSvc.RequireCSRF(http.HandlerFunc(authSvc.HandleLogout)))
	mux.HandleFunc("/auth/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not_found", "Auth endpoint not found")
	})

	// Helper wrapping API routes with CSRF (for mutating methods) + RequireAuth
	apiRoute := func(fn http.HandlerFunc) http.Handler {
		return authSvc.RequireCSRF(authSvc.RequireAuth(fn))
	}

	// User & Preferences
	mux.Handle("GET /api/me", apiRoute(s.handleGetMe))
	mux.Handle("PATCH /api/me/preferences", apiRoute(s.handlePatchPreferences))

	// Workspace & Lists
	mux.Handle("GET /api/workspace", apiRoute(s.handleGetWorkspace))
	mux.Handle("GET /api/lists", apiRoute(s.handleGetLists))
	mux.Handle("POST /api/lists", apiRoute(s.handleCreateList))
	mux.Handle("PATCH /api/lists/{id}", apiRoute(s.handlePatchList))
	mux.Handle("DELETE /api/lists/{id}", apiRoute(s.handleDeleteList))

	// Tasks (bulk endpoints registered explicitly alongside {id})
	mux.Handle("GET /api/tasks", apiRoute(s.handleGetTasks))
	mux.Handle("POST /api/tasks", apiRoute(s.handleCreateTask))
	mux.Handle("POST /api/tasks/bulk-delete", apiRoute(s.handleBulkDeleteTasks))
	mux.Handle("POST /api/tasks/restore", apiRoute(s.handleRestoreTasks))
	mux.Handle("PATCH /api/tasks/{id}", apiRoute(s.handlePatchTask))
	mux.Handle("DELETE /api/tasks/{id}", apiRoute(s.handleDeleteTask))

	// Subtasks
	mux.Handle("POST /api/tasks/{taskId}/subtasks", apiRoute(s.handleCreateSubtask))
	mux.Handle("PATCH /api/tasks/{taskId}/subtasks/{subtaskId}", apiRoute(s.handlePatchSubtask))
	mux.Handle("DELETE /api/tasks/{taskId}/subtasks/{subtaskId}", apiRoute(s.handleDeleteSubtask))

	// Google Tasks Sync integration
	mux.Handle("GET /api/integrations/google/status", apiRoute(s.handleGoogleStatus))
	mux.Handle("GET /api/integrations/google/connect", apiRoute(s.handleGoogleConnect))
	mux.Handle("GET /api/integrations/google/callback", apiRoute(s.handleGoogleCallback))
	mux.Handle("POST /api/integrations/google/sync", apiRoute(s.handleGoogleSync))
	mux.Handle("POST /api/integrations/google/disconnect", apiRoute(s.handleGoogleDisconnect))

	// Strict JSON 404 for unknown API paths (never SPA fallback)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not_found", "API endpoint not found")
	})

	// Embedded frontend assets
	static := newStaticHandler(assetsFS)
	mux.Handle("/", static)

	s.handler = s.withSecurityHeaders(s.withRecovery(mux))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("http handler panic recovered", "panic", rec, "method", r.Method, "path", r.URL.Path)
				writeJSONError(w, http.StatusInternalServerError, "internal_error", "Internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ready := r.URL.Query().Get("ready")
	if ready == "1" || ready == "true" {
		s.handleReadyz(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		s.logger.Warn("readiness database ping failed", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "degraded",
			"db":     "unreachable",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
		"db":     "ok",
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}
