package store

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
)

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp
}

func nonNilCloneBytes(b []byte) []byte {
	if len(b) == 0 {
		return []byte{}
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp
}

func cloneStringPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

func cloneGoogleConnection(c *GoogleConnection) GoogleConnection {
	return GoogleConnection{
		UserID:          c.UserID,
		GoogleEmail:     c.GoogleEmail,
		AccessTokenEnc:  cloneBytes(c.AccessTokenEnc),
		RefreshTokenEnc: cloneBytes(c.RefreshTokenEnc),
		TokenExpiry:     c.TokenExpiry,
		Status:          c.Status,
		LastSyncedAt:    cloneTimePtr(c.LastSyncedAt),
		LastError:       c.LastError,
		CreatedAt:       c.CreatedAt,
		UpdatedAt:       c.UpdatedAt,
	}
}

func (m *MemoryStore) GetGoogleConnection(ctx context.Context, userID uuid.UUID) (*GoogleConnection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	c, ok := m.googleConns[userID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneGoogleConnection(c)
	return &cp, nil
}

func (m *MemoryStore) UpsertGoogleConnection(ctx context.Context, in UpsertGoogleConnectionInput) (GoogleConnection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	status := in.Status
	if status == "" {
		status = "connected"
	}
	if existing, ok := m.googleConns[in.UserID]; ok {
		existing.GoogleEmail = in.GoogleEmail
		existing.AccessTokenEnc = cloneBytes(in.AccessTokenEnc)
		if len(in.RefreshTokenEnc) > 0 {
			existing.RefreshTokenEnc = cloneBytes(in.RefreshTokenEnc)
		}
		existing.TokenExpiry = in.TokenExpiry
		existing.Status = status
		existing.LastError = in.LastError
		existing.UpdatedAt = now
		return cloneGoogleConnection(existing), nil
	}

	rec := &GoogleConnection{
		UserID:          in.UserID,
		GoogleEmail:     in.GoogleEmail,
		AccessTokenEnc:  nonNilCloneBytes(in.AccessTokenEnc),
		RefreshTokenEnc: nonNilCloneBytes(in.RefreshTokenEnc),
		TokenExpiry:     in.TokenExpiry,
		Status:          status,
		LastError:       in.LastError,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	m.googleConns[in.UserID] = rec
	return cloneGoogleConnection(rec), nil
}

func (m *MemoryStore) UpdateGoogleTokens(ctx context.Context, userID uuid.UUID, in UpdateGoogleTokensInput) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.googleConns[userID]
	if !ok {
		return ErrNotFound
	}
	rec.AccessTokenEnc = cloneBytes(in.AccessTokenEnc)
	if len(in.RefreshTokenEnc) > 0 {
		rec.RefreshTokenEnc = cloneBytes(in.RefreshTokenEnc)
	}
	rec.TokenExpiry = in.TokenExpiry
	rec.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *MemoryStore) UpdateGoogleStatus(ctx context.Context, userID uuid.UUID, in UpdateGoogleStatusInput) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.googleConns[userID]
	if !ok {
		return ErrNotFound
	}
	if in.Status != "" {
		rec.Status = in.Status
	}
	if in.LastSyncedAt != nil {
		rec.LastSyncedAt = cloneTimePtr(in.LastSyncedAt)
	}
	rec.LastError = in.LastError
	rec.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *MemoryStore) DeleteGoogleConnection(ctx context.Context, userID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.googleConns, userID)
	for id, t := range m.tombstones {
		if t.UserID == userID {
			delete(m.tombstones, id)
		}
	}
	return nil
}

func (m *MemoryStore) ListActiveGoogleConnections(ctx context.Context) ([]GoogleConnection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]GoogleConnection, 0)
	for _, c := range m.googleConns {
		if c.Status != "error" {
			out = append(out, cloneGoogleConnection(c))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) GetSyncLists(ctx context.Context, userID uuid.UUID) ([]SyncTaskList, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]SyncTaskList, 0)
	for _, rec := range m.lists {
		if rec.UserID == userID {
			out = append(out, toSyncTaskList(rec))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position < out[j].Position
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out, nil
}

func (m *MemoryStore) GetSyncTasks(ctx context.Context, userID uuid.UUID) ([]SyncTask, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]SyncTask, 0)
	for _, rec := range m.tasks {
		if rec.UserID != userID {
			continue
		}
		out = append(out, m.cloneSyncTaskLocked(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position < out[j].Position
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID.String() > out[j].ID.String()
	})
	return out, nil
}

