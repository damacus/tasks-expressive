package googlesync_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/damacus/tasks-expressive/internal/config"
	"github.com/damacus/tasks-expressive/internal/googlesync"
	"github.com/damacus/tasks-expressive/internal/googlesync/googletest"
	"github.com/damacus/tasks-expressive/internal/store"
)

func setupSyncTest(t *testing.T, opts googlesync.Options) (*googlesync.Service, *googletest.Server, *store.MemoryStore, uuid.UUID) {
	t.Helper()
	mockGoogle := googletest.NewServer()
	t.Cleanup(mockGoogle.Close)

	st := store.NewMemoryStore()
	uwp, err := st.UpsertUser(context.Background(), store.UpsertUserInput{
		Sub:   "oidc-alice",
		Email: "alice@example.com",
		Name:  "Alice",
	})
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		m := map[string]string{
			"DATABASE_URL":               "postgres://localhost/tasks",
			"SESSION_SECRET":             strings.Repeat("s", 32),
			"DEV_AUTH_BYPASS":            "true",
			"COOKIE_SECURE":              "false",
			"GOOGLE_OAUTH_CLIENT_ID":     "mock-google-client-id",
			"GOOGLE_OAUTH_CLIENT_SECRET": "mock-google-client-secret",
			"GOOGLE_OAUTH_REDIRECT_URL":  "http://localhost:8080/api/integrations/google/callback",
			"GOOGLE_SYNC_INTERVAL":       "1h",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("config.LoadFromLookup: %v", err)
	}

	opts.HTTPClient = mockGoogle.HTTPServer.Client()
	opts.AuthURL = mockGoogle.AuthURL()
	opts.TokenURL = mockGoogle.TokenURL()
	opts.UserInfoURL = mockGoogle.UserInfoURL()
	opts.BaseURL = mockGoogle.BaseURL()
	if opts.DebounceDelay == 0 {
		opts.DebounceDelay = 40 * time.Millisecond
	}
	if opts.SoftDeleteDelay == 0 {
		opts.SoftDeleteDelay = 250 * time.Millisecond
	}

	svc := googlesync.NewService(cfg, st, nil, opts)
	t.Cleanup(svc.Stop)

	// Connect user via real OAuth connect/callback flow against mockGoogle
	connectUserToMockGoogle(t, svc, mockGoogle, uwp.User.ID)
	return svc, mockGoogle, st, uwp.User.ID
}

func connectUserToMockGoogle(t *testing.T, svc *googlesync.Service, mockGoogle *googletest.Server, userID uuid.UUID) {
	t.Helper()
	authURL, sealedCookie, err := svc.StartConnect(userID)
	if err != nil {
		t.Fatalf("StartConnect: %v", err)
	}

	// Hit mockGoogle's authorize endpoint without following redirect to callback
	client := mockGoogle.HTTPServer.Client()
	noRedir := *client
	noRedir.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedir.Get(authURL)
	if err != nil {
		t.Fatalf("GET mock authorize: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 {
		t.Fatalf("expected 302 from mock authorize, got %d", resp.StatusCode)
	}
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("parse authorize redirect: %v", err)
	}
	code := loc.Query().Get("code")
	state := loc.Query().Get("state")

	errCode := svc.CompleteCallback(context.Background(), userID, sealedCookie, state, code, "")
	if errCode != "" {
		t.Fatalf("CompleteCallback returned error code: %q", errCode)
	}
	// Wait briefly for initial async sync to settle
	waitUntil(t, 2*time.Second, func() bool {
		st, err := svc.Status(context.Background(), userID)
		return err == nil && st.Status == "connected" && st.LastSyncedAt != nil
	})
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("condition not satisfied within %v", timeout)
}

