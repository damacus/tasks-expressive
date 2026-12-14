package googlesync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/damacus/tasks-expressive/internal/store"
)

var syncListPalette = []string{
	"#10B981", // Emerald
	"#3B82F6", // Blue
	"#8B5CF6", // Violet
	"#F59E0B", // Amber
	"#EF4444", // Red
	"#EC4899", // Pink
	"#14B8A6", // Teal
	"#6366F1", // Indigo
}

type tokenSession struct {
	svc          *Service
	userID       uuid.UUID
	accessToken  string
	refreshToken string
	expiry       time.Time
	refreshed    bool
}

func (ts *tokenSession) ensureValid(ctx context.Context) error {
	if ts.accessToken != "" && ts.expiry.After(ts.svc.now().Add(2*time.Minute)) {
		return nil
	}
	return ts.refresh(ctx)
}

func (ts *tokenSession) refresh(ctx context.Context) error {
	if ts.refreshToken == "" {
		return &APIError{StatusCode: 401, Code: "invalid_grant", Description: "missing refresh token"}
	}
	tok, err := ts.svc.client.RefreshToken(ctx, ts.refreshToken)
	if err != nil {
		return err
	}
	ts.accessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		ts.refreshToken = tok.RefreshToken
	}
	if tok.ExpiresIn > 0 {
		ts.expiry = ts.svc.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	} else {
		ts.expiry = ts.svc.now().Add(time.Hour)
	}
	ts.refreshed = true

	accessEnc, err := encryptToken(ts.svc.cfg.GoogleTokenAEADKey, ts.accessToken)
	if err != nil {
		return fmt.Errorf("encrypt refreshed access token: %w", err)
	}
	var refreshEnc []byte
	if tok.RefreshToken != "" {
		refreshEnc, err = encryptToken(ts.svc.cfg.GoogleTokenAEADKey, tok.RefreshToken)
		if err != nil {
			return fmt.Errorf("encrypt refreshed refresh token: %w", err)
		}
	}
	if err := ts.svc.store.UpdateGoogleTokens(ctx, ts.userID, store.UpdateGoogleTokensInput{
		AccessTokenEnc:  accessEnc,
		RefreshTokenEnc: refreshEnc,
		TokenExpiry:     ts.expiry,
	}); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

func callWithAuth[T any](ctx context.Context, ts *tokenSession, fn func(accessToken string) (T, error)) (T, error) {
	res, err := fn(ts.accessToken)
	if err != nil && isAuthExpiredErr(err) && !ts.refreshed {
		if rErr := ts.refresh(ctx); rErr != nil {
			var zero T
			return zero, rErr
		}
		return fn(ts.accessToken)
	}
	return res, err
}

func callVoidWithAuth(ctx context.Context, ts *tokenSession, fn func(accessToken string) error) error {
	_, err := callWithAuth(ctx, ts, func(tok string) (struct{}, error) {
		return struct{}{}, fn(tok)
	})
	return err
}