func (m *MemoryStore) GetGoogleSyncTombstones(ctx context.Context, userID uuid.UUID) ([]GoogleSyncTombstone, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]GoogleSyncTombstone, 0)
	for _, t := range m.tombstones {
		if t.UserID == userID {
			out = append(out, *t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out, nil
}

func (m *MemoryStore) DeleteGoogleSyncTombstone(ctx context.Context, userID, tombstoneID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if t, ok := m.tombstones[tombstoneID]; ok && t.UserID == userID {
		delete(m.tombstones, tombstoneID)
	}
	return nil
}

func (m *MemoryStore) SyncCreateList(ctx context.Context, userID uuid.UUID, in SyncCreateListInput) (SyncTaskList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	maxPos := 0.0
	for _, rec := range m.lists {
		if rec.UserID == userID && rec.List.Position > maxPos {
			maxPos = rec.List.Position
		}
	}
	now := time.Now().UTC()
	updatedAt := now
	if in.GoogleUpdatedAt != nil {
		updatedAt = *in.GoogleUpdatedAt
	}
	gid := in.GoogleID
	rec := &memList{
		UserID: userID,
		List: TaskList{
			ID:        newUUIDv7(),
			Name:      in.Name,
			Color:     in.Color,
			Position:  maxPos + PositionStep,
			CreatedAt: now,
		},
		UpdatedAt:       updatedAt,
		GoogleID:        &gid,
		GoogleETag:      in.GoogleETag,
		GoogleUpdatedAt: cloneTimePtr(in.GoogleUpdatedAt),
		Dirty:           false,
	}
	m.lists[rec.List.ID] = rec
	return toSyncTaskList(rec), nil
}

func (m *MemoryStore) SyncUpdateList(ctx context.Context, userID, listID uuid.UUID, in SyncUpdateListInput) (SyncTaskList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.lists[listID]
	if !ok || rec.UserID != userID {
		return SyncTaskList{}, ErrNotFound
	}
	if in.Name != nil {
		rec.List.Name = *in.Name
	}
	if in.ClearGoogleID {
		rec.GoogleID = nil
		rec.GoogleETag = ""
		rec.GoogleUpdatedAt = nil
	} else if in.GoogleID != nil {
		rec.GoogleID = cloneStringPtr(in.GoogleID)
	}
	if in.GoogleETag != nil {
		rec.GoogleETag = *in.GoogleETag
	}
	if in.GoogleUpdatedAt != nil {
		rec.GoogleUpdatedAt = cloneTimePtr(in.GoogleUpdatedAt)
	}
	if in.Dirty != nil {
		if !*in.Dirty && in.ExpectedUpdatedAt != nil {
			if rec.UpdatedAt.Equal(*in.ExpectedUpdatedAt) {
				rec.Dirty = false
			}
		} else {
			rec.Dirty = *in.Dirty
		}
	}
	if in.UpdatedAt != nil {
		rec.UpdatedAt = *in.UpdatedAt
	}
	return toSyncTaskList(rec), nil
}

func (m *MemoryStore) SyncDeleteList(ctx context.Context, userID, listID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.lists[listID]
	if !ok || rec.UserID != userID {
		return ErrNotFound
	}
	count := 0
	for _, l := range m.lists {
		if l.UserID == userID {
			count++
		}
	}
	if count <= 1 {
		return ErrLastList
	}
	delete(m.lists, listID)
	for tid, t := range m.tasks {
		if t.UserID == userID && t.Task.ListID == listID {
			delete(m.tasks, tid)
			for sid, st := range m.subtasks {
				if st.Subtask.TaskID == tid {
					delete(m.subtasks, sid)
				}
			}
		}
	}
	return nil
}

func (m *MemoryStore) SyncCreateTask(ctx context.Context, userID uuid.UUID, in SyncCreateTaskInput) (SyncTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lst, ok := m.lists[in.ListID]
	if !ok || lst.UserID != userID {
		return SyncTask{}, ErrInvalidList
	}
	hasMin := false
	minPos := PositionStep
	for _, rec := range m.tasks {
		if rec.UserID == userID && rec.DeletedAt == nil {
			if !hasMin || rec.Task.Position < minPos {
				minPos = rec.Task.Position
				hasMin = true
			}
		}
	}
	now := time.Now().UTC()
	updatedAt := now
	if in.GoogleUpdatedAt != nil {
		updatedAt = *in.GoogleUpdatedAt
	}
	gid := in.GoogleID
	gListID := in.GoogleListID
	rec := &memTask{
		UserID: userID,
		Task: Task{
			ID:        newUUIDv7(),
			ListID:    in.ListID,
			Title:     in.Title,
			Notes:     in.Notes,
			DueDate:   cloneStringPtr(in.DueDate),
			Starred:   false,
			Completed: in.Completed,
			Position:  minPos - PositionStep,
			CreatedAt: now,
			UpdatedAt: updatedAt,
			Subtasks:  make([]Subtask, 0),
		},
		CompletedAt:     cloneTimePtr(in.CompletedAt),
		GoogleID:        &gid,
		GoogleListID:    &gListID,
		GoogleETag:      in.GoogleETag,
		GoogleUpdatedAt: cloneTimePtr(in.GoogleUpdatedAt),
		Dirty:           false,
	}
	m.tasks[rec.Task.ID] = rec
	return m.cloneSyncTaskLocked(rec), nil
}

func (m *MemoryStore) SyncUpdateTask(ctx context.Context, userID, taskID uuid.UUID, in SyncUpdateTaskInput) (SyncTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.tasks[taskID]
	if !ok || rec.UserID != userID {
		return SyncTask{}, ErrNotFound
	}
	if in.ListID != nil {
		lst, exists := m.lists[*in.ListID]
		if !exists || lst.UserID != userID {
			return SyncTask{}, ErrInvalidList
		}
		rec.Task.ListID = *in.ListID
	}
	if in.Title != nil {
		rec.Task.Title = *in.Title
	}
	if in.Notes != nil {
		rec.Task.Notes = *in.Notes
	}
	if in.DueDateSet {
		rec.Task.DueDate = cloneStringPtr(in.DueDate)
	}
	if in.Completed != nil {
		rec.Task.Completed = *in.Completed
	}
	if in.CompletedAtSet {
		rec.CompletedAt = cloneTimePtr(in.CompletedAt)
	}
	if in.ClearGoogleID {
		rec.GoogleID = nil
		rec.GoogleListID = nil
		rec.GoogleETag = ""
		rec.GoogleUpdatedAt = nil
	} else {
		if in.GoogleID != nil {
			rec.GoogleID = cloneStringPtr(in.GoogleID)
		}
		if in.GoogleListID != nil {
			rec.GoogleListID = cloneStringPtr(in.GoogleListID)
		}
	}
	if in.GoogleETag != nil {
		rec.GoogleETag = *in.GoogleETag
	}
	if in.GoogleUpdatedAt != nil {
		rec.GoogleUpdatedAt = cloneTimePtr(in.GoogleUpdatedAt)
	}
	if in.Dirty != nil {
		if !*in.Dirty && in.ExpectedUpdatedAt != nil {
			if rec.Task.UpdatedAt.Equal(*in.ExpectedUpdatedAt) {
				rec.Dirty = false
			}
		} else {
			rec.Dirty = *in.Dirty
		}
	}
	if in.UpdatedAt != nil {
		rec.Task.UpdatedAt = *in.UpdatedAt
	}
	return m.cloneSyncTaskLocked(rec), nil
}

func (m *MemoryStore) SyncSoftDeleteTask(ctx context.Context, userID, taskID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.tasks[taskID]
	if !ok || rec.UserID != userID {
		return ErrNotFound
	}
	now := time.Now().UTC()
	rec.DeletedAt = &now
	rec.Dirty = false
	rec.GoogleID = nil
	rec.GoogleListID = nil
	rec.GoogleETag = ""
	rec.GoogleUpdatedAt = nil
	for _, st := range m.subtasks {
		if st.UserID == userID && st.Subtask.TaskID == taskID {
			st.Dirty = false
			st.GoogleID = nil
			st.GoogleListID = nil
			st.GoogleETag = ""
			st.GoogleUpdatedAt = nil
		}
	}
	return nil
}

func (m *MemoryStore) SyncClearDeletedTaskSyncState(ctx context.Context, userID, taskID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.tasks[taskID]
	if !ok || rec.UserID != userID || rec.DeletedAt == nil {
		return nil
	}
	rec.Dirty = false
	rec.GoogleID = nil
	rec.GoogleListID = nil
	rec.GoogleETag = ""
	rec.GoogleUpdatedAt = nil
	for _, st := range m.subtasks {
		if st.UserID == userID && st.Subtask.TaskID == taskID {
			st.Dirty = false
			st.GoogleID = nil
			st.GoogleListID = nil
			st.GoogleETag = ""
			st.GoogleUpdatedAt = nil
		}
	}
	return nil
}

func (m *MemoryStore) SyncCreateSubtask(ctx context.Context, userID uuid.UUID, in SyncCreateSubtaskInput) (SyncSubtask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.tasks[in.TaskID]
	if !ok || t.UserID != userID || t.DeletedAt != nil {
		return SyncSubtask{}, ErrNotFound
	}
	maxPos := 0.0
	for _, st := range m.subtasks {
		if st.UserID == userID && st.Subtask.TaskID == in.TaskID && st.Subtask.Position > maxPos {
			maxPos = st.Subtask.Position
		}
	}
	now := time.Now().UTC()
	updatedAt := now
	if in.GoogleUpdatedAt != nil {
		updatedAt = *in.GoogleUpdatedAt
	}
	gid := in.GoogleID
	gListID := in.GoogleListID
	rec := &memSubtask{
		UserID: userID,
		Subtask: Subtask{
			ID:        newUUIDv7(),
			TaskID:    in.TaskID,
			Title:     in.Title,
			Completed: in.Completed,
			Position:  maxPos + PositionStep,
		},
		CreatedAt:       now,
		UpdatedAt:       updatedAt,
		GoogleID:        &gid,
		GoogleListID:    &gListID,
		GoogleETag:      in.GoogleETag,
		GoogleUpdatedAt: cloneTimePtr(in.GoogleUpdatedAt),
		Dirty:           false,
	}
	m.subtasks[rec.Subtask.ID] = rec
	return toSyncSubtask(rec), nil
}

func (m *MemoryStore) SyncUpdateSubtask(ctx context.Context, userID, subtaskID uuid.UUID, in SyncUpdateSubtaskInput) (SyncSubtask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.subtasks[subtaskID]
	if !ok || rec.UserID != userID {
		return SyncSubtask{}, ErrNotFound
	}
	if in.Title != nil {
		rec.Subtask.Title = *in.Title
	}
	if in.Completed != nil {
		rec.Subtask.Completed = *in.Completed
	}
	if in.ClearGoogleID {
		rec.GoogleID = nil
		rec.GoogleListID = nil
		rec.GoogleETag = ""
		rec.GoogleUpdatedAt = nil
	} else {
		if in.GoogleID != nil {
			rec.GoogleID = cloneStringPtr(in.GoogleID)
		}
		if in.GoogleListID != nil {
			rec.GoogleListID = cloneStringPtr(in.GoogleListID)
		}
	}
	if in.GoogleETag != nil {
		rec.GoogleETag = *in.GoogleETag
	}
	if in.GoogleUpdatedAt != nil {
		rec.GoogleUpdatedAt = cloneTimePtr(in.GoogleUpdatedAt)
	}
	if in.Dirty != nil {
		if !*in.Dirty && in.ExpectedUpdatedAt != nil {
			if rec.UpdatedAt.Equal(*in.ExpectedUpdatedAt) {
				rec.Dirty = false
			}
		} else {
			rec.Dirty = *in.Dirty
		}
	}
	if in.UpdatedAt != nil {
		rec.UpdatedAt = *in.UpdatedAt
	}
	return toSyncSubtask(rec), nil
}

func (m *MemoryStore) SyncDeleteSubtask(ctx context.Context, userID, subtaskID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.subtasks[subtaskID]
	if !ok || rec.UserID != userID {
		return ErrNotFound
	}
	delete(m.subtasks, subtaskID)
	return nil
}

func toSyncTaskList(rec *memList) SyncTaskList {
	return SyncTaskList{
		TaskList:        rec.List,
		UpdatedAt:       rec.UpdatedAt,
		GoogleID:        cloneStringPtr(rec.GoogleID),
		GoogleETag:      rec.GoogleETag,
		GoogleUpdatedAt: cloneTimePtr(rec.GoogleUpdatedAt),
		Dirty:           rec.Dirty,
	}
}

func toSyncSubtask(rec *memSubtask) SyncSubtask {
	return SyncSubtask{
		Subtask:         rec.Subtask,
		CreatedAt:       rec.CreatedAt,
		UpdatedAt:       rec.UpdatedAt,
		GoogleID:        cloneStringPtr(rec.GoogleID),
		GoogleListID:    cloneStringPtr(rec.GoogleListID),
		GoogleETag:      rec.GoogleETag,
		GoogleUpdatedAt: cloneTimePtr(rec.GoogleUpdatedAt),
		Dirty:           rec.Dirty,
	}
}

func (m *MemoryStore) cloneSyncTaskLocked(rec *memTask) SyncTask {
	base := m.cloneTaskWithSubtasksLocked(rec)
	subs := make([]SyncSubtask, 0)
	for _, st := range m.subtasks {
		if st.UserID == rec.UserID && st.Subtask.TaskID == rec.Task.ID {
			subs = append(subs, toSyncSubtask(st))
		}
	}
	sort.Slice(subs, func(i, j int) bool {
		if subs[i].Position != subs[j].Position {
			return subs[i].Position < subs[j].Position
		}
		if !subs[i].CreatedAt.Equal(subs[j].CreatedAt) {
			return subs[i].CreatedAt.Before(subs[j].CreatedAt)
		}
		return subs[i].ID.String() < subs[j].ID.String()
	})
	return SyncTask{
		Task:            base,
		CompletedAt:     cloneTimePtr(rec.CompletedAt),
		DeletedAt:       cloneTimePtr(rec.DeletedAt),
		GoogleID:        cloneStringPtr(rec.GoogleID),
		GoogleListID:    cloneStringPtr(rec.GoogleListID),
		GoogleETag:      rec.GoogleETag,
		GoogleUpdatedAt: cloneTimePtr(rec.GoogleUpdatedAt),
		Dirty:           rec.Dirty,
		SyncSubtasks:    subs,
	}
}