func TestRemotePullListsTasksSubtasksCompletionsAndDeletes(t *testing.T) {
	svc, mockGoogle, st, userID := setupSyncTest(t, googlesync.Options{})
	ctx := context.Background()

	// Seed remote Google list + task + subtask (intentionally put subtask with parent)
	mockGoogle.PutList(googletest.MockList{ID: "g-inbox", Title: "Google Inbox"})
	mockGoogle.PutTask("g-inbox", googletest.MockTask{
		ID:     "g-task-1",
		Title:  "Plan vacation",
		Notes:  "Check flights",
		Due:    "2026-12-15T00:00:00.000Z",
		Status: "needsAction",
	})
	mockGoogle.PutTask("g-inbox", googletest.MockTask{
		ID:     "g-sub-1",
		Parent: "g-task-1",
		Title:  "Book hotel",
		Status: "completed",
	})

	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("SyncUser pull: %v", err)
	}

	ws, err := st.GetWorkspace(ctx, userID)
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}

	var foundList *store.TaskList
	for i := range ws.Lists {
		if ws.Lists[i].Name == "Google Inbox" {
			foundList = &ws.Lists[i]
			break
		}
	}
	if foundList == nil || !strings.HasPrefix(foundList.Color, "#") {
		t.Fatalf("expected pulled list 'Google Inbox' with palette color, got %+v", ws.Lists)
	}
	if len(ws.Tasks) != 1 {
		t.Fatalf("expected 1 pulled top-level task, got %d (%+v)", len(ws.Tasks), ws.Tasks)
	}
	task := ws.Tasks[0]
	if task.Title != "Plan vacation" || task.Notes != "Check flights" || task.DueDate == nil || *task.DueDate != "2026-12-15" || task.Completed {
		t.Fatalf("unexpected pulled task: %+v", task)
	}
	if len(task.Subtasks) != 1 || task.Subtasks[0].Title != "Book hotel" || !task.Subtasks[0].Completed {
		t.Fatalf("unexpected pulled subtasks: %+v", task.Subtasks)
	}

	// Remote completion + remote subtask delete
	mockGoogle.PutTask("g-inbox", googletest.MockTask{
		ID:        "g-task-1",
		Title:     "Plan vacation",
		Notes:     "Check flights",
		Due:       "2026-12-15T00:00:00.000Z",
		Status:    "completed",
		Completed: time.Now().UTC().Format(time.RFC3339),
		Updated:   time.Now().UTC().Add(time.Second).Format(time.RFC3339),
	})
	mockGoogle.PutTask("g-inbox", googletest.MockTask{
		ID:      "g-sub-1",
		Parent:  "g-task-1",
		Title:   "Book hotel",
		Deleted: true,
	})

	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("SyncUser pull updates: %v", err)
	}

	tasksAfter, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	if len(tasksAfter) != 1 || !tasksAfter[0].Completed || len(tasksAfter[0].Subtasks) != 0 {
		t.Fatalf("expected completed task with 0 subtasks after remote update, got %+v", tasksAfter)
	}

	// Remote task delete (deleted: true) -> soft-deleted locally without re-dirtying
	mockGoogle.PutTask("g-inbox", googletest.MockTask{
		ID:      "g-task-1",
		Title:   "Plan vacation",
		Deleted: true,
	})
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("SyncUser pull delete: %v", err)
	}
	tasksAfterDel, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	if len(tasksAfterDel) != 0 {
		t.Fatalf("expected 0 active tasks after remote delete, got %+v", tasksAfterDel)
	}
	syncTasks, _ := st.GetSyncTasks(ctx, userID)
	for _, stTask := range syncTasks {
		if stTask.Dirty {
			t.Fatalf("remote delete must not re-dirty local task: %+v", stTask)
		}
	}

	// Remote list delete -> deleted locally
	mockGoogle.DeleteListDirect("g-inbox")
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("SyncUser pull list delete: %v", err)
	}
	listsAfter, _ := st.GetLists(ctx, userID)
	for _, l := range listsAfter {
		if l.Name == "Google Inbox" {
			t.Fatalf("expected remotely deleted list to be removed locally")
		}
	}
}

