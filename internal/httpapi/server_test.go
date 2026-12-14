package httpapi_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/damacus/tasks-expressive/internal/auth"
	"github.com/damacus/tasks-expressive/internal/auth/oidctest"
	"github.com/damacus/tasks-expressive/internal/config"
	"github.com/damacus/tasks-expressive/internal/httpapi"
	"github.com/damacus/tasks-expressive/internal/store"
	"github.com/damacus/tasks-expressive/web"
)

func testStaticFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":            {Data: []byte("<!doctype html><html><body>Tasks</body></html>")},
		"css/tailwind.css":      {Data: []byte("body{margin:0}")},
		"js/app.js":             {Data: []byte("console.log('ok');")},
		"fonts/inter-400.woff2": {Data: []byte("fake-woff2-bytes")},
	}
}

func newTestHarness(t *testing.T) (*httptest.Server, *oidctest.Server, *store.MemoryStore) {
	t.Helper()
	idp, err := oidctest.NewServer()
	if err != nil {
		t.Fatalf("oidctest.NewServer: %v", err)
	}
	t.Cleanup(idp.Close)

	st := store.NewMemoryStore()

	// Create placeholder httptest server so we know its exact URL for OIDC_REDIRECT_URL.
	var handler http.Handler
	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(appSrv.Close)

	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		m := map[string]string{
			"DATABASE_URL":      "postgres://localhost/tasks",
			"OIDC_ISSUER_URL":   idp.IssuerURL(),
			"OIDC_CLIENT_ID":    "tasks-app",
			"OIDC_REDIRECT_URL": appSrv.URL + "/auth/callback",
			"SESSION_SECRET":    strings.Repeat("z", 32),
			"COOKIE_SECURE":     "false", // httptest.NewServer uses plain HTTP
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("config.LoadFromLookup: %v", err)
	}

	authSvc := auth.NewService(cfg, st, nil, idp.HTTPServer.Client())
	handler = httpapi.NewServer(st, authSvc, testStaticFS(), nil)
	return appSrv, idp, st
}

func newCookieClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	return &http.Client{Jar: jar}
}

func loginViaOIDC(t *testing.T, client *http.Client, appURL string, idp *oidctest.Server, id oidctest.Identity) {
	t.Helper()
	idp.SetNextIdentity(id)
	resp, err := client.Get(appURL + "/auth/login")
	if err != nil {
		t.Fatalf("GET /auth/login: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected final 200 after OIDC login flow, got %d", resp.StatusCode)
	}
}

func doAPI(t *testing.T, client *http.Client, method, urlStr string, body any, withCSRF bool) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, urlStr, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if withCSRF {
		req.Header.Set("X-Requested-With", "fetch")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, urlStr, err)
	}
	return resp
}