func (s *Service) syncUserLocked(ctx context.Context, userID uuid.UUID, force bool) (*time.Time, error) {
	conn, err := s.store.GetGoogleConnection(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if !force && conn.Status == "error" {
		return nil, nil
	}

	_ = s.store.UpdateGoogleStatus(ctx, userID, store.UpdateGoogleStatusInput{
		Status:    "syncing",
		LastError: conn.LastError,
	})

	handleFailure := func(syncErr error) (*time.Time, error) {
		if isAuthExpiredErr(syncErr) {
			_ = s.store.UpdateGoogleStatus(ctx, userID, store.UpdateGoogleStatusInput{
				Status:    "error",
				LastError: authExpiredMessage,
			})
			return nil, syncErr
		}
		// Keep status connected on transient network/5xx errors so periodic sync retries.
		_ = s.store.UpdateGoogleStatus(ctx, userID, store.UpdateGoogleStatusInput{
			Status:    "connected",
			LastError: syncErr.Error(),
		})
		return nil, syncErr
	}

	accessTok, err := decryptToken(s.cfg.GoogleTokenAEADKey, conn.AccessTokenEnc)
	if err != nil {
		return handleFailure(&APIError{StatusCode: 401, Code: "invalid_grant", Description: "failed to decrypt access token"})
	}
	refreshTok, err := decryptToken(s.cfg.GoogleTokenAEADKey, conn.RefreshTokenEnc)
	if err != nil {
		return handleFailure(&APIError{StatusCode: 401, Code: "invalid_grant", Description: "failed to decrypt refresh token"})
	}

	ts := &tokenSession{
		svc:          s,
		userID:       userID,
		accessToken:  accessTok,
		refreshToken: refreshTok,
		expiry:       conn.TokenExpiry,
	}
	if err := ts.ensureValid(ctx); err != nil {
		return handleFailure(err)
	}

	// Load local sync snapshot
	tombstones, err := s.store.GetGoogleSyncTombstones(ctx, userID)
	if err != nil {
		return handleFailure(err)
	}
	localLists, err := s.store.GetSyncLists(ctx, userID)
	if err != nil {
		return handleFailure(err)
	}
	localTasks, err := s.store.GetSyncTasks(ctx, userID)
	if err != nil {
		return handleFailure(err)
	}

	// Step 1: Process outbound tombstones (list, task, subtask) before pulling
	failedDeletedListIDs := make(map[string]bool)
	failedDeletedTaskIDs := make(map[string]bool)

	for _, tomb := range tombstones {
		switch tomb.EntityType {
		case "list":
			err := callVoidWithAuth(ctx, ts, func(tok string) error {
				return s.client.DeleteTaskList(ctx, tok, tomb.GoogleListID)
			})
			if err != nil {
				if isAuthExpiredErr(err) {
					return handleFailure(err)
				}
				failedDeletedListIDs[tomb.GoogleListID] = true
				s.logger.Warn("failed to delete Google task list from tombstone", "google_list_id", tomb.GoogleListID, "error", err)
				continue
			}
			_ = s.store.DeleteGoogleSyncTombstone(ctx, userID, tomb.ID)
		case "task", "subtask":
			if tomb.GoogleTaskID == "" {
				_ = s.store.DeleteGoogleSyncTombstone(ctx, userID, tomb.ID)
				continue
			}
			err := callVoidWithAuth(ctx, ts, func(tok string) error {
				return s.client.DeleteTask(ctx, tok, tomb.GoogleListID, tomb.GoogleTaskID)
			})
			if err != nil {
				if isAuthExpiredErr(err) {
					return handleFailure(err)
				}
				failedDeletedTaskIDs[tomb.GoogleTaskID] = true
				s.logger.Warn("failed to delete Google task/subtask from tombstone", "google_task_id", tomb.GoogleTaskID, "error", err)
				continue
			}
			_ = s.store.DeleteGoogleSyncTombstone(ctx, userID, tomb.ID)
		}
	}

	// Step 2: Pull & Reconcile Lists
	remoteLists, err := callWithAuth(ctx, ts, func(tok string) ([]GoogleTaskList, error) {
		return s.client.ListTaskLists(ctx, tok)
	})
	if err != nil {
		return handleFailure(err)
	}

	listByID := make(map[uuid.UUID]*store.SyncTaskList, len(localLists))
	listByGoogleID := make(map[string]*store.SyncTaskList, len(localLists))
	unlinkedListByName := make(map[string]*store.SyncTaskList)
	for i := range localLists {
		ll := &localLists[i]
		listByID[ll.ID] = ll
		if ll.GoogleID != nil && *ll.GoogleID != "" {
			listByGoogleID[*ll.GoogleID] = ll
		} else {
			key := strings.ToLower(strings.TrimSpace(ll.Name))
			if _, exists := unlinkedListByName[key]; !exists {
				unlinkedListByName[key] = ll
			}
		}
	}

	seenRemoteListIDs := make(map[string]bool, len(remoteLists))
	colorIdx := len(localLists)
	falseVal := false

	for _, rl := range remoteLists {
		if failedDeletedListIDs[rl.ID] {
			continue
		}
		seenRemoteListIDs[rl.ID] = true
		rlTitle := sanitizeListName(rl.Title)
		rlUpdated := rl.UpdatedTime()

		if ll, ok := listByGoogleID[rl.ID]; ok {
			if !ll.Dirty {
				if ll.Name != rlTitle || ll.GoogleETag != rl.ETag {
					etag := rl.ETag
					updated, uErr := s.store.SyncUpdateList(ctx, userID, ll.ID, store.SyncUpdateListInput{
						Name:            &rlTitle,
						GoogleETag:      &etag,
						GoogleUpdatedAt: rlUpdated,
						Dirty:           &falseVal,
						UpdatedAt:       rlUpdated,
					})
					if uErr == nil {
						*ll = updated
					}
				}
			} else {
				// LWW conflict on list name (always preserving color & position)
				if rlUpdated != nil && rlUpdated.After(ll.UpdatedAt) {
					etag := rl.ETag
					updated, uErr := s.store.SyncUpdateList(ctx, userID, ll.ID, store.SyncUpdateListInput{
						Name:            &rlTitle,
						GoogleETag:      &etag,
						GoogleUpdatedAt: rlUpdated,
						Dirty:           &falseVal,
						UpdatedAt:       rlUpdated,
					})
					if uErr == nil {
						*ll = updated
					}
				} else {
					origUpdatedAt := ll.UpdatedAt
					pushed, pErr := callWithAuth(ctx, ts, func(tok string) (GoogleTaskList, error) {
						return s.client.UpdateTaskList(ctx, tok, rl.ID, ll.Name)
					})
					if pErr != nil {
						if isAuthExpiredErr(pErr) {
							return handleFailure(pErr)
						}
						return handleFailure(pErr)
					}
					etag := pushed.ETag
					updated, uErr := s.store.SyncUpdateList(ctx, userID, ll.ID, store.SyncUpdateListInput{
						GoogleETag:        &etag,
						GoogleUpdatedAt:   pushed.UpdatedTime(),
						Dirty:             &falseVal,
						ExpectedUpdatedAt: &origUpdatedAt,
					})
					if uErr == nil {
						*ll = updated
					}
				}
			}
			continue
		}

		// Check case-insensitive name match among unlinked local lists to avoid duplicating default lists
		nameKey := strings.ToLower(strings.TrimSpace(rlTitle))
		if ll, ok := unlinkedListByName[nameKey]; ok {
			delete(unlinkedListByName, nameKey)
			gid := rl.ID
			etag := rl.ETag
			origUpdatedAt := ll.UpdatedAt
			updated, uErr := s.store.SyncUpdateList(ctx, userID, ll.ID, store.SyncUpdateListInput{
				GoogleID:          &gid,
				GoogleETag:        &etag,
				GoogleUpdatedAt:   rlUpdated,
				Dirty:             &falseVal,
				ExpectedUpdatedAt: &origUpdatedAt,
			})
			if uErr == nil {
				*ll = updated
				listByGoogleID[rl.ID] = ll
			}
			continue
		}

		// Create new local list with rotating palette color
		color := syncListPalette[colorIdx%len(syncListPalette)]
		colorIdx++
		created, cErr := s.store.SyncCreateList(ctx, userID, store.SyncCreateListInput{
			Name:            rlTitle,
			Color:           color,
			GoogleID:        rl.ID,
			GoogleETag:      rl.ETag,
			GoogleUpdatedAt: rlUpdated,
		})
		if cErr != nil {
			return handleFailure(cErr)
		}
		cp := created
		listByID[cp.ID] = &cp
		listByGoogleID[rl.ID] = &cp
	}

	// Detect remotely deleted lists
	for id, ll := range listByID {
		if ll.GoogleID != nil && *ll.GoogleID != "" && !seenRemoteListIDs[*ll.GoogleID] {
			oldGID := *ll.GoogleID
			dErr := s.store.SyncDeleteList(ctx, userID, id)
			if errors.Is(dErr, store.ErrLastList) {
				// Cannot delete last list locally; unlink from Google
				updated, uErr := s.store.SyncUpdateList(ctx, userID, id, store.SyncUpdateListInput{
					ClearGoogleID: true,
					Dirty:         &falseVal,
				})
				if uErr == nil {
					*ll = updated
					delete(listByGoogleID, oldGID)
				}
			} else if dErr == nil {
				delete(listByID, id)
				delete(listByGoogleID, oldGID)
			}
		}
	}

	// Identify which unlinked local lists contain active/dirty tasks
	listHasActiveTasks := make(map[uuid.UUID]bool)
	for i := range localTasks {
		lt := &localTasks[i]
		if lt.DeletedAt == nil {
			listHasActiveTasks[lt.ListID] = true
		}
	}

	// Push unlinked local lists that are dirty or contain active tasks
	for _, ll := range listByID {
		if ll.GoogleID != nil && *ll.GoogleID != "" {
			continue
		}
		if !ll.Dirty && !listHasActiveTasks[ll.ID] {
			continue
		}
		origUpdatedAt := ll.UpdatedAt
		created, pErr := callWithAuth(ctx, ts, func(tok string) (GoogleTaskList, error) {
			return s.client.CreateTaskList(ctx, tok, ll.Name)
		})
		if pErr != nil {
			return handleFailure(pErr)
		}
		gid := created.ID
		etag := created.ETag
		updated, uErr := s.store.SyncUpdateList(ctx, userID, ll.ID, store.SyncUpdateListInput{
			GoogleID:          &gid,
			GoogleETag:        &etag,
			GoogleUpdatedAt:   created.UpdatedTime(),
			Dirty:             &falseVal,
			ExpectedUpdatedAt: &origUpdatedAt,
		})
		if uErr == nil {
			*ll = updated
			listByGoogleID[gid] = ll
		}
	}

	// Index local tasks and subtasks for Steps 3-5
	taskByID := make(map[uuid.UUID]*store.SyncTask, len(localTasks))
	taskByGoogleID := make(map[string]*store.SyncTask, len(localTasks))
	type subtaskRef struct {
		taskID    uuid.UUID
		subtaskID uuid.UUID
	}
	subtaskRefByGoogleID := make(map[string]subtaskRef)
	findSubtask := func(ref subtaskRef) *store.SyncSubtask {
		pt := taskByID[ref.taskID]
		if pt == nil {
			return nil
		}
		for i := range pt.SyncSubtasks {
			if pt.SyncSubtasks[i].ID == ref.subtaskID {
				return &pt.SyncSubtasks[i]
			}
		}
		return nil
	}
	for i := range localTasks {
		lt := &localTasks[i]
		if _, listExists := listByID[lt.ListID]; !listExists {
			continue
		}
		taskByID[lt.ID] = lt
		if lt.GoogleID != nil && *lt.GoogleID != "" {
			taskByGoogleID[*lt.GoogleID] = lt
		}
		for j := range lt.SyncSubtasks {
			st := &lt.SyncSubtasks[j]
			if st.GoogleID != nil && *st.GoogleID != "" {
				subtaskRefByGoogleID[*st.GoogleID] = subtaskRef{taskID: lt.ID, subtaskID: st.ID}
			}
		}
	}

	// Step 3: Handle Kanban cross-list moves BEFORE pulling tasks per list
	for _, lt := range taskByID {
		if lt.DeletedAt != nil || lt.GoogleID == nil || *lt.GoogleID == "" || lt.GoogleListID == nil || *lt.GoogleListID == "" {
			continue
		}
		targetList := listByID[lt.ListID]
		if targetList == nil || targetList.GoogleID == nil || *targetList.GoogleID == "" {
			continue
		}
		oldGoogleListID := *lt.GoogleListID
		oldGoogleTaskID := *lt.GoogleID
		newGoogleListID := *targetList.GoogleID
		if oldGoogleListID == newGoogleListID {
			continue
		}

		// Create in target Google list
		origUpdatedAt := lt.UpdatedAt
		created, cErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
			return s.client.CreateTask(ctx, tok, newGoogleListID, "", taskToPayload(lt))
		})
		if cErr != nil {
			return handleFailure(cErr)
		}

		// Recreate subtasks under new parent in target list
		for j := range lt.SyncSubtasks {
			st := &lt.SyncSubtasks[j]
			oldSubGID := ""
			if st.GoogleID != nil {
				oldSubGID = *st.GoogleID
			}
			origSubUpdated := st.UpdatedAt
			createdSub, sErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
				return s.client.CreateTask(ctx, tok, newGoogleListID, created.ID, subtaskToPayload(st))
			})
			if sErr != nil {
				return handleFailure(sErr)
			}
			subGID := createdSub.ID
			subETag := createdSub.ETag
			uSub, uErr := s.store.SyncUpdateSubtask(ctx, userID, st.ID, store.SyncUpdateSubtaskInput{
				GoogleID:          &subGID,
				GoogleListID:      &newGoogleListID,
				GoogleETag:        &subETag,
				GoogleUpdatedAt:   createdSub.UpdatedTime(),
				Dirty:             &falseVal,
				ExpectedUpdatedAt: &origSubUpdated,
			})
			if uErr == nil {
				if oldSubGID != "" {
					delete(subtaskRefByGoogleID, oldSubGID)
				}
				*st = uSub
				subtaskRefByGoogleID[subGID] = subtaskRef{taskID: lt.ID, subtaskID: st.ID}
			}
		}

		// Delete old task from old Google list
		if dErr := callVoidWithAuth(ctx, ts, func(tok string) error {
			return s.client.DeleteTask(ctx, tok, oldGoogleListID, oldGoogleTaskID)
		}); dErr != nil {
			if isAuthExpiredErr(dErr) {
				return handleFailure(dErr)
			}
			s.logger.Warn("failed to delete old task after cross-list move", "old_list", oldGoogleListID, "old_task", oldGoogleTaskID, "error", dErr)
		}

		newGID := created.ID
		newETag := created.ETag
		updated, uErr := s.store.SyncUpdateTask(ctx, userID, lt.ID, store.SyncUpdateTaskInput{
			GoogleID:          &newGID,
			GoogleListID:      &newGoogleListID,
			GoogleETag:        &newETag,
			GoogleUpdatedAt:   created.UpdatedTime(),
			Dirty:             &falseVal,
			ExpectedUpdatedAt: &origUpdatedAt,
		})
		if uErr == nil {
			delete(taskByGoogleID, oldGoogleTaskID)
			savedSubs := lt.SyncSubtasks
			*lt = updated
			lt.SyncSubtasks = savedSubs
			taskByGoogleID[newGID] = lt
		}
	}

	// Step 4: Handle Undo-safe soft-deleted tasks (delay Google delete until past 6s Undo window)
	var earliestImmatureDelete *time.Time
	deleteCutoff := s.now().Add(-s.softDeleteDelay)

	for _, lt := range taskByID {
		if lt.DeletedAt == nil || !lt.Dirty {
			continue
		}
		if lt.DeletedAt.After(deleteCutoff) {
			t := *lt.DeletedAt
			if earliestImmatureDelete == nil || t.Before(*earliestImmatureDelete) {
				earliestImmatureDelete = &t
			}
			continue
		}
		// Matured soft-delete: push DELETE to Google if synced
		if lt.GoogleID != nil && *lt.GoogleID != "" {
			gListID := ""
			if lt.GoogleListID != nil && *lt.GoogleListID != "" {
				gListID = *lt.GoogleListID
			} else if ll := listByID[lt.ListID]; ll != nil && ll.GoogleID != nil {
				gListID = *ll.GoogleID
			}
			if gListID != "" {
				oldGID := *lt.GoogleID
				if dErr := callVoidWithAuth(ctx, ts, func(tok string) error {
					return s.client.DeleteTask(ctx, tok, gListID, oldGID)
				}); dErr != nil {
					if isAuthExpiredErr(dErr) {
						return handleFailure(dErr)
					}
					return handleFailure(dErr)
				}
				delete(taskByGoogleID, oldGID)
			}
		}
		if err := s.store.SyncClearDeletedTaskSyncState(ctx, userID, lt.ID); err != nil {
			return handleFailure(err)
		}
		lt.Dirty = false
		lt.GoogleID = nil
		lt.GoogleListID = nil
		for j := range lt.SyncSubtasks {
			if lt.SyncSubtasks[j].GoogleID != nil {
				delete(subtaskRefByGoogleID, *lt.SyncSubtasks[j].GoogleID)
			}
			lt.SyncSubtasks[j].Dirty = false
			lt.SyncSubtasks[j].GoogleID = nil
			lt.SyncSubtasks[j].GoogleListID = nil
		}
	}

	// Step 5: Per-list Pull & Reconcile Tasks + Subtasks
	for _, ll := range listByID {
		if ll.GoogleID == nil || *ll.GoogleID == "" {
			continue
		}
		gListID := *ll.GoogleID

		remoteItems, err := callWithAuth(ctx, ts, func(tok string) ([]GoogleTask, error) {
			return s.client.ListTasks(ctx, tok, gListID)
		})
		if err != nil {
			if isNotFoundErr(err) {
				continue
			}
			return handleFailure(err)
		}

		var remoteTop []GoogleTask
		var remoteSubs []GoogleTask
		for _, item := range remoteItems {
			if item.Parent == "" {
				remoteTop = append(remoteTop, item)
			} else {
				remoteSubs = append(remoteSubs, item)
			}
		}

		handledTaskIDs := make(map[uuid.UUID]bool)

		// 5a: Reconcile remote top-level tasks
		for _, rt := range remoteTop {
			if failedDeletedTaskIDs[rt.ID] {
				continue
			}
			lt := taskByGoogleID[rt.ID]
			if rt.Deleted {
				if lt != nil && lt.DeletedAt == nil {
					if err := s.store.SyncSoftDeleteTask(ctx, userID, lt.ID); err != nil {
						return handleFailure(err)
					}
					now := s.now()
					lt.DeletedAt = &now
					lt.Dirty = false
					delete(taskByGoogleID, rt.ID)
					lt.GoogleID = nil
					lt.GoogleListID = nil
				}
				continue
			}

			rtTitle := sanitizeTitle(rt.Title)
			rtNotes := sanitizeNotes(rt.Notes)
			rtDue := parseGoogleDueDate(rt.Due)
			rtCompleted := rt.Status == "completed"
			rtCompletedAt := rt.CompletedTime()
			rtUpdated := rt.UpdatedTime()

			if lt != nil {
				handledTaskIDs[lt.ID] = true
				if lt.DeletedAt != nil {
					// Locally soft-deleted (inside Undo window): do not resurrect
					continue
				}
				if !lt.Dirty {
					if taskNeedsPull(lt, ll.ID, gListID, rtTitle, rtNotes, rtDue, rtCompleted, rt.ETag) {
						etag := rt.ETag
						listID := ll.ID
						updated, uErr := s.store.SyncUpdateTask(ctx, userID, lt.ID, store.SyncUpdateTaskInput{
							ListID:          &listID,
							Title:           &rtTitle,
							Notes:           &rtNotes,
							DueDateSet:      true,
							DueDate:         rtDue,
							Completed:       &rtCompleted,
							CompletedAtSet:  true,
							CompletedAt:     rtCompletedAt,
							GoogleListID:    &gListID,
							GoogleETag:      &etag,
							GoogleUpdatedAt: rtUpdated,
							Dirty:           &falseVal,
							UpdatedAt:       rtUpdated,
						})
						if uErr == nil {
							savedSubs := lt.SyncSubtasks
							*lt = updated
							lt.SyncSubtasks = savedSubs
						}
					}
				} else {
					// Conflict resolution: Last-Write-Wins, ALWAYS preserving starred & position
					if rtUpdated != nil && rtUpdated.After(lt.UpdatedAt) {
						etag := rt.ETag
						listID := ll.ID
						updated, uErr := s.store.SyncUpdateTask(ctx, userID, lt.ID, store.SyncUpdateTaskInput{
							ListID:          &listID,
							Title:           &rtTitle,
							Notes:           &rtNotes,
							DueDateSet:      true,
							DueDate:         rtDue,
							Completed:       &rtCompleted,
							CompletedAtSet:  true,
							CompletedAt:     rtCompletedAt,
							GoogleListID:    &gListID,
							GoogleETag:      &etag,
							GoogleUpdatedAt: rtUpdated,
							Dirty:           &falseVal,
							UpdatedAt:       rtUpdated,
						})
						if uErr == nil {
							savedSubs := lt.SyncSubtasks
							*lt = updated
							lt.SyncSubtasks = savedSubs
						}
					} else {
						origUpdatedAt := lt.UpdatedAt
						pushed, pErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
							return s.client.UpdateTask(ctx, tok, gListID, rt.ID, taskToPayload(lt))
						})
						if pErr != nil {
							return handleFailure(pErr)
						}
						etag := pushed.ETag
						updated, uErr := s.store.SyncUpdateTask(ctx, userID, lt.ID, store.SyncUpdateTaskInput{
							GoogleListID:      &gListID,
							GoogleETag:        &etag,
							GoogleUpdatedAt:   pushed.UpdatedTime(),
							Dirty:             &falseVal,
							ExpectedUpdatedAt: &origUpdatedAt,
						})
						if uErr == nil {
							savedSubs := lt.SyncSubtasks
							*lt = updated
							lt.SyncSubtasks = savedSubs
						}
					}
				}
				continue
			}

			// New remote task -> create locally (dirty=false)
			created, cErr := s.store.SyncCreateTask(ctx, userID, store.SyncCreateTaskInput{
				ListID:          ll.ID,
				Title:           rtTitle,
				Notes:           rtNotes,
				DueDate:         rtDue,
				Completed:       rtCompleted,
				CompletedAt:     rtCompletedAt,
				GoogleID:        rt.ID,
				GoogleListID:    gListID,
				GoogleETag:      rt.ETag,
				GoogleUpdatedAt: rtUpdated,
			})
			if cErr != nil {
				return handleFailure(cErr)
			}
			cp := created
			taskByID[cp.ID] = &cp
			taskByGoogleID[rt.ID] = &cp
			handledTaskIDs[cp.ID] = true
		}

		// 5b: Push unlinked or dirty local top-level tasks in this list
		for _, lt := range taskByID {
			if lt.ListID != ll.ID || lt.DeletedAt != nil {
				continue
			}
			if lt.GoogleID == nil || *lt.GoogleID == "" {
				origUpdatedAt := lt.UpdatedAt
				created, cErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
					return s.client.CreateTask(ctx, tok, gListID, "", taskToPayload(lt))
				})
				if cErr != nil {
					return handleFailure(cErr)
				}
				gid := created.ID
				etag := created.ETag
				updated, uErr := s.store.SyncUpdateTask(ctx, userID, lt.ID, store.SyncUpdateTaskInput{
					GoogleID:          &gid,
					GoogleListID:      &gListID,
					GoogleETag:        &etag,
					GoogleUpdatedAt:   created.UpdatedTime(),
					Dirty:             &falseVal,
					ExpectedUpdatedAt: &origUpdatedAt,
				})
				if uErr == nil {
					savedSubs := lt.SyncSubtasks
					*lt = updated
					lt.SyncSubtasks = savedSubs
					taskByGoogleID[gid] = lt
				}
				continue
			}
			if lt.Dirty && !handledTaskIDs[lt.ID] {
				origUpdatedAt := lt.UpdatedAt
				pushed, pErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
					return s.client.UpdateTask(ctx, tok, gListID, *lt.GoogleID, taskToPayload(lt))
				})
				if isNotFoundErr(pErr) {
					// Recreate on Google if remotely purged
					oldGID := *lt.GoogleID
					pushed, pErr = callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
						return s.client.CreateTask(ctx, tok, gListID, "", taskToPayload(lt))
					})
					if pErr == nil {
						delete(taskByGoogleID, oldGID)
					}
				}
				if pErr != nil {
					return handleFailure(pErr)
				}
				gid := pushed.ID
				etag := pushed.ETag
				updated, uErr := s.store.SyncUpdateTask(ctx, userID, lt.ID, store.SyncUpdateTaskInput{
					GoogleID:          &gid,
					GoogleListID:      &gListID,
					GoogleETag:        &etag,
					GoogleUpdatedAt:   pushed.UpdatedTime(),
					Dirty:             &falseVal,
					ExpectedUpdatedAt: &origUpdatedAt,
				})
				if uErr == nil {
					savedSubs := lt.SyncSubtasks
					*lt = updated
					lt.SyncSubtasks = savedSubs
					taskByGoogleID[gid] = lt
				}
			}
		}

		// 5c: Reconcile remote subtasks (parent != "")
		handledSubtaskIDs := make(map[uuid.UUID]bool)
		for _, rs := range remoteSubs {
			if failedDeletedTaskIDs[rs.ID] {
				continue
			}
			var ls *store.SyncSubtask
			if ref, ok := subtaskRefByGoogleID[rs.ID]; ok {
				ls = findSubtask(ref)
			}
			if rs.Deleted {
				if ls != nil {
					_ = s.store.SyncDeleteSubtask(ctx, userID, ls.ID)
					delete(subtaskRefByGoogleID, rs.ID)
					if pt, ok := taskByID[ls.TaskID]; ok {
						removeSyncSubtask(pt, ls.ID)
					}
				}
				continue
			}

			parentTask := taskByGoogleID[rs.Parent]
			if parentTask == nil || parentTask.DeletedAt != nil {
				continue
			}

			rsTitle := sanitizeTitle(rs.Title)
			rsCompleted := rs.Status == "completed"
			rsUpdated := rs.UpdatedTime()

			if ls != nil {
				handledSubtaskIDs[ls.ID] = true
				if !ls.Dirty {
					if ls.Title != rsTitle || ls.Completed != rsCompleted || ls.GoogleETag != rs.ETag {
						etag := rs.ETag
						updated, uErr := s.store.SyncUpdateSubtask(ctx, userID, ls.ID, store.SyncUpdateSubtaskInput{
							Title:           &rsTitle,
							Completed:       &rsCompleted,
							GoogleListID:    &gListID,
							GoogleETag:      &etag,
							GoogleUpdatedAt: rsUpdated,
							Dirty:           &falseVal,
							UpdatedAt:       rsUpdated,
						})
						if uErr == nil {
							*ls = updated
						}
					}
				} else {
					// LWW conflict on subtask
					if rsUpdated != nil && rsUpdated.After(ls.UpdatedAt) {
						etag := rs.ETag
						updated, uErr := s.store.SyncUpdateSubtask(ctx, userID, ls.ID, store.SyncUpdateSubtaskInput{
							Title:           &rsTitle,
							Completed:       &rsCompleted,
							GoogleListID:    &gListID,
							GoogleETag:      &etag,
							GoogleUpdatedAt: rsUpdated,
							Dirty:           &falseVal,
							UpdatedAt:       rsUpdated,
						})
						if uErr == nil {
							*ls = updated
						}
					} else {
						origSubUpdated := ls.UpdatedAt
						pushed, pErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
							return s.client.UpdateTask(ctx, tok, gListID, rs.ID, subtaskToPayload(ls))
						})
						if pErr != nil {
							return handleFailure(pErr)
						}
						etag := pushed.ETag
						updated, uErr := s.store.SyncUpdateSubtask(ctx, userID, ls.ID, store.SyncUpdateSubtaskInput{
							GoogleListID:      &gListID,
							GoogleETag:        &etag,
							GoogleUpdatedAt:   pushed.UpdatedTime(),
							Dirty:             &falseVal,
							ExpectedUpdatedAt: &origSubUpdated,
						})
						if uErr == nil {
							*ls = updated
						}
					}
				}
				continue
			}

			// New remote subtask -> create locally (dirty=false)
			createdSub, cErr := s.store.SyncCreateSubtask(ctx, userID, store.SyncCreateSubtaskInput{
				TaskID:          parentTask.ID,
				Title:           rsTitle,
				Completed:       rsCompleted,
				GoogleID:        rs.ID,
				GoogleListID:    gListID,
				GoogleETag:      rs.ETag,
				GoogleUpdatedAt: rsUpdated,
			})
			if cErr != nil {
				return handleFailure(cErr)
			}
			parentTask.SyncSubtasks = append(parentTask.SyncSubtasks, createdSub)
			subtaskRefByGoogleID[rs.ID] = subtaskRef{taskID: parentTask.ID, subtaskID: createdSub.ID}
			handledSubtaskIDs[createdSub.ID] = true
		}

		// 5d: Push unlinked or dirty local subtasks for active tasks in this list
		for _, lt := range taskByID {
			if lt.ListID != ll.ID || lt.DeletedAt != nil || lt.GoogleID == nil || *lt.GoogleID == "" {
				continue
			}
			parentGID := *lt.GoogleID
			for j := range lt.SyncSubtasks {
				ls := &lt.SyncSubtasks[j]
				if ls.GoogleID == nil || *ls.GoogleID == "" {
					origSubUpdated := ls.UpdatedAt
					createdSub, cErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
						return s.client.CreateTask(ctx, tok, gListID, parentGID, subtaskToPayload(ls))
					})
					if cErr != nil {
						return handleFailure(cErr)
					}
					gid := createdSub.ID
					etag := createdSub.ETag
					updated, uErr := s.store.SyncUpdateSubtask(ctx, userID, ls.ID, store.SyncUpdateSubtaskInput{
						GoogleID:          &gid,
						GoogleListID:      &gListID,
						GoogleETag:        &etag,
						GoogleUpdatedAt:   createdSub.UpdatedTime(),
						Dirty:             &falseVal,
						ExpectedUpdatedAt: &origSubUpdated,
					})
					if uErr == nil {
						*ls = updated
						subtaskRefByGoogleID[gid] = subtaskRef{taskID: lt.ID, subtaskID: ls.ID}
					}
					continue
				}
				if ls.Dirty && !handledSubtaskIDs[ls.ID] {
					origSubUpdated := ls.UpdatedAt
					pushed, pErr := callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
						return s.client.UpdateTask(ctx, tok, gListID, *ls.GoogleID, subtaskToPayload(ls))
					})
					if isNotFoundErr(pErr) {
						oldSubGID := *ls.GoogleID
						pushed, pErr = callWithAuth(ctx, ts, func(tok string) (GoogleTask, error) {
							return s.client.CreateTask(ctx, tok, gListID, parentGID, subtaskToPayload(ls))
						})
						if pErr == nil {
							delete(subtaskRefByGoogleID, oldSubGID)
						}
					}
					if pErr != nil {
						return handleFailure(pErr)
					}
					gid := pushed.ID
					etag := pushed.ETag
					updated, uErr := s.store.SyncUpdateSubtask(ctx, userID, ls.ID, store.SyncUpdateSubtaskInput{
						GoogleID:          &gid,
						GoogleListID:      &gListID,
						GoogleETag:        &etag,
						GoogleUpdatedAt:   pushed.UpdatedTime(),
						Dirty:             &falseVal,
						ExpectedUpdatedAt: &origSubUpdated,
					})
					if uErr == nil {
						*ls = updated
						subtaskRefByGoogleID[gid] = subtaskRef{taskID: lt.ID, subtaskID: ls.ID}
					}
				}
			}
		}
	}

	// Step 6: Update connection status & timestamp
	now := s.now()
	if err := s.store.UpdateGoogleStatus(ctx, userID, store.UpdateGoogleStatusInput{
		Status:       "connected",
		LastSyncedAt: &now,
		LastError:    "",
	}); err != nil && !errors.Is(err, store.ErrNotFound) {
		return earliestImmatureDelete, err
	}
	return earliestImmatureDelete, nil
}

