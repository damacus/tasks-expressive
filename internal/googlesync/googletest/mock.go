package googletest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

// MockList represents a Google TaskList in the in-process mock Google server.
type MockList struct {
	ID      string `json:"id"`
	ETag    string `json:"etag"`
	Title   string `json:"title"`
	Updated string `json:"updated"`
}

// MockTask represents a Google Task (or subtask when Parent != "") in the mock Google server.
type MockTask struct {
	ID        string `json:"id"`
	ETag      string `json:"etag"`
	Title     string `json:"title"`
	Updated   string `json:"updated"`
	Parent    string `json:"parent,omitempty"`
	Position  string `json:"position,omitempty"`
	Notes     string `json:"notes,omitempty"`
	Status    string `json:"status"`
	Due       string `json:"due,omitempty"`
	Completed string `json:"completed,omitempty"`
	Deleted   bool   `json:"deleted,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
}

type authCodeRecord struct {
	CodeChallenge string
	RedirectURI   string
	ClientID      string
}

// Server is an in-process mock Google OAuth2 + UserInfo + Google Tasks API v1 server.
type Server struct {
	HTTPServer *httptest.Server

	mu              sync.Mutex
	seq             int
	email           string
	accessToken     string
	refreshToken    string
	failRefreshCode string // e.g. "invalid_grant"
	failAllAuth     bool
	apiDelay        time.Duration
	authCodes       map[string]authCodeRecord
	lists           map[string]*MockList
	tasks           map[string]map[string]*MockTask // listID -> taskID -> task
	deletedCalls    []string                        // "list:<id>" or "task:<listID>/<taskID>"
	refreshCount    int
	requestCount    int
}

// NewServer starts an httptest.Server implementing Google OAuth2 + UserInfo + Tasks API v1.
func NewServer() *Server {
	s := &Server{
		email:        "alice.google@gmail.com",
		accessToken:  "google-access-token-1",
		refreshToken: "google-refresh-token-1",
		authCodes:    make(map[string]authCodeRecord),
		lists:        make(map[string]*MockList),
		tasks:        make(map[string]map[string]*MockTask),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/o/oauth2/v2/auth", s.handleAuthorize)
	mux.HandleFunc("/token", s.handleToken)
	mux.HandleFunc("/oauth2/v2/userinfo", s.handleUserInfo)
	mux.HandleFunc("/tasks/v1/users/@me/lists", s.handleListsCollection)
	mux.HandleFunc("/tasks/v1/users/@me/lists/", s.handleListItem)
	mux.HandleFunc("/tasks/v1/lists/", s.handleListTasks)

	s.HTTPServer = httptest.NewServer(mux)
	return s
}

func (s *Server) Close()       { s.HTTPServer.Close() }
func (s *Server) AuthURL() string     { return s.HTTPServer.URL + "/o/oauth2/v2/auth" }
func (s *Server) TokenURL() string    { return s.HTTPServer.URL + "/token" }
func (s *Server) UserInfoURL() string { return s.HTTPServer.URL + "/oauth2/v2/userinfo" }
func (s *Server) BaseURL() string     { return s.HTTPServer.URL + "/tasks/v1" }

func (s *Server) SetEmail(email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.email = email
}

func (s *Server) SetFailRefresh(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failRefreshCode = code
}

func (s *Server) SetFailAllAuth(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failAllAuth = fail
}

func (s *Server) SetAPIDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiDelay = d
}

func (s *Server) RefreshCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshCount
}

func (s *Server) RequestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requestCount
}

func (s *Server) DeletedCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]string, len(s.deletedCalls))
	copy(cp, s.deletedCalls)
	return cp
}

func (s *Server) PutList(l MockList) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.Updated == "" {
		l.Updated = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if l.ETag == "" {
		l.ETag = fmt.Sprintf(`"etag-%s"`, l.ID)
	}
	cp := l
	s.lists[l.ID] = &cp
	if _, ok := s.tasks[l.ID]; !ok {
		s.tasks[l.ID] = make(map[string]*MockTask)
	}
}

func (s *Server) DeleteListDirect(listID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.lists, listID)
	delete(s.tasks, listID)
}

func (s *Server) PutTask(listID string, t MockTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.Updated == "" {
		t.Updated = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if t.ETag == "" {
		s.seq++
		t.ETag = fmt.Sprintf(`"etag-%s-%d"`, t.ID, s.seq)
	}
	if t.Status == "" {
		t.Status = "needsAction"
	}
	if _, ok := s.tasks[listID]; !ok {
		s.tasks[listID] = make(map[string]*MockTask)
	}
	cp := t
	s.tasks[listID][t.ID] = &cp
}

func (s *Server) ListsSnapshot() map[string]MockList {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]MockList, len(s.lists))
	for k, v := range s.lists {
		out[k] = *v
	}
	return out
}

func (s *Server) TasksSnapshot(listID string) map[string]MockTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]MockTask)
	for k, v := range s.tasks[listID] {
		out[k] = *v
	}
	return out
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	redirectURI := q.Get("redirect_uri")
	challenge := q.Get("code_challenge")
	method := q.Get("code_challenge_method")
	if method != "S256" || challenge == "" || redirectURI == "" || state == "" {
		http.Error(w, "invalid authorize params", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	s.seq++
	code := fmt.Sprintf("mock-google-code-%d", s.seq)
	s.authCodes[code] = authCodeRecord{
		CodeChallenge: challenge,
		RedirectURI:   redirectURI,
		ClientID:      q.Get("client_id"),
	}
	s.mu.Unlock()

	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	rq := u.Query()
	rq.Set("code", code)
	rq.Set("state", state)
	u.RawQuery = rq.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	grantType := r.FormValue("grant_type")

	s.mu.Lock()
	defer s.mu.Unlock()

	switch grantType {
	case "authorization_code":
		code := r.FormValue("code")
		verifier := r.FormValue("code_verifier")
		rec, ok := s.authCodes[code]
		if !ok {
			writeMockJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "unknown code"})
			return
		}
		delete(s.authCodes, code)
		sum := sha256.Sum256([]byte(verifier))
		expectedChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
		if expectedChallenge != rec.CodeChallenge {
			writeMockJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "pkce mismatch"})
			return
		}
		writeMockJSON(w, http.StatusOK, map[string]any{
			"access_token":  s.accessToken,
			"refresh_token": s.refreshToken,
			"expires_in":    3600,
			"token_type":    "Bearer",
		})
	case "refresh_token":
		s.refreshCount++
		if s.failRefreshCode != "" {
			writeMockJSON(w, http.StatusBadRequest, map[string]string{
				"error":             s.failRefreshCode,
				"error_description": "Token has been expired or revoked.",
			})
			return
		}
		if r.FormValue("refresh_token") != s.refreshToken {
			writeMockJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		s.seq++
		s.accessToken = fmt.Sprintf("google-access-token-%d", s.seq)
		writeMockJSON(w, http.StatusOK, map[string]any{
			"access_token": s.accessToken,
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	default:
		writeMockJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
	}
}

func (s *Server) checkBearerLocked(r *http.Request) bool {
	s.requestCount++
	if s.failAllAuth {
		return false
	}
	return r.Header.Get("Authorization") == "Bearer "+s.accessToken
}

func (s *Server) maybeDelay() {
	s.mu.Lock()
	d := s.apiDelay
	s.mu.Unlock()
	if d > 0 {
		time.Sleep(d)
	}
}

func (s *Server) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.checkBearerLocked(r) {
		writeMockJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": 401, "status": "UNAUTHENTICATED", "message": "Invalid Credentials"}})
		return
	}
	writeMockJSON(w, http.StatusOK, map[string]string{"email": s.email})
}

func (s *Server) handleListsCollection(w http.ResponseWriter, r *http.Request) {
	s.maybeDelay()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.checkBearerLocked(r) {
		writeMockJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": 401, "status": "UNAUTHENTICATED"}})
		return
	}
	switch r.Method {
	case http.MethodGet:
		items := make([]MockList, 0, len(s.lists))
		for _, l := range s.lists {
			items = append(items, *l)
		}
		writeMockJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var body struct {
			Title string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.seq++
		id := fmt.Sprintf("glist-%d", s.seq)
		l := &MockList{
			ID:      id,
			ETag:    fmt.Sprintf(`"etag-%s-%d"`, id, s.seq),
			Title:   body.Title,
			Updated: time.Now().UTC().Format(time.RFC3339Nano),
		}
		s.lists[id] = l
		s.tasks[id] = make(map[string]*MockTask)
		writeMockJSON(w, http.StatusOK, l)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleListItem(w http.ResponseWriter, r *http.Request) {
	s.maybeDelay()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.checkBearerLocked(r) {
		writeMockJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": 401, "status": "UNAUTHENTICATED"}})
		return
	}
	listID := strings.TrimPrefix(r.URL.Path, "/tasks/v1/users/@me/lists/")
	l, ok := s.lists[listID]
	if !ok {
		writeMockJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND"}})
		return
	}
	switch r.Method {
	case http.MethodPatch:
		var body struct {
			Title string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.seq++
		l.Title = body.Title
		l.ETag = fmt.Sprintf(`"etag-%s-%d"`, listID, s.seq)
		l.Updated = time.Now().UTC().Format(time.RFC3339Nano)
		writeMockJSON(w, http.StatusOK, l)
	case http.MethodDelete:
		s.deletedCalls = append(s.deletedCalls, "list:"+listID)
		delete(s.lists, listID)
		delete(s.tasks, listID)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	s.maybeDelay()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.checkBearerLocked(r) {
		writeMockJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": 401, "status": "UNAUTHENTICATED"}})
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, "/tasks/v1/lists/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[1] != "tasks" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	listID := parts[0]
	if _, ok := s.lists[listID]; !ok {
		writeMockJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND"}})
		return
	}
	if _, ok := s.tasks[listID]; !ok {
		s.tasks[listID] = make(map[string]*MockTask)
	}

	// Collection: /tasks/v1/lists/{listID}/tasks
	if len(parts) == 2 {
		switch r.Method {
		case http.MethodGet:
			items := make([]MockTask, 0, len(s.tasks[listID]))
			for _, t := range s.tasks[listID] {
				items = append(items, *t)
			}
			writeMockJSON(w, http.StatusOK, map[string]any{"items": items})
		case http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.seq++
			id := fmt.Sprintf("gtask-%d", s.seq)
			t := &MockTask{
				ID:      id,
				ETag:    fmt.Sprintf(`"etag-%s-%d"`, id, s.seq),
				Parent:  r.URL.Query().Get("parent"),
				Status:  "needsAction",
				Updated: time.Now().UTC().Format(time.RFC3339Nano),
			}
			applyTaskBody(t, body)
			s.tasks[listID][id] = t
			writeMockJSON(w, http.StatusOK, t)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}

	// Item: /tasks/v1/lists/{listID}/tasks/{taskID}
	taskID := parts[2]
	t, ok := s.tasks[listID][taskID]
	if !ok {
		writeMockJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND"}})
		return
	}

	switch r.Method {
	case http.MethodPatch:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.seq++
		applyTaskBody(t, body)
		t.ETag = fmt.Sprintf(`"etag-%s-%d"`, taskID, s.seq)
		t.Updated = time.Now().UTC().Format(time.RFC3339Nano)
		writeMockJSON(w, http.StatusOK, t)
	case http.MethodDelete:
		s.deletedCalls = append(s.deletedCalls, "task:"+listID+"/"+taskID)
		t.Deleted = true
		t.Updated = time.Now().UTC().Format(time.RFC3339Nano)
		// Also mark child subtasks deleted as Google Tasks does
		for _, child := range s.tasks[listID] {
			if child.Parent == taskID {
				child.Deleted = true
				child.Updated = t.Updated
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func applyTaskBody(t *MockTask, body map[string]any) {
	if v, ok := body["title"].(string); ok {
		t.Title = v
	}
	if v, ok := body["notes"].(string); ok {
		t.Notes = v
	}
	if v, ok := body["status"].(string); ok {
		t.Status = v
	}
	if rawDue, exists := body["due"]; exists {
		if rawDue == nil {
			t.Due = ""
		} else if s, ok := rawDue.(string); ok {
			t.Due = s
		}
	}
	if rawComp, exists := body["completed"]; exists {
		if rawComp == nil {
			t.Completed = ""
		} else if s, ok := rawComp.(string); ok {
			t.Completed = s
		}
	}
}

func writeMockJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
