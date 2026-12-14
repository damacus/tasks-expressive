package store_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/damacus/tasks-expressive/internal/db"
	"github.com/damacus/tasks-expressive/internal/store"
)

func TestMemoryStoreContract(t *testing.T) {
	runFullContract(t, store.NewMemoryStore())
}

func TestPostgresStoreContract(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL store integration test")
	}
	ctx := context.Background()
	pool, err := db.OpenPool(ctx, dsn)
	if err != nil {
		t.Fatalf("OpenPool: %v", err)
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool, nil); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE google_sync_tombstones, google_connections, sessions, subtasks, tasks, task_lists, users CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	runFullContract(t, store.NewPostgresStore(pool))
}

func runFullContract(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()

	// 1. Idempotent first-login user upsert + 4 starter lists
	alice1, err := s.UpsertUser(ctx, store.UpsertUserInput{Sub: "sub-alice", Email: "alice@example.com", Name: "Alice"})
	if err != nil {
		t.Fatalf("UpsertUser alice: %v", err)
	}
	alice2, err := s.UpsertUser(ctx, store.UpsertUserInput{Sub: "sub-alice", Name: "Alice Two"})
	if err != nil {
		t.Fatalf("UpsertUser alice repeat: %v", err)
	}
	if alice1.User.ID != alice2.User.ID || alice2.User.Name != "Alice Two" || alice2.User.Email != "alice@example.com" {
		t.Fatalf("unexpected idempotent upsert: %+v", alice2.User)
	}

	lists, err := s.GetLists(ctx, alice1.User.ID)
	if err != nil || len(lists) != 4 {
		t.Fatalf("expected 4 starter lists, got len=%d err=%v", len(lists), err)
	}

	// 2. Last-list delete protection
	for i := 0; i < 3; i++ {
		if err := s.DeleteList(ctx, alice1.User.ID, lists[i].ID); err != nil {
			t.Fatalf("DeleteList %d: %v", i, err)
		}
	}
	if err := s.DeleteList(ctx, alice1.User.ID, lists[3].ID); !errors.Is(err, store.ErrLastList) {
		t.Fatalf("expected ErrLastList, got %v", err)
	}

	// 3. Multi-user isolation
	bob, err := s.UpsertUser(ctx, store.UpsertUserInput{Sub: "sub-bob", Name: "Bob"})
	if err != nil {
		t.Fatalf("UpsertUser bob: %v", err)
	}
	bobLists, err := s.GetLists(ctx, bob.User.ID)
	if err != nil || len(bobLists) != 4 {
		t.Fatalf("expected 4 bob lists, got len=%d err=%v", len(bobLists), err)
	}
	if _, err := s.CreateTask(ctx, alice1.User.ID, store.CreateTaskInput{ListID: bobLists[0].ID, Title: "Forbidden"}); !errors.Is(err, store.ErrInvalidList) {
		t.Fatalf("expected ErrInvalidList across users, got %v", err)
	}

	// 4. User-wide prepend ordering + subtasks + tri-state dueDate
	due := "2026-12-01"
	t1, err := s.CreateTask(ctx, alice1.User.ID, store.CreateTaskInput{ListID: lists[3].ID, Title: "First", DueDate: &due})
	if err != nil {
		t.Fatalf("CreateTask t1: %v", err)
	}
	t2, err := s.CreateTask(ctx, alice1.User.ID, store.CreateTaskInput{ListID: lists[3].ID, Title: "Second"})
	if err != nil {
		t.Fatalf("CreateTask t2: %v", err)
	}
	if !(t2.Position < t1.Position) {
		t.Fatalf("expected prepend ordering t2 (%v) < t1 (%v)", t2.Position, t1.Position)
	}

	st, err := s.CreateSubtask(ctx, alice1.User.ID, t1.ID, store.CreateSubtaskInput{Title: "Step 1"})
	if err != nil {
		t.Fatalf("CreateSubtask: %v", err)
	}

	updated, err := s.UpdateTask(ctx, alice1.User.ID, t1.ID, store.UpdateTaskInput{DueDateSet: true, DueDate: nil})
	if err != nil || updated.DueDate != nil || len(updated.Subtasks) != 1 {
		t.Fatalf("expected cleared dueDate + 1 subtask, got %+v err=%v", updated, err)
	}

	// 5. Soft-delete, guard on subtasks/updates, bulk delete, and restore
	if err := s.SoftDeleteTask(ctx, alice1.User.ID, t1.ID); err != nil {
		t.Fatalf("SoftDeleteTask: %v", err)
	}
	done := true
	if _, err := s.UpdateSubtask(ctx, alice1.User.ID, t1.ID, st.ID, store.UpdateSubtaskInput{Completed: &done}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on subtask of soft-deleted task, got %v", err)
	}
	restored, err := s.RestoreTasks(ctx, alice1.User.ID, []uuid.UUID{t1.ID})
	if err != nil || len(restored) != 1 || len(restored[0].Subtasks) != 1 || restored[0].Subtasks[0].ID != st.ID {
		t.Fatalf("expected restored task with subtask intact, got %+v err=%v", restored, err)
	}

	// Bulk delete + cross-user restore guard
	deletedIDs, err := s.BulkSoftDeleteTasks(ctx, alice1.User.ID, []uuid.UUID{t1.ID, t2.ID})
	if err != nil || len(deletedIDs) != 2 {
		t.Fatalf("BulkSoftDeleteTasks: got %v err=%v", deletedIDs, err)
	}
	bobRestored, err := s.RestoreTasks(ctx, bob.User.ID, []uuid.UUID{t1.ID, t2.ID})
	if err != nil || len(bobRestored) != 0 {
		t.Fatalf("Bob must not restore Alice's tasks: got %v err=%v", bobRestored, err)
	}

	// Preferences update
	theme := "iris"
	mode := "dark"
	ambient := false
	prefs, err := s.UpdatePreferences(ctx, alice1.User.ID, store.UpdatePreferencesInput{
		Theme:   &theme,
		Mode:    &mode,
		Ambient: &ambient,
	})
	if err != nil || prefs.Theme != "iris" || prefs.Mode != "dark" || prefs.Ambient != false {
		t.Fatalf("UpdatePreferences: got %+v err=%v", prefs, err)
	}

	// 6. Google Sync connection, dirty flags, tombstones, and non-dirtying sync helpers
	if _, err := s.GetGoogleConnection(ctx, alice1.User.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unconnected user, got %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	conn, err := s.UpsertGoogleConnection(ctx, store.UpsertGoogleConnectionInput{
		UserID:          alice1.User.ID,
		GoogleEmail:     "alice@gmail.com",
		AccessTokenEnc:  []byte("enc-access"),
		RefreshTokenEnc: []byte("enc-refresh"),
		TokenExpiry:     now.Add(time.Hour),
		Status:          "connected",
	})
	if err != nil || conn.GoogleEmail != "alice@gmail.com" || conn.Status != "connected" {
		t.Fatalf("UpsertGoogleConnection: got %+v err=%v", conn, err)
	}
	// Reconnect without refresh token (nil slice) must preserve existing refresh_token_enc and not violate NOT NULL
	connReup, err := s.UpsertGoogleConnection(ctx, store.UpsertGoogleConnectionInput{
		UserID:          alice1.User.ID,
		GoogleEmail:     "alice@gmail.com",
		AccessTokenEnc:  []byte("enc-access-2"),
		RefreshTokenEnc: nil,
		TokenExpiry:     now.Add(2 * time.Hour),
		Status:          "connected",
	})
	if err != nil || string(connReup.AccessTokenEnc) != "enc-access-2" || string(connReup.RefreshTokenEnc) != "enc-refresh" {
		t.Fatalf("reconnect upsert without refresh token: got %+v err=%v", connReup, err)
	}
	// UpdateGoogleTokens with nil RefreshTokenEnc must preserve existing refresh_token_enc
	if err := s.UpdateGoogleTokens(ctx, alice1.User.ID, store.UpdateGoogleTokensInput{
		AccessTokenEnc:  []byte("enc-access-3"),
		RefreshTokenEnc: nil,
		TokenExpiry:     now.Add(3 * time.Hour),
	}); err != nil {
		t.Fatalf("UpdateGoogleTokens without refresh token: %v", err)
	}
	connAfterRefresh, err := s.GetGoogleConnection(ctx, alice1.User.ID)
	if err != nil || string(connAfterRefresh.AccessTokenEnc) != "enc-access-3" || string(connAfterRefresh.RefreshTokenEnc) != "enc-refresh" {
		t.Fatalf("after UpdateGoogleTokens: got %+v err=%v", connAfterRefresh, err)
	}
	activeConns, err := s.ListActiveGoogleConnections(ctx)
	if err != nil || len(activeConns) != 1 || activeConns[0].UserID != alice1.User.ID {
		t.Fatalf("ListActiveGoogleConnections: got %+v err=%v", activeConns, err)
	}
	if err := s.UpdateGoogleStatus(ctx, alice1.User.ID, store.UpdateGoogleStatusInput{
		Status:    "error",
		LastError: "expired",
	}); err != nil {
		t.Fatalf("UpdateGoogleStatus: %v", err)
	}
	activeConns, err = s.ListActiveGoogleConnections(ctx)
	if err != nil || len(activeConns) != 0 {
		t.Fatalf("expected errored connection excluded from active list, got %+v err=%v", activeConns, err)
	}

	// Sync-created list + task + subtask -> not dirty, then user deletes create tombstones
	sList, err := s.SyncCreateList(ctx, alice1.User.ID, store.SyncCreateListInput{
		Name:     "Google List",
		Color:    "#3B82F6",
		GoogleID: "g-list-1",
	})
	if err != nil || sList.Dirty || sList.GoogleID == nil || *sList.GoogleID != "g-list-1" {
		t.Fatalf("SyncCreateList: got %+v err=%v", sList, err)
	}
	sTask, err := s.SyncCreateTask(ctx, alice1.User.ID, store.SyncCreateTaskInput{
		ListID:       sList.ID,
		Title:        "Google Task",
		GoogleID:     "g-task-1",
		GoogleListID: "g-list-1",
	})
	if err != nil || sTask.Dirty {
		t.Fatalf("SyncCreateTask: got %+v err=%v", sTask, err)
	}
	sSub, err := s.SyncCreateSubtask(ctx, alice1.User.ID, store.SyncCreateSubtaskInput{
		TaskID:       sTask.ID,
		Title:        "Google Subtask",
		GoogleID:     "g-sub-1",
		GoogleListID: "g-list-1",
	})
	if err != nil || sSub.Dirty {
		t.Fatalf("SyncCreateSubtask: got %+v err=%v", sSub, err)
	}
	if err := s.DeleteSubtask(ctx, alice1.User.ID, sTask.ID, sSub.ID); err != nil {
		t.Fatalf("DeleteSubtask: %v", err)
	}
	if err := s.DeleteList(ctx, alice1.User.ID, sList.ID); err != nil {
		t.Fatalf("DeleteList synced: %v", err)
	}
	tombs, err := s.GetGoogleSyncTombstones(ctx, alice1.User.ID)
	if err != nil || len(tombs) != 2 {
		t.Fatalf("expected 2 tombstones (subtask + list), got %+v err=%v", tombs, err)
	}
	if err := s.DeleteGoogleConnection(ctx, alice1.User.ID); err != nil {
		t.Fatalf("DeleteGoogleConnection: %v", err)
	}
	tombsAfter, err := s.GetGoogleSyncTombstones(ctx, alice1.User.ID)
	if err != nil || len(tombsAfter) != 0 {
		t.Fatalf("expected tombstones cleared on disconnect, got %+v err=%v", tombsAfter, err)
	}
}
