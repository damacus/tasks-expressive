package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/damacus/tasks-expressive/internal/auth"
	"github.com/damacus/tasks-expressive/internal/auth/oidctest"
	"github.com/damacus/tasks-expressive/internal/config"
	"github.com/damacus/tasks-expressive/internal/googlesync"
	"github.com/damacus/tasks-expressive/internal/googlesync/googletest"
	"github.com/damacus/tasks-expressive/internal/httpapi"
	"github.com/damacus/tasks-expressive/internal/store"
)

func newGoogleSyncHarness(t *testing.T, enableGoogle bool) (*httptest.Server, *oidctest.Server, *googletest.Server, *store.MemoryStore, *googlesync.Service) {
	t.Helper()

	idp, err := oidctest.NewServer()
	if err != nil {
		t.Fatalf("oidctest.NewServer: %v", err)
	}
	t.Cleanup(idp.Close)

	mockGoogle := googletest.NewServer()
	t.Cleanup(mockGoogle.Close)

	st := store.NewMemoryStore()

	var handler http.Handler
	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(appSrv.Close)

	envMap := map[string]string{
		"DATABASE_URL":      "postgres://localhost/tasks",
		"OIDC_ISSUER_URL":   idp.IssuerURL(),
		"OIDC_CLIENT_ID":    "tasks-app",
		"OIDC_REDIRECT_URL": appSrv.URL + "/auth/callback",
		"SESSION_SECRET":    strings.Repeat("g", 32),
		"COOKIE_SECURE":     "false",
	}
	if enableGoogle {
		envMap["GOOGLE_OAUTH_CLIENT_ID"] = "google-test-client"
		envMap["GOOGLE_OAUTH_CLIENT_SECRET"] = "google-test-secret"
		envMap["GOOGLE_OAUTH_REDIRECT_URL"] = appSrv.URL + "/api/integrations/google/callback"
		envMap["GOOGLE_SYNC_INTERVAL"] = "1h"
	}

	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		v, ok := envMap[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("config.LoadFromLookup: %v", err)
	}

	authSvc := auth.NewService(cfg, st, nil, idp.HTTPServer.Client())
	googleSvc := googlesync.NewService(cfg, st, nil, googlesync.Options{
		HTTPClient:      mockGoogle.HTTPServer.Client(),
		AuthURL:         mockGoogle.AuthURL(),
		TokenURL:        mockGoogle.TokenURL(),
		UserInfoURL:     mockGoogle.UserInfoURL(),
		BaseURL:         mockGoogle.BaseURL(),
		DebounceDelay:   40 * time.Millisecond,
		SoftDeleteDelay: 200 * time.Millisecond,
	})
	t.Cleanup(googleSvc.Stop)

	handler = httpapi.NewServer(st, authSvc, testStaticFS(), nil, httpapi.WithGoogleSync(googleSvc))
	return appSrv, idp, mockGoogle, st, googleSvc
}

func TestGoogleSyncDisabledBehavior(t *testing.T) {
	appSrv, idp, _, _, _ := newGoogleSyncHarness(t, false)
	alice := newCookieClient(t)
	loginViaOIDC(t, alice, appSrv.URL, idp, oidctest.Identity{Sub: "alice-disabled", Email: "alice@example.com", Name: "Alice"})

	resp := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/integrations/google/status", nil, false)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /status expected 200, got %d", resp.StatusCode)
	}
	var st googlesync.StatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Enabled || st.Connected || st.Status != "disconnected" {
		t.Fatalf("expected disabled status, got %+v", st)
	}

	syncResp := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/integrations/google/sync", nil, true)
	syncResp.Body.Close()
	if syncResp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /sync when disabled expected 404, got %d", syncResp.StatusCode)
	}
}