func TestLWWConflictPreservesStarredColorAndPosition(t *testing.T) {
	svc, mockGoogle, st, userID := setupSyncTest(t, googlesync.Options{})
	ctx := context.Background()

	// Seed synced list and task via initial pull
	mockGoogle.PutList(googletest.MockList{
		ID:      "g-work",
		Title:   "Work",
		Updated: time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339),
	})
	mockGoogle.PutTask("g-work", googletest.MockTask{
		ID:      "g-t1",
		Title:   "Original Title",
		Notes:   "Original Notes",
		Status:  "needsAction",
		Updated: time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339),
	})
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}

	// Find synced list & task; customize local-only fields: color, starred, position
	lists, _ := st.GetLists(ctx, userID)
	var workList store.TaskList
	for _, l := range lists {
		if l.Name == "Work" {
			workList = l
			break
		}
	}
	customColor := "#EC4899"
	customListPos := 4242.0
	if _, err := st.UpdateList(ctx, userID, workList.ID, store.UpdateListInput{
		Color:    &customColor,
		Position: &customListPos,
	}); err != nil {
		t.Fatalf("UpdateList local fields: %v", err)
	}

	tasks, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	if len(tasks) != 1 {
		t.Fatalf("expected 1 task, got %d", len(tasks))
	}
	task := tasks[0]
	starred := true
	customTaskPos := 1234.5
	localTitle := "Local Edit"
	if _, err := st.UpdateTask(ctx, userID, task.ID, store.UpdateTaskInput{
		Title:    &localTitle,
		Starred:  &starred,
		Position: &customTaskPos,
	}); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}

	// Case 1: Remote is NEWER (+5m in future) -> remote title/notes win, local starred/position/color MUST survive!
	futureTS := time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339)
	mockGoogle.PutList(googletest.MockList{
		ID:      "g-work",
		Title:   "Work Renamed Remotely",
		Updated: futureTS,
	})
	mockGoogle.PutTask("g-work", googletest.MockTask{
		ID:      "g-t1",
		Title:   "Remote Newer Title",
		Notes:   "Remote Newer Notes",
		Status:  "needsAction",
		Updated: futureTS,
	})
	// Also dirty list locally (updated at now < futureTS)
	localListName := "Work Local Older"
	_, _ = st.UpdateList(ctx, userID, workList.ID, store.UpdateListInput{Name: &localListName})

	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("sync LWW remote wins: %v", err)
	}

	listsAfter, _ := st.GetLists(ctx, userID)
	var gotList store.TaskList
	for _, l := range listsAfter {
		if l.ID == workList.ID {
			gotList = l
			break
		}
	}
	if gotList.Name != "Work Renamed Remotely" || gotList.Color != customColor || gotList.Position != customListPos {
		t.Fatalf("expected remote list title + preserved color/position, got %+v", gotList)
	}

	tasksAfter, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	if len(tasksAfter) != 1 {
		t.Fatalf("expected 1 task, got %d", len(tasksAfter))
	}
	gotTask := tasksAfter[0]
	if gotTask.Title != "Remote Newer Title" || gotTask.Notes != "Remote Newer Notes" {
		t.Fatalf("expected remote newer title/notes to win LWW, got %+v", gotTask)
	}
	if !gotTask.Starred || gotTask.Position != customTaskPos {
		t.Fatalf("LWW remote win MUST preserve starred=true and position=%v, got starred=%v pos=%v", customTaskPos, gotTask.Starred, gotTask.Position)
	}

	// Case 2: Local is NEWER than remote -> local title pushed to Google, starred preserved
	mockGoogle.PutTask("g-work", googletest.MockTask{
		ID:      "g-t1",
		Title:   "Remote Older Title",
		Status:  "needsAction",
		Updated: time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
	})
	newerLocalTitle := "Local Wins Title"
	if _, err := st.UpdateTask(ctx, userID, task.ID, store.UpdateTaskInput{Title: &newerLocalTitle}); err != nil {
		t.Fatalf("UpdateTask local wins: %v", err)
	}
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("sync LWW local wins: %v", err)
	}

	remoteSnap := mockGoogle.TasksSnapshot("g-work")
	if remoteSnap["g-t1"].Title != "Local Wins Title" {
		t.Fatalf("expected local newer title pushed to Google, got %+v", remoteSnap["g-t1"])
	}
	tasksFinal, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	if !tasksFinal[0].Starred {
		t.Fatalf("expected starred preserved after local push")
	}
}