func TestEndToEndOIDCAndCRUDAndMultiUserIsolation(t *testing.T) {
	appSrv, idp, st := newTestHarness(t)
	alice := newCookieClient(t)
	bob := newCookieClient(t)

	// 1. Unauthenticated /api/me -> 401 JSON (never 302)
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := noRedirectClient.Get(appSrv.URL + "/api/me")
	if err != nil {
		t.Fatalf("GET /api/me unauth: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauth /api/me, got %d", resp.StatusCode)
	}

	// 2. Full OIDC PKCE login for Alice (testing UserInfo fallback) & Bob
	loginViaOIDC(t, alice, appSrv.URL, idp, oidctest.Identity{
		Sub:             "oidc-alice",
		Email:           "alice@example.com",
		Name:            "Alice",
		OmitProfileInID: true,
	})
	loginViaOIDC(t, bob, appSrv.URL, idp, oidctest.Identity{
		Sub:   "oidc-bob",
		Email: "bob@example.com",
		Name:  "Bob",
	})

	// 3. GET /api/me & PATCH /api/me/preferences
	meResp := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/me", nil, false)
	defer meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/me status = %d", meResp.StatusCode)
	}
	var me store.UserWithPreferences
	if err := json.NewDecoder(meResp.Body).Decode(&me); err != nil {
		t.Fatalf("decode /api/me: %v", err)
	}
	if me.User.Sub != "oidc-alice" || me.User.Email != "alice@example.com" || me.Preferences.Theme != "frost" {
		t.Fatalf("unexpected /api/me payload: %+v", me)
	}

	// CSRF enforcement: missing header -> 403
	csrfFail := doAPI(t, alice, http.MethodPatch, appSrv.URL+"/api/me/preferences", map[string]any{"theme": "iris"}, false)
	csrfFail.Body.Close()
	if csrfFail.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF headers, got %d", csrfFail.StatusCode)
	}

	// Valid preferences update
	prefResp := doAPI(t, alice, http.MethodPatch, appSrv.URL+"/api/me/preferences", map[string]any{
		"theme":   "sage",
		"mode":    "dark",
		"ambient": false,
	}, true)
	defer prefResp.Body.Close()
	if prefResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/me/preferences status = %d", prefResp.StatusCode)
	}
	var prefs store.Preferences
	_ = json.NewDecoder(prefResp.Body).Decode(&prefs)
	if prefs.Theme != "sage" || prefs.Mode != "dark" || prefs.Ambient {
		t.Fatalf("unexpected updated prefs: %+v", prefs)
	}

	// 4. GET /api/workspace: 4 starter lists, empty non-null tasks slice
	wsResp := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/workspace", nil, false)
	wsBody, _ := io.ReadAll(wsResp.Body)
	wsResp.Body.Close()
	if !strings.Contains(string(wsBody), `"tasks":[]`) {
		t.Fatalf("expected non-null empty tasks array, got %s", string(wsBody))
	}
	var ws store.Workspace
	_ = json.Unmarshal(wsBody, &ws)
	if len(ws.Lists) != 4 {
		t.Fatalf("expected 4 starter lists, got %d", len(ws.Lists))
	}

	// 5. Validation returns 400 (never 500)
	badTask := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks", map[string]any{
		"title":   "   ",
		"listId":  ws.Lists[0].ID,
		"dueDate": "not-a-date",
	}, true)
	badTask.Body.Close()
	if badTask.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid task, got %d", badTask.StatusCode)
	}

	// 6. Create 2 tasks, verify prepend ordering & tri-state dueDate PATCH
	c1 := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks", map[string]any{
		"title":   "Write backend",
		"listId":  ws.Lists[0].ID,
		"dueDate": "2026-12-01",
		"starred": true,
	}, true)
	var task1 store.Task
	_ = json.NewDecoder(c1.Body).Decode(&task1)
	c1.Body.Close()
	if c1.StatusCode != http.StatusCreated || task1.DueDate == nil || *task1.DueDate != "2026-12-01" {
		t.Fatalf("unexpected task1 create: status=%d task=%+v", c1.StatusCode, task1)
	}

	c2 := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks", map[string]any{
		"title":   "Ship container",
		"listId":  ws.Lists[1].ID,
		"dueDate": "", // empty string treated same as null
	}, true)
	var task2 store.Task
	_ = json.NewDecoder(c2.Body).Decode(&task2)
	c2.Body.Close()
	if c2.StatusCode != http.StatusCreated || task2.DueDate != nil || !(task2.Position < task1.Position) {
		t.Fatalf("unexpected task2 create: status=%d task=%+v", c2.StatusCode, task2)
	}

	// Add subtask to task1
	stResp := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks/"+task1.ID.String()+"/subtasks", map[string]any{
		"title": "Run race tests",
	}, true)
	var sub store.Subtask
	_ = json.NewDecoder(stResp.Body).Decode(&sub)
	stResp.Body.Close()
	if stResp.StatusCode != http.StatusCreated || sub.Title != "Run race tests" {
		t.Fatalf("unexpected subtask create: status=%d sub=%+v", stResp.StatusCode, sub)
	}

	// PATCH omitting dueDate keeps "2026-12-01" and returns nested subtasks[]
	p1 := doAPI(t, alice, http.MethodPatch, appSrv.URL+"/api/tasks/"+task1.ID.String(), map[string]any{
		"notes": "Almost done",
	}, true)
	var patched1 store.Task
	_ = json.NewDecoder(p1.Body).Decode(&patched1)
	p1.Body.Close()
	if p1.StatusCode != http.StatusOK || patched1.DueDate == nil || *patched1.DueDate != "2026-12-01" || len(patched1.Subtasks) != 1 {
		t.Fatalf("omitted dueDate should persist and subtasks should be attached: %+v", patched1)
	}

	// PATCH with explicit dueDate: null clears due_date
	p2 := doAPI(t, alice, http.MethodPatch, appSrv.URL+"/api/tasks/"+task1.ID.String(), map[string]any{
		"dueDate": nil,
	}, true)
	var patched2 store.Task
	_ = json.NewDecoder(p2.Body).Decode(&patched2)
	p2.Body.Close()
	if p2.StatusCode != http.StatusOK || patched2.DueDate != nil {
		t.Fatalf("explicit null dueDate should clear: %+v", patched2)
	}

	// 7. Multi-user isolation: Bob cannot see, modify, or delete Alice's tasks or lists
	bobPatch := doAPI(t, bob, http.MethodPatch, appSrv.URL+"/api/tasks/"+task1.ID.String(), map[string]any{"title": "Hacked"}, true)
	bobPatch.Body.Close()
	if bobPatch.StatusCode != http.StatusNotFound {
		t.Fatalf("Bob must get 404 patching Alice's task, got %d", bobPatch.StatusCode)
	}
	bobCreateInAliceList := doAPI(t, bob, http.MethodPost, appSrv.URL+"/api/tasks", map[string]any{
		"title":  "Sneaky",
		"listId": ws.Lists[0].ID,
	}, true)
	bobCreateInAliceList.Body.Close()
	if bobCreateInAliceList.StatusCode != http.StatusBadRequest {
		t.Fatalf("Bob must get 400 creating task in Alice's list, got %d", bobCreateInAliceList.StatusCode)
	}

	// 8. Soft-delete, guard, bulk-delete, and Undo restore
	delResp := doAPI(t, alice, http.MethodDelete, appSrv.URL+"/api/tasks/"+task1.ID.String(), nil, true)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE task1 status = %d", delResp.StatusCode)
	}

	// Subtask mutation on soft-deleted task -> 404
	subOnDel := doAPI(t, alice, http.MethodPatch, appSrv.URL+"/api/tasks/"+task1.ID.String()+"/subtasks/"+sub.ID.String(), map[string]any{
		"completed": true,
	}, true)
	subOnDel.Body.Close()
	if subOnDel.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 mutating subtask of soft-deleted task, got %d", subOnDel.StatusCode)
	}

	// Restore task1 -> comes back with subtask intact!
	restResp := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks/restore", map[string]any{
		"ids": []string{task1.ID.String()},
	}, true)
	var restored struct {
		Tasks []store.Task `json:"tasks"`
	}
	_ = json.NewDecoder(restResp.Body).Decode(&restored)
	restResp.Body.Close()
	if restResp.StatusCode != http.StatusOK || len(restored.Tasks) != 1 || len(restored.Tasks[0].Subtasks) != 1 {
		t.Fatalf("expected restored task1 with 1 subtask, got status=%d body=%+v", restResp.StatusCode, restored)
	}

	// Bulk-delete both tasks
	bulkDel := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks/bulk-delete", map[string]any{
		"ids": []string{task1.ID.String(), task2.ID.String()},
	}, true)
	bulkDel.Body.Close()
	if bulkDel.StatusCode != http.StatusOK {
		t.Fatalf("bulk-delete status = %d", bulkDel.StatusCode)
	}

	// 9. Health vs Readiness probes during simulated DB outage
	st.SetPingError(errors.New("db failover"))
	liveResp, _ := http.Get(appSrv.URL + "/healthz")
	liveResp.Body.Close()
	if liveResp.StatusCode != http.StatusOK {
		t.Fatalf("liveness /healthz must stay 200 during DB failover, got %d", liveResp.StatusCode)
	}
	readyResp, _ := http.Get(appSrv.URL + "/healthz?ready=1")
	readyResp.Body.Close()
	if readyResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("readiness /healthz?ready=1 must return 503 during DB outage, got %d", readyResp.StatusCode)
	}
	st.SetPingError(nil)
	readyOK, _ := http.Get(appSrv.URL + "/readyz")
	readyOK.Body.Close()
	if readyOK.StatusCode != http.StatusOK {
		t.Fatalf("readiness /readyz expected 200, got %d", readyOK.StatusCode)
	}

	// 10. Static asset caching, ETag 304, Security Headers/CSP, and strict 404 on unknown /api/*
	fontResp, _ := http.Get(appSrv.URL + "/fonts/inter-400.woff2")
	fontResp.Body.Close()
	if !strings.Contains(fontResp.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("expected immutable Cache-Control on /fonts/*, got %q", fontResp.Header.Get("Cache-Control"))
	}

	jsResp, _ := http.Get(appSrv.URL + "/js/app.js")
	jsETag := jsResp.Header.Get("ETag")
	jsResp.Body.Close()
	if jsResp.Header.Get("Cache-Control") != "public, max-age=0, must-revalidate" || jsETag == "" {
		t.Fatalf("expected must-revalidate + ETag on /js/*, got cc=%q etag=%q", jsResp.Header.Get("Cache-Control"), jsETag)
	}
	req304, _ := http.NewRequest(http.MethodGet, appSrv.URL+"/js/app.js", nil)
	req304.Header.Set("If-None-Match", jsETag)
	resp304, _ := http.DefaultClient.Do(req304)
	resp304.Body.Close()
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified on matching ETag, got %d", resp304.StatusCode)
	}

	idxResp, _ := http.Get(appSrv.URL + "/")
	idxResp.Body.Close()
	if idxResp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("expected no-cache on /, got %q", idxResp.Header.Get("Cache-Control"))
	}
	if csp := idxResp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "style-src 'self' 'unsafe-inline'") {
		t.Fatalf("unexpected CSP header: %q", csp)
	}

	unkAPI, _ := http.Get(appSrv.URL + "/api/does-not-exist")
	unkAPI.Body.Close()
	if unkAPI.StatusCode != http.StatusNotFound || !strings.Contains(unkAPI.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("expected 404 JSON on unknown /api/*, got %d %q", unkAPI.StatusCode, unkAPI.Header.Get("Content-Type"))
	}

	// 11. Logout -> subsequent /api/me returns 401
	logoutResp := doAPI(t, alice, http.MethodPost, appSrv.URL+"/auth/logout", nil, true)
	logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /auth/logout status = %d", logoutResp.StatusCode)
	}
	afterLogout := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/me", nil, false)
	afterLogout.Body.Close()
	if afterLogout.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterLogout.StatusCode)
	}
}