func TestGoogleSyncHTTPConnectPushNonBlockingAndDisconnect(t *testing.T) {
	appSrv, idp, mockGoogle, _, _ := newGoogleSyncHarness(t, true)
	alice := newCookieClient(t)
	bob := newCookieClient(t)

	loginViaOIDC(t, alice, appSrv.URL, idp, oidctest.Identity{Sub: "alice-gsync", Email: "alice@example.com", Name: "Alice"})
	loginViaOIDC(t, bob, appSrv.URL, idp, oidctest.Identity{Sub: "bob-gsync", Email: "bob@example.com", Name: "Bob"})

	// 1. Unconnected status -> enabled: true, connected: false
	stResp := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/integrations/google/status", nil, false)
	var status googlesync.StatusResponse
	_ = json.NewDecoder(stResp.Body).Decode(&status)
	stResp.Body.Close()
	if !status.Enabled || status.Connected || status.Status != "disconnected" {
		t.Fatalf("unexpected unconnected status: %+v", status)
	}

	// 2. Manual sync without CSRF -> 403; with CSRF while unconnected -> 409
	noCSRF := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/integrations/google/sync", nil, false)
	noCSRF.Body.Close()
	if noCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /sync without CSRF expected 403, got %d", noCSRF.StatusCode)
	}
	unconnSync := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/integrations/google/sync", nil, true)
	unconnSync.Body.Close()
	if unconnSync.StatusCode != http.StatusConflict {
		t.Fatalf("POST /sync while unconnected expected 409, got %d", unconnSync.StatusCode)
	}

	// 3. Verify GET /connect authorize URL parameters & cookie
	noRedirAlice := &http.Client{
		Jar:           alice.Jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	connResp, err := noRedirAlice.Get(appSrv.URL + "/api/integrations/google/connect")
	if err != nil {
		t.Fatalf("GET /connect: %v", err)
	}
	connResp.Body.Close()
	if connResp.StatusCode != http.StatusFound {
		t.Fatalf("GET /connect expected 302, got %d", connResp.StatusCode)
	}
	authLoc, err := connResp.Location()
	if err != nil {
		t.Fatalf("connect Location: %v", err)
	}
	q := authLoc.Query()
	if q.Get("access_type") != "offline" || q.Get("prompt") != "consent" || q.Get("code_challenge_method") != "S256" ||
		!strings.Contains(q.Get("scope"), "https://www.googleapis.com/auth/tasks") ||
		!strings.Contains(q.Get("scope"), "https://www.googleapis.com/auth/userinfo.email") {
		t.Fatalf("unexpected Google authorize query params: %s", authLoc.RawQuery)
	}

	// 4. Cross-user callback hijacking check: copy Alice's OAuth cookie to Bob -> user_mismatch
	appURLParsed, _ := url.Parse(appSrv.URL)
	var aliceOAuthCookie *http.Cookie
	for _, c := range alice.Jar.Cookies(appURLParsed) {
		if c.Name == "tasks_google_oauth" {
			aliceOAuthCookie = c
		}
	}
	if aliceOAuthCookie == nil {
		t.Fatalf("expected tasks_google_oauth cookie from /connect")
	}
	hijackReq, _ := http.NewRequest(http.MethodGet, appSrv.URL+"/api/integrations/google/callback?state="+url.QueryEscape(q.Get("state"))+"&code=fake", nil)
	for _, c := range bob.Jar.Cookies(appURLParsed) {
		hijackReq.AddCookie(c)
	}
	hijackReq.AddCookie(aliceOAuthCookie)
	hijackResp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(hijackReq)
	if err != nil {
		t.Fatalf("hijack callback: %v", err)
	}
	hijackResp.Body.Close()
	if hijackLoc := hijackResp.Header.Get("Location"); hijackLoc != "/?google_sync_error=user_mismatch" {
		t.Fatalf("expected user_mismatch redirect for cross-user callback, got %q", hijackLoc)
	}

	// 5. Complete full OAuth connect -> callback flow for Alice (stopping before following final /?google_sync=connected)
	mockAuthResp, err := noRedirAlice.Get(authLoc.String())
	if err != nil {
		t.Fatalf("GET mock Google authorize: %v", err)
	}
	mockAuthResp.Body.Close()
	cbURL, _ := mockAuthResp.Location()

	cbResp, err := noRedirAlice.Get(cbURL.String())
	if err != nil {
		t.Fatalf("GET /callback: %v", err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusFound || cbResp.Header.Get("Location") != "/?google_sync=connected" {
		t.Fatalf("expected 302 /?google_sync=connected, got status=%d loc=%q", cbResp.StatusCode, cbResp.Header.Get("Location"))
	}

	// Wait for initial async sync to settle and check /status
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/integrations/google/status", nil, false)
		_ = json.NewDecoder(r.Body).Decode(&status)
		r.Body.Close()
		if status.Connected && status.Status == "connected" && status.LastSyncedAt != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !status.Connected || status.Status != "connected" || status.Email != "alice.google@gmail.com" || status.LastSyncedAt == nil {
		t.Fatalf("expected connected status with email and lastSyncedAt, got %+v", status)
	}

	// 6. Verify HTTP mutations NEVER block on slow Google API calls and still push asynchronously via debounce
	mockGoogle.SetAPIDelay(200 * time.Millisecond)

	start := time.Now()
	listResp := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/lists", map[string]any{"name": "Synced List", "color": "#8B5CF6"}, true)
	var createdList store.TaskList
	_ = json.NewDecoder(listResp.Body).Decode(&createdList)
	listResp.Body.Close()
	if listResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/lists status=%d", listResp.StatusCode)
	}

	taskResp := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks", map[string]any{
		"title":   "Async pushed task",
		"listId":  createdList.ID,
		"dueDate": "2026-12-20",
	}, true)
	var createdTask store.Task
	_ = json.NewDecoder(taskResp.Body).Decode(&createdTask)
	taskResp.Body.Close()
	if taskResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/tasks status=%d", taskResp.StatusCode)
	}

	subResp := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/tasks/"+createdTask.ID.String()+"/subtasks", map[string]any{
		"title": "Async pushed subtask",
	}, true)
	var createdSub store.Subtask
	_ = json.NewDecoder(subResp.Body).Decode(&createdSub)
	subResp.Body.Close()
	if subResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /subtasks status=%d", subResp.StatusCode)
	}

	if elapsed := time.Since(start); elapsed >= 180*time.Millisecond {
		t.Fatalf("HTTP mutations must never block on Google API (took %v with 200ms Google delay)", elapsed)
	}

	// Remove Google delay and wait for debounced async push to reach mockGoogle
	mockGoogle.SetAPIDelay(0)
	var pushedListID, pushedTaskID string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for lid, l := range mockGoogle.ListsSnapshot() {
			if l.Title == "Synced List" {
				pushedListID = lid
				for tid, tk := range mockGoogle.TasksSnapshot(lid) {
					if tk.Parent == "" && tk.Title == "Async pushed task" {
						pushedTaskID = tid
					}
				}
			}
		}
		if pushedListID != "" && pushedTaskID != "" {
			snap := mockGoogle.TasksSnapshot(pushedListID)
			for _, tk := range snap {
				if tk.Parent == pushedTaskID && tk.Title == "Async pushed subtask" {
					goto pushedOK
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("debounced async push did not propagate list+task+subtask to Google")
pushedOK:

	// 7. Manual POST /sync -> 202 {"status": "syncing"}
	manSync := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/integrations/google/sync", nil, true)
	var manBody map[string]string
	_ = json.NewDecoder(manSync.Body).Decode(&manBody)
	manSync.Body.Close()
	if manSync.StatusCode != http.StatusAccepted || manBody["status"] != "syncing" {
		t.Fatalf("POST /sync expected 202 syncing, got %d %+v", manSync.StatusCode, manBody)
	}

	// 8. Disconnect -> 204, status disconnected, local lists & tasks remain 100% intact!
	disc := doAPI(t, alice, http.MethodPost, appSrv.URL+"/api/integrations/google/disconnect", nil, true)
	disc.Body.Close()
	if disc.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /disconnect expected 204, got %d", disc.StatusCode)
	}

	stAfterDisc := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/integrations/google/status", nil, false)
	var statusAfter googlesync.StatusResponse
	_ = json.NewDecoder(stAfterDisc.Body).Decode(&statusAfter)
	stAfterDisc.Body.Close()
	if !statusAfter.Enabled || statusAfter.Connected || statusAfter.Status != "disconnected" {
		t.Fatalf("expected disconnected status after disconnect, got %+v", statusAfter)
	}

	wsResp := doAPI(t, alice, http.MethodGet, appSrv.URL+"/api/workspace", nil, false)
	var ws store.Workspace
	_ = json.NewDecoder(wsResp.Body).Decode(&ws)
	wsResp.Body.Close()
	if len(ws.Tasks) != 1 || ws.Tasks[0].ID != createdTask.ID || len(ws.Tasks[0].Subtasks) != 1 {
		t.Fatalf("disconnect must keep all local lists/tasks/subtasks intact, got %+v", ws)
	}
}