func taskToPayload(t *store.SyncTask) TaskWritePayload {
	return TaskWritePayload{
		Title:       t.Title,
		Notes:       t.Notes,
		DueDate:     t.DueDate,
		Completed:   t.Completed,
		CompletedAt: t.CompletedAt,
	}
}

func subtaskToPayload(st *store.SyncSubtask) TaskWritePayload {
	return TaskWritePayload{
		Title:     st.Title,
		Completed: st.Completed,
	}
}

func taskNeedsPull(lt *store.SyncTask, targetListID uuid.UUID, gListID, title, notes string, due *string, completed bool, etag string) bool {
	if lt.ListID != targetListID || lt.Title != title || lt.Notes != notes || lt.Completed != completed || lt.GoogleETag != etag {
		return true
	}
	if lt.GoogleListID == nil || *lt.GoogleListID != gListID {
		return true
	}
	if (lt.DueDate == nil) != (due == nil) {
		return true
	}
	if lt.DueDate != nil && due != nil && *lt.DueDate != *due {
		return true
	}
	return false
}

func removeSyncSubtask(parent *store.SyncTask, subtaskID uuid.UUID) {
	for i := range parent.SyncSubtasks {
		if parent.SyncSubtasks[i].ID == subtaskID {
			parent.SyncSubtasks = append(parent.SyncSubtasks[:i], parent.SyncSubtasks[i+1:]...)
			return
		}
	}
}

func sanitizeListName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "Untitled List"
	}
	return truncateRunes(s, 120)
}

func sanitizeTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "(Untitled)"
	}
	return truncateRunes(s, 500)
}

func sanitizeNotes(raw string) string {
	return truncateRunes(raw, 20000)
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
