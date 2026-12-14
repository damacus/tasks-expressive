package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/damacus/tasks-expressive/internal/auth"
	"github.com/damacus/tasks-expressive/internal/googlesync"
)

func (s *Server) googleOAuthCookieName() string {
	if s.googleSync != nil && s.googleSync.CookieSecure() {
		return "__Host-tasks_google_oauth"
	}
	return "tasks_google_oauth"
}

func (s *Server) clearGoogleOAuthCookie(w http.ResponseWriter) {
	secure := s.googleSync != nil && s.googleSync.CookieSecure()
	http.SetCookie(w, &http.Cookie{
		Name:     s.googleOAuthCookieName(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) notifyGoogleSync(userID uuid.UUID) {
	if s.googleSync != nil && s.googleSync.Enabled() {
		s.googleSync.NotifyUser(userID)
	}
}

func (s *Server) handleGoogleStatus(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	w.Header().Set("Cache-Control", "no-store")

	if s.googleSync == nil {
		writeJSON(w, http.StatusOK, googlesync.StatusResponse{
			Enabled:   false,
			Connected: false,
			Status:    "disconnected",
		})
		return
	}

	status, err := s.googleSync.Status(r.Context(), sa.User.ID)
	if err != nil {
		s.logger.Error("failed to fetch Google sync status", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "Failed to load Google sync status")
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleGoogleConnect(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	if s.googleSync == nil || !s.googleSync.Enabled() {
		writeJSONError(w, http.StatusNotFound, "not_found", "Google Tasks sync is not configured")
		return
	}

	authURL, sealedCookie, err := s.googleSync.StartConnect(sa.User.ID)
	if err != nil {
		s.logger.Error("failed to initiate Google OAuth connect", "error", err)
		http.Redirect(w, r, "/?google_sync_error=server_error", http.StatusFound)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     s.googleOAuthCookieName(),
		Value:    sealedCookie,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		Secure:   s.googleSync.CookieSecure(),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	s.clearGoogleOAuthCookie(w)

	if s.googleSync == nil || !s.googleSync.Enabled() {
		http.Redirect(w, r, "/?google_sync_error=disabled", http.StatusFound)
		return
	}

	cookieVal := ""
	if c, err := r.Cookie(s.googleOAuthCookieName()); err == nil {
		cookieVal = c.Value
	}

	q := r.URL.Query()
	errCode := s.googleSync.CompleteCallback(
		r.Context(),
		sa.User.ID,
		cookieVal,
		q.Get("state"),
		q.Get("code"),
		q.Get("error"),
	)
	if errCode != "" {
		http.Redirect(w, r, "/?google_sync_error="+url.QueryEscape(errCode), http.StatusFound)
		return
	}
	http.Redirect(w, r, "/?google_sync=connected", http.StatusFound)
}

func (s *Server) handleGoogleSync(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	if s.googleSync == nil {
		writeJSONError(w, http.StatusNotFound, "not_found", "Google Tasks sync is not configured")
		return
	}

	if err := s.googleSync.TriggerManualSync(r.Context(), sa.User.ID); err != nil {
		switch {
		case errors.Is(err, googlesync.ErrDisabled):
			writeJSONError(w, http.StatusNotFound, "not_found", "Google Tasks sync is not configured")
		case errors.Is(err, googlesync.ErrNotConnected):
			writeJSONError(w, http.StatusConflict, "not_connected", "Google Tasks account is not connected")
		default:
			s.logger.Error("trigger Google sync failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "Failed to trigger Google sync")
		}
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]string{"status": "syncing"})
}

func (s *Server) handleGoogleDisconnect(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	if s.googleSync != nil {
		if err := s.googleSync.Disconnect(r.Context(), sa.User.ID); err != nil {
			s.logger.Error("disconnect Google sync failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "Failed to disconnect Google Tasks")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
