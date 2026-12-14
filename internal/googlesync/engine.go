package googlesync

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/damacus/tasks-expressive/internal/config"
	"github.com/damacus/tasks-expressive/internal/store"
)

const (
	defaultDebounceDelay   = 1500 * time.Millisecond
	defaultSoftDeleteDelay = 6 * time.Second
	defaultMaxConcurrency  = 4
	oauthTxnTTL            = 10 * time.Minute
	authExpiredMessage     = "Google authorization expired — please reconnect"
)

var (
	ErrDisabled     = errors.New("google tasks sync is disabled")
	ErrNotConnected = errors.New("google tasks account is not connected")
)

// StatusResponse matches the shared GET /api/integrations/google/status API contract.
type StatusResponse struct {
	Enabled      bool    `json:"enabled"`
	Connected    bool    `json:"connected"`
	Status       string  `json:"status"`
	Email        string  `json:"email"`
	LastSyncedAt *string `json:"lastSyncedAt"`
	LastError    string  `json:"lastError"`
}

// Options allows tests and callers to override Google endpoints, timers, and clock.
type Options struct {
	HTTPClient      *http.Client
	AuthURL         string
	TokenURL        string
	UserInfoURL     string
	BaseURL         string
	DebounceDelay   time.Duration
	SoftDeleteDelay time.Duration
	MaxConcurrency  int
	Now             func() time.Time
}

type userSyncState struct {
	execMu        sync.Mutex
	syncing       bool
	pending       bool
	pendingForce  bool
	debounceTimer *time.Timer
	debounceGen   uint64
	delayedTimer  *time.Timer
	delayedGen    uint64
}

// Service manages Google Tasks OAuth2 linking and asynchronous two-way synchronization.
type Service struct {
	cfg             *config.Config
	store           store.Store
	client          *Client
	logger          *slog.Logger
	debounceDelay   time.Duration
	softDeleteDelay time.Duration
	now             func() time.Time

	sem chan struct{}

	runCtx    context.Context
	runCancel context.CancelFunc
	stopOnce  sync.Once
	wg        sync.WaitGroup

	mu      sync.Mutex
	stopped bool
	started bool
	users   map[uuid.UUID]*userSyncState
}

// NewService constructs a Google Tasks sync service. If Google OAuth env vars are unset in cfg,
// the service is cleanly disabled (Enabled() == false) and all background work is a no-op.
func NewService(cfg *config.Config, st store.Store, logger *slog.Logger, opts Options) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	debounce := opts.DebounceDelay
	if debounce <= 0 {
		debounce = defaultDebounceDelay
	}
	softDel := opts.SoftDeleteDelay
	if softDel <= 0 {
		softDel = defaultSoftDeleteDelay
	}
	maxConc := opts.MaxConcurrency
	if maxConc <= 0 {
		maxConc = defaultMaxConcurrency
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	var client *Client
	if cfg != nil && cfg.GoogleSyncEnabled() {
		client = newClient(
			cfg.GoogleOAuthClientID,
			cfg.GoogleOAuthClientSecret,
			cfg.GoogleOAuthRedirectURL,
			opts.AuthURL,
			opts.TokenURL,
			opts.UserInfoURL,
			opts.BaseURL,
			opts.HTTPClient,
		)
	}

	runCtx, runCancel := context.WithCancel(context.Background())

	return &Service{
		cfg:             cfg,
		store:           st,
		client:          client,
		logger:          logger,
		debounceDelay:   debounce,
		softDeleteDelay: softDel,
		now:             nowFn,
		sem:             make(chan struct{}, maxConc),
		runCtx:          runCtx,
		runCancel:       runCancel,
		users:           make(map[uuid.UUID]*userSyncState),
	}
}

// Enabled reports whether Google Tasks sync is configured.
func (s *Service) Enabled() bool {
	return s != nil && s.cfg != nil && s.cfg.GoogleSyncEnabled() && s.client != nil
}

// CookieSecure reports whether OAuth cookies should set the Secure attribute.
func (s *Service) CookieSecure() bool {
	return s != nil && s.cfg != nil && s.cfg.CookieSecure
}