func TestCrossListKanbanMoveWithSubtasks(t *testing.T) {
	svc, mockGoogle, st, userID := setupSyncTest(t, googlesync.Options{})
	ctx := context.Background()

	mockGoogle.PutList(googletest.MockList{ID: "g-list-a", Title: "Backlog"})
	mockGoogle.PutList(googletest.MockList{ID: "g-list-b", Title: "In Progress"})
	mockGoogle.PutTask("g-list-a", googletest.MockTask{
		ID:     "g-move-task",
		Title:  "Migrate DB",
		Notes:  "Run goose",
		Status: "needsAction",
	})
	mockGoogle.PutTask("g-list-a", googletest.MockTask{
		ID:     "g-move-sub",
		Parent: "g-move-task",
		Title:  "Backup first",
		Status: "needsAction",
	})

	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}

	lists, _ := st.GetLists(ctx, userID)
	var listBID uuid.UUID
	for _, l := range lists {
		if l.Name == "In Progress" {
			listBID = l.ID
		}
	}
	tasks, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	if len(tasks) != 1 || len(tasks[0].Subtasks) != 1 {
		t.Fatalf("expected 1 task with 1 subtask, got %+v", tasks)
	}

	// Move task from Backlog -> In Progress
	if _, err := st.UpdateTask(ctx, userID, tasks[0].ID, store.UpdateTaskInput{ListID: &listBID}); err != nil {
		t.Fatalf("UpdateTask move list: %v", err)
	}

	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("sync cross-list move: %v", err)
	}

	// Old task in g-list-a must be deleted
	snapA := mockGoogle.TasksSnapshot("g-list-a")
	if !snapA["g-move-task"].Deleted {
		t.Fatalf("expected old task in g-list-a to be deleted, got %+v", snapA["g-move-task"])
	}

	// New task + subtask must exist in g-list-b
	snapB := mockGoogle.TasksSnapshot("g-list-b")
	var newParentID string
	var foundSub bool
	for _, mt := range snapB {
		if mt.Deleted {
			continue
		}
		if mt.Parent == "" && mt.Title == "Migrate DB" {
			newParentID = mt.ID
		}
	}
	if newParentID == "" {
		t.Fatalf("expected moved task created in g-list-b, got %+v", snapB)
	}
	for _, mt := range snapB {
		if !mt.Deleted && mt.Parent == newParentID && mt.Title == "Backup first" {
			foundSub = true
		}
	}
	if !foundSub {
		t.Fatalf("expected moved subtask recreated under %s in g-list-b, got %+v", newParentID, snapB)
	}

	// Verify local sync metadata updated to new google_id & google_list_id
	syncTasks, _ := st.GetSyncTasks(ctx, userID)
	if len(syncTasks) != 1 || syncTasks[0].GoogleID == nil || *syncTasks[0].GoogleID != newParentID ||
		syncTasks[0].GoogleListID == nil || *syncTasks[0].GoogleListID != "g-list-b" || syncTasks[0].Dirty {
		t.Fatalf("expected local task updated with new google_id/google_list_id and dirty=false, got %+v", syncTasks)
	}
}