func TestEmbeddedWebAssetsServing(t *testing.T) {
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		m := map[string]string{
			"DATABASE_URL":    "postgres://localhost/tasks",
			"SESSION_SECRET":  strings.Repeat("w", 32),
			"DEV_AUTH_BYPASS": "true",
			"COOKIE_SECURE":   "false",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	st := store.NewMemoryStore()
	srv := httpapi.NewServer(st, auth.NewService(cfg, st, nil, nil), web.Assets, nil)

	checks := []struct {
		path      string
		wantCT    string
		wantCache string
	}{
		{"/", "text/html", "no-cache"},
		{"/css/tailwind.css", "text/css", "must-revalidate"},
		{"/css/tokens.css", "text/css", "must-revalidate"},
		{"/js/theme-init.js", "text/javascript", "must-revalidate"},
		{"/js/app.js", "text/javascript", "must-revalidate"},
		{"/fonts/material-symbols-rounded.woff2", "font/woff2", "immutable"},
	}
	for _, tc := range checks {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("GET %s: status=%d len=%d", tc.path, rec.Code, rec.Body.Len())
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), tc.wantCT) {
			t.Fatalf("GET %s Content-Type = %q, want %q", tc.path, rec.Header().Get("Content-Type"), tc.wantCT)
		}
		if !strings.Contains(rec.Header().Get("Cache-Control"), tc.wantCache) {
			t.Fatalf("GET %s Cache-Control = %q, want %q", tc.path, rec.Header().Get("Cache-Control"), tc.wantCache)
		}
	}
}