// Start launches the periodic background sync ticker for all connected users.
// Safe to call once; stops automatically when ctx is canceled or Stop() is called.
func (s *Service) Start(ctx context.Context) {
	if !s.Enabled() {
		return
	}
	s.mu.Lock()
	if s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()

	interval := s.cfg.GoogleSyncInterval
	if interval <= 0 {
		interval = config.DefaultGoogleSyncInterval
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				s.cancelRun()
				return
			case <-s.runCtx.Done():
				return
			case <-ticker.C:
				s.enqueueAllActiveUsers()
			}
		}
	}()
}

// Stop cancels all background timers/syncs and waits for active workers to finish.
func (s *Service) Stop() {
	if s == nil {
		return
	}
	s.cancelRun()
	s.wg.Wait()
}

func (s *Service) cancelRun() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopped = true
		for _, u := range s.users {
			if u.debounceTimer != nil {
				u.debounceTimer.Stop()
				u.debounceTimer = nil
			}
			if u.delayedTimer != nil {
				u.delayedTimer.Stop()
				u.delayedTimer = nil
			}
			u.pending = false
		}
		s.mu.Unlock()
		s.runCancel()
	})
}

func (s *Service) enqueueAllActiveUsers() {
	listCtx, cancel := context.WithTimeout(s.runCtx, 10*time.Second)
	defer cancel()

	conns, err := s.store.ListActiveGoogleConnections(listCtx)
	if err != nil {
		if s.runCtx.Err() == nil {
			s.logger.Warn("failed to list active Google connections for periodic sync", "error", err)
		}
		return
	}
	for _, c := range conns {
		s.enqueueUser(c.UserID, false)
	}
}

// Status returns the current Google Tasks sync connection status for a user.
func (s *Service) Status(ctx context.Context, userID uuid.UUID) (StatusResponse, error) {
	if !s.Enabled() {
		return StatusResponse{
			Enabled:   false,
			Connected: false,
			Status:    "disconnected",
		}, nil
	}
	conn, err := s.store.GetGoogleConnection(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return StatusResponse{
				Enabled:   true,
				Connected: false,
				Status:    "disconnected",
			}, nil
		}
		return StatusResponse{}, err
	}

	status := conn.Status
	if status == "" {
		status = "connected"
	}
	if s.isUserSyncing(userID) && status != "error" {
		status = "syncing"
	}

	var lastSynced *string
	if conn.LastSyncedAt != nil {
		formatted := conn.LastSyncedAt.UTC().Format(time.RFC3339)
		lastSynced = &formatted
	}

	return StatusResponse{
		Enabled:      true,
		Connected:    true,
		Status:       status,
		Email:        conn.GoogleEmail,
		LastSyncedAt: lastSynced,
		LastError:    conn.LastError,
	}, nil
}

// StartConnect prepares an AES-256-GCM sealed OAuth+PKCE+userID cookie and returns the Google authorize URL.
func (s *Service) StartConnect(userID uuid.UUID) (authURL string, sealedCookie string, err error) {
	if !s.Enabled() {
		return "", "", ErrDisabled
	}
	state, err := randomBase64URL(32)
	if err != nil {
		return "", "", fmt.Errorf("generate oauth state: %w", err)
	}
	verifier, err := randomBase64URL(48)
	if err != nil {
		return "", "", fmt.Errorf("generate pkce verifier: %w", err)
	}
	txn := oauthTransaction{
		State:        state,
		CodeVerifier: verifier,
		UserID:       userID,
		ExpiresAt:    s.now().Add(oauthTxnTTL).Unix(),
	}
	sealed, err := sealOAuthTransaction(s.cfg.GoogleCookieAEADKey, txn)
	if err != nil {
		return "", "", fmt.Errorf("seal google oauth cookie: %w", err)
	}
	return s.client.AuthorizeURL(state, verifier), sealed, nil
}