func TestUndoDelayedSoftDeleteCancellationAndPropagation(t *testing.T) {
	// Use a short 220ms softDeleteDelay so the test runs fast and deterministically.
	svc, mockGoogle, st, userID := setupSyncTest(t, googlesync.Options{
		DebounceDelay:   30 * time.Millisecond,
		SoftDeleteDelay: 220 * time.Millisecond,
	})
	ctx := context.Background()

	mockGoogle.PutList(googletest.MockList{ID: "g-undo-list", Title: "Undo List"})
	mockGoogle.PutTask("g-undo-list", googletest.MockTask{ID: "g-keep", Title: "Will Be Undone"})
	mockGoogle.PutTask("g-undo-list", googletest.MockTask{ID: "g-drop", Title: "Will Stay Deleted"})
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}

	tasks, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	var keepID, dropID uuid.UUID
	for _, tk := range tasks {
		if tk.Title == "Will Be Undone" {
			keepID = tk.ID
		} else if tk.Title == "Will Stay Deleted" {
			dropID = tk.ID
		}
	}

	// 1. Soft-delete keepID, run sync immediately (inside Undo window!)
	if err := st.SoftDeleteTask(ctx, userID, keepID); err != nil {
		t.Fatalf("SoftDeleteTask keepID: %v", err)
	}
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("sync during undo window: %v", err)
	}
	// Must NOT have sent DELETE to Google, and must NOT have resurrected keepID locally!
	if len(mockGoogle.DeletedCalls()) != 0 {
		t.Fatalf("Google must NOT receive DELETE during Undo window, got: %v", mockGoogle.DeletedCalls())
	}
	activeNow, _ := st.GetTasks(ctx, userID, store.TaskFilter{})
	if len(activeNow) != 1 || activeNow[0].ID != dropID {
		t.Fatalf("soft-deleted task must not be resurrected by pull during Undo window: %+v", activeNow)
	}

	// 2. Click Undo (RestoreTasks) BEFORE softDeleteDelay expires!
	if _, err := st.RestoreTasks(ctx, userID, []uuid.UUID{keepID}); err != nil {
		t.Fatalf("RestoreTasks: %v", err)
	}

	// Wait past the delayed timer -> Google must STILL never have received a DELETE for g-keep!
	time.Sleep(350 * time.Millisecond)
	for _, call := range mockGoogle.DeletedCalls() {
		if strings.Contains(call, "g-keep") {
			t.Fatalf("restored task must NEVER be deleted on Google, got calls: %v", mockGoogle.DeletedCalls())
		}
	}

	// 3. Now soft-delete dropID and do NOT undo -> trigger debounced sync -> delayed timer propagates DELETE!
	if err := st.SoftDeleteTask(ctx, userID, dropID); err != nil {
		t.Fatalf("SoftDeleteTask dropID: %v", err)
	}
	svc.NotifyUser(userID)

	waitUntil(t, 2*time.Second, func() bool {
		for _, call := range mockGoogle.DeletedCalls() {
			if call == "task:g-undo-list/g-drop" {
				return true
			}
		}
		return false
	})
}