// CompleteCallback verifies the sealed OAuth cookie, state, and userID, exchanges the code,
// encrypts and upserts tokens, and kicks off an asynchronous initial sync.
// Returns "" on success, or an error code suitable for /?google_sync_error=<code>.
func (s *Service) CompleteCallback(ctx context.Context, userID uuid.UUID, sealedCookie, queryState, code, oauthErr string) string {
	if !s.Enabled() {
		return "disabled"
	}
	if oauthErr != "" {
		if oauthErr == "access_denied" {
			return "access_denied"
		}
		return "oauth_error"
	}
	if sealedCookie == "" {
		return "state_mismatch"
	}
	txn, err := openOAuthTransaction(s.cfg.GoogleCookieAEADKey, sealedCookie)
	if err != nil {
		s.logger.Warn("failed to decrypt Google OAuth cookie", "error", err)
		return "state_mismatch"
	}
	if s.now().Unix() > txn.ExpiresAt {
		return "state_mismatch"
	}
	if txn.UserID != userID {
		s.logger.Warn("Google OAuth callback user mismatch", "cookie_user", txn.UserID, "session_user", userID)
		return "user_mismatch"
	}
	if queryState == "" || subtle.ConstantTimeCompare([]byte(queryState), []byte(txn.State)) != 1 {
		return "state_mismatch"
	}
	if code == "" {
		return "invalid_callback"
	}

	tok, err := s.client.ExchangeCode(ctx, code, txn.CodeVerifier)
	if err != nil {
		s.logger.Warn("Google OAuth code exchange failed", "error", err)
		return "token_exchange_failed"
	}

	email, err := s.client.FetchUserEmail(ctx, tok.AccessToken)
	if err != nil {
		s.logger.Warn("Google UserInfo email lookup failed", "error", err)
	}

	accessEnc, err := encryptToken(s.cfg.GoogleTokenAEADKey, tok.AccessToken)
	if err != nil {
		s.logger.Error("encrypt Google access token", "error", err)
		return "server_error"
	}
	refreshEnc, err := encryptToken(s.cfg.GoogleTokenAEADKey, tok.RefreshToken)
	if err != nil {
		s.logger.Error("encrypt Google refresh token", "error", err)
		return "server_error"
	}

	expiry := s.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	if tok.ExpiresIn <= 0 {
		expiry = s.now().Add(time.Hour)
	}

	if _, err := s.store.UpsertGoogleConnection(ctx, store.UpsertGoogleConnectionInput{
		UserID:          userID,
		GoogleEmail:     email,
		AccessTokenEnc:  accessEnc,
		RefreshTokenEnc: refreshEnc,
		TokenExpiry:     expiry,
		Status:          "syncing",
		LastError:       "",
	}); err != nil {
		s.logger.Error("upsert Google connection failed", "error", err)
		return "server_error"
	}

	// Trigger immediate non-blocking initial sync.
	s.NotifyUserNow(userID)
	return ""
}

// TriggerManualSync validates that the feature is enabled and the user is connected,
// then schedules an immediate non-blocking sync.
func (s *Service) TriggerManualSync(ctx context.Context, userID uuid.UUID) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	if _, err := s.store.GetGoogleConnection(ctx, userID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotConnected
		}
		return err
	}
	s.NotifyUserNow(userID)
	return nil
}

// Disconnect cancels pending sync timers for the user and removes the Google connection
// while keeping all local task lists, tasks, and subtasks intact.
func (s *Service) Disconnect(ctx context.Context, userID uuid.UUID) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if st, ok := s.users[userID]; ok {
		if st.debounceTimer != nil {
			st.debounceTimer.Stop()
			st.debounceTimer = nil
		}
		if st.delayedTimer != nil {
			st.delayedTimer.Stop()
			st.delayedTimer = nil
		}
		st.pending = false
		st.pendingForce = false
	}
	s.mu.Unlock()

	return s.store.DeleteGoogleConnection(ctx, userID)
}

// NotifyUser schedules a non-blocking debounced sync for userID (~1.5s default).
// Safe to call from any HTTP handler; never performs network or DB I/O on the caller's goroutine.
func (s *Service) NotifyUser(userID uuid.UUID) {
	if !s.Enabled() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	st := s.getUserStateLocked(userID)
	if st.debounceTimer != nil {
		st.debounceTimer.Stop()
	}
	st.debounceGen++
	gen := st.debounceGen
	st.debounceTimer = time.AfterFunc(s.debounceDelay, func() {
		s.mu.Lock()
		if s.stopped || st.debounceGen != gen {
			s.mu.Unlock()
			return
		}
		st.debounceTimer = nil
		s.enqueueUserLocked(userID, st, false)
		s.mu.Unlock()
	})
}

// NotifyUserNow triggers an immediate non-blocking async sync for userID (e.g., manual Sync Now or connect).
func (s *Service) NotifyUserNow(userID uuid.UUID) {
	if !s.Enabled() {
		return
	}
	s.enqueueUser(userID, true)
}

// SyncUser executes a single synchronous two-way sync pass for userID (primarily for testing and diagnostics).
func (s *Service) SyncUser(ctx context.Context, userID uuid.UUID) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	s.mu.Lock()
	st := s.getUserStateLocked(userID)
	s.mu.Unlock()

	st.execMu.Lock()
	defer st.execMu.Unlock()

	nextDelayed, err := s.syncUserLocked(ctx, userID, true)
	if nextDelayed != nil {
		s.scheduleDelayedSync(userID, *nextDelayed)
	}
	return err
}

func (s *Service) isUserSyncing(userID uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.users[userID]
	return ok && st.syncing
}

func (s *Service) getUserStateLocked(userID uuid.UUID) *userSyncState {
	st, ok := s.users[userID]
	if !ok {
		st = &userSyncState{}
		s.users[userID] = st
	}
	return st
}

func (s *Service) enqueueUser(userID uuid.UUID, force bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	st := s.getUserStateLocked(userID)
	if force && st.debounceTimer != nil {
		st.debounceTimer.Stop()
		st.debounceTimer = nil
		st.debounceGen++
	}
	s.enqueueUserLocked(userID, st, force)
}

func (s *Service) enqueueUserLocked(userID uuid.UUID, st *userSyncState, force bool) {
	if s.stopped {
		return
	}
	if st.syncing {
		st.pending = true
		if force {
			st.pendingForce = true
		}
		return
	}
	st.syncing = true
	st.pending = false
	st.pendingForce = false

	s.wg.Add(1)
	go s.runWorker(userID, st, force)
}

func (s *Service) runWorker(userID uuid.UUID, st *userSyncState, initialForce bool) {
	defer s.wg.Done()
	force := initialForce

	for {
		// Acquire bounded concurrency semaphore
		select {
		case s.sem <- struct{}{}:
		case <-s.runCtx.Done():
			s.mu.Lock()
			st.syncing = false
			st.pending = false
			st.pendingForce = false
			s.mu.Unlock()
			return
		}

		syncCtx, cancel := context.WithTimeout(s.runCtx, 2*time.Minute)
		st.execMu.Lock()
		nextDelayed, err := s.syncUserLocked(syncCtx, userID, force)
		st.execMu.Unlock()
		cancel()

		<-s.sem

		if err != nil && s.runCtx.Err() == nil {
			s.logger.Warn("Google Tasks sync failed", "user_id", userID, "error", err)
		}
		if nextDelayed != nil {
			s.scheduleDelayedSync(userID, *nextDelayed)
		}

		s.mu.Lock()
		if st.pending && !s.stopped && s.runCtx.Err() == nil {
			force = st.pendingForce
			st.pending = false
			st.pendingForce = false
			s.mu.Unlock()
			continue
		}
		st.syncing = false
		s.mu.Unlock()
		return
	}
}

func (s *Service) scheduleDelayedSync(userID uuid.UUID, earliestDelete time.Time) {
	delay := earliestDelete.Add(s.softDeleteDelay + 50*time.Millisecond).Sub(s.now())
	if delay < 25*time.Millisecond {
		delay = 25 * time.Millisecond
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	st := s.getUserStateLocked(userID)
	if st.delayedTimer != nil {
		st.delayedTimer.Stop()
	}
	st.delayedGen++
	gen := st.delayedGen
	st.delayedTimer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		if s.stopped || st.delayedGen != gen {
			s.mu.Unlock()
			return
		}
		st.delayedTimer = nil
		s.enqueueUserLocked(userID, st, false)
		s.mu.Unlock()
	})
}