func TestTokenRefreshAndInvalidGrantErrorStopsRetrying(t *testing.T) {
	svc, mockGoogle, st, userID := setupSyncTest(t, googlesync.Options{})
	ctx := context.Background()

	// Verify tokens are stored encrypted at rest (ciphertext != plaintext)
	conn, err := st.GetGoogleConnection(ctx, userID)
	if err != nil {
		t.Fatalf("GetGoogleConnection: %v", err)
	}
	if bytes.Contains(conn.AccessTokenEnc, []byte("google-access-token")) ||
		bytes.Contains(conn.RefreshTokenEnc, []byte("google-refresh-token")) {
		t.Fatalf("OAuth tokens must be encrypted at rest in store")
	}

	// 1. Force token expiry -> SyncUser must refresh automatically and persist updated encrypted token
	if err := st.UpdateGoogleTokens(ctx, userID, store.UpdateGoogleTokensInput{
		AccessTokenEnc: conn.AccessTokenEnc,
		TokenExpiry:    time.Now().UTC().Add(-5 * time.Minute),
	}); err != nil {
		t.Fatalf("UpdateGoogleTokens: %v", err)
	}
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("SyncUser with expired token should auto-refresh: %v", err)
	}
	if mockGoogle.RefreshCount() != 1 {
		t.Fatalf("expected 1 token refresh call, got %d", mockGoogle.RefreshCount())
	}

	// 2. Simulate revoked refresh token (`invalid_grant`) -> status='error', specific message, stops auto-retrying
	mockGoogle.SetFailRefresh("invalid_grant")
	conn2, _ := st.GetGoogleConnection(ctx, userID)
	_ = st.UpdateGoogleTokens(ctx, userID, store.UpdateGoogleTokensInput{
		AccessTokenEnc: conn2.AccessTokenEnc,
		TokenExpiry:    time.Now().UTC().Add(-5 * time.Minute),
	})

	if err := svc.SyncUser(ctx, userID); err == nil {
		t.Fatalf("expected error on invalid_grant refresh")
	}

	status, err := svc.Status(ctx, userID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Status != "error" || status.LastError != "Google authorization expired — please reconnect" {
		t.Fatalf("unexpected error status after invalid_grant: %+v", status)
	}

	// Verify debounced NotifyUser does NOT keep hammering Google once in error state
	reqBefore := mockGoogle.RequestCount()
	refreshBefore := mockGoogle.RefreshCount()
	svc.NotifyUser(userID)
	time.Sleep(150 * time.Millisecond)
	if mockGoogle.RequestCount() != reqBefore || mockGoogle.RefreshCount() != refreshBefore {
		t.Fatalf("must stop retrying automatically once connection is in error state")
	}
}

func TestTombstonePropagationForSubtaskAndListDeletes(t *testing.T) {
	svc, mockGoogle, st, userID := setupSyncTest(t, googlesync.Options{})
	ctx := context.Background()

	mockGoogle.PutList(googletest.MockList{ID: "g-tomb-list", Title: "Ephemeral"})
	mockGoogle.PutTask("g-tomb-list", googletest.MockTask{ID: "g-tomb-task", Title: "Parent"})
	mockGoogle.PutTask("g-tomb-list", googletest.MockTask{ID: "g-tomb-sub", Parent: "g-tomb-task", Title: "Child"})

	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}

	ws, _ := st.GetWorkspace(ctx, userID)
	if len(ws.Tasks) != 1 || len(ws.Tasks[0].Subtasks) != 1 {
		t.Fatalf("expected synced parent+child, got %+v", ws.Tasks)
	}
	task := ws.Tasks[0]
	sub := task.Subtasks[0]

	// Delete subtask locally -> tombstone propagates asynchronously
	if err := st.DeleteSubtask(ctx, userID, task.ID, sub.ID); err != nil {
		t.Fatalf("DeleteSubtask: %v", err)
	}
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("sync subtask tombstone: %v", err)
	}
	snap := mockGoogle.TasksSnapshot("g-tomb-list")
	if !snap["g-tomb-sub"].Deleted {
		t.Fatalf("expected subtask tombstone to delete remote subtask, got %+v", snap["g-tomb-sub"])
	}

	// Delete synced list locally -> list tombstone deletes remote list
	if err := st.DeleteList(ctx, userID, task.ListID); err != nil {
		t.Fatalf("DeleteList: %v", err)
	}
	if err := svc.SyncUser(ctx, userID); err != nil {
		t.Fatalf("sync list tombstone: %v", err)
	}
	if _, stillExists := mockGoogle.ListsSnapshot()["g-tomb-list"]; stillExists {
		t.Fatalf("expected list tombstone to delete remote list from Google")
	}
	tombs, _ := st.GetGoogleSyncTombstones(ctx, userID)
	if len(tombs) != 0 {
		t.Fatalf("expected all tombstones drained, got %+v", tombs)
	}
}
