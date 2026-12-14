package store

import (
	"context"
	"encoding/hex"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

type memList struct {
	UserID          uuid.UUID
	List            TaskList
	UpdatedAt       time.Time
	GoogleID        *string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
	Dirty           bool
}

type memTask struct {
	UserID          uuid.UUID
	Task            Task
	CompletedAt     *time.Time
	DeletedAt       *time.Time
	GoogleID        *string
	GoogleListID    *string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
	Dirty           bool
}

type memSubtask struct {
	UserID          uuid.UUID
	Subtask         Subtask
	CreatedAt       time.Time
	UpdatedAt       time.Time
	GoogleID        *string
	GoogleListID    *string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
	Dirty           bool
}

// MemoryStore is a concurrency-safe in-memory implementation of Store used in tests.
type MemoryStore struct {
	mu          sync.RWMutex
	pingErr     error
	users       map[uuid.UUID]*UserWithPreferences
	subToID     map[string]uuid.UUID
	sessions    map[string]Session
	lists       map[uuid.UUID]*memList
	tasks       map[uuid.UUID]*memTask
	subtasks    map[uuid.UUID]*memSubtask
	googleConns map[uuid.UUID]*GoogleConnection
	tombstones  map[uuid.UUID]*GoogleSyncTombstone
}

// NewMemoryStore creates an initialized MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		users:       make(map[uuid.UUID]*UserWithPreferences),
		subToID:     make(map[string]uuid.UUID),
		sessions:    make(map[string]Session),
		lists:       make(map[uuid.UUID]*memList),
		tasks:       make(map[uuid.UUID]*memTask),
		subtasks:    make(map[uuid.UUID]*memSubtask),
		googleConns: make(map[uuid.UUID]*GoogleConnection),
		tombstones:  make(map[uuid.UUID]*GoogleSyncTombstone),
	}
}

// SetPingError lets tests simulate database outages for readiness checks.
func (m *MemoryStore) SetPingError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pingErr = err
}

func (m *MemoryStore) Ping(ctx context.Context) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pingErr
}

func (m *MemoryStore) UpsertUser(ctx context.Context, in UpsertUserInput) (UserWithPreferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if id, ok := m.subToID[in.Sub]; ok {
		u := m.users[id]
		if in.Email != "" {
			u.User.Email = in.Email
		}
		if in.Name != "" {
			u.User.Name = in.Name
		}
		if in.Picture != "" {
			u.User.Picture = in.Picture
		}
		return *u, nil
	}

	userID := newUUIDv7()
	now := time.Now().UTC()
	rec := &UserWithPreferences{
		User: User{
			ID:      userID,
			Sub:     in.Sub,
			Email:   in.Email,
			Name:    in.Name,
			Picture: in.Picture,
		},
		Preferences: Preferences{
			Theme:   "frost",
			Mode:    "light",
			Ambient: true,
		},
	}
	m.users[userID] = rec
	m.subToID[in.Sub] = userID

	for i, spec := range StarterLists {
		listID := newUUIDv7()
		m.lists[listID] = &memList{
			UserID: userID,
			List: TaskList{
				ID:        listID,
				Name:      spec.Name,
				Color:     spec.Color,
				Position:  PositionStep * float64(i+1),
				CreatedAt: now,
			},
			UpdatedAt: now,
		}
	}
	return *rec, nil
}

func (m *MemoryStore) UpdatePreferences(ctx context.Context, userID uuid.UUID, in UpdatePreferencesInput) (Preferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	u, ok := m.users[userID]
	if !ok {
		return Preferences{}, ErrNotFound
	}
	if in.Theme != nil {
		u.Preferences.Theme = *in.Theme
	}
	if in.Mode != nil {
		u.Preferences.Mode = *in.Mode
	}
	if in.Ambient != nil {
		u.Preferences.Ambient = *in.Ambient
	}
	return u.Preferences, nil
}

func (m *MemoryStore) CreateSession(ctx context.Context, sess Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := sess
	cp.TokenHash = append([]byte(nil), sess.TokenHash...)
	m.sessions[hex.EncodeToString(sess.TokenHash)] = cp
	return nil
}

func (m *MemoryStore) GetSessionAuth(ctx context.Context, tokenHash []byte) (*SessionAuth, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	sess, ok := m.sessions[hex.EncodeToString(tokenHash)]
	if !ok || !sess.ExpiresAt.After(time.Now().UTC()) {
		return nil, ErrNotFound
	}
	u, ok := m.users[sess.UserID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := sess
	cp.TokenHash = append([]byte(nil), sess.TokenHash...)
	return &SessionAuth{
		Session:     cp,
		User:        u.User,
		Preferences: u.Preferences,
	}, nil
}

func (m *MemoryStore) RenewSession(ctx context.Context, tokenHash []byte, newExpiresAt, lastSeenAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := hex.EncodeToString(tokenHash)
	sess, ok := m.sessions[key]
	if !ok {
		return nil
	}
	sess.ExpiresAt = newExpiresAt
	sess.LastSeenAt = lastSeenAt
	m.sessions[key] = sess
	return nil
}

func (m *MemoryStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, hex.EncodeToString(tokenHash))
	return nil
}

func (m *MemoryStore) GetWorkspace(ctx context.Context, userID uuid.UUID) (Workspace, error) {
	lists, err := m.GetLists(ctx, userID)
	if err != nil {
		return Workspace{}, err
	}
	tasks, err := m.GetTasks(ctx, userID, TaskFilter{})
	if err != nil {
		return Workspace{}, err
	}
	return Workspace{Lists: lists, Tasks: tasks}, nil
}

func (m *MemoryStore) GetLists(ctx context.Context, userID uuid.UUID) ([]TaskList, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]TaskList, 0)
	for _, rec := range m.lists {
		if rec.UserID == userID {
			out = append(out, rec.List)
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

func (m *MemoryStore) CreateList(ctx context.Context, userID uuid.UUID, in CreateListInput) (TaskList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	maxPos := 0.0
	for _, rec := range m.lists {
		if rec.UserID == userID && rec.List.Position > maxPos {
			maxPos = rec.List.Position
		}
	}
	now := time.Now().UTC()
	l := TaskList{
		ID:        newUUIDv7(),
		Name:      in.Name,
		Color:     in.Color,
		Position:  maxPos + PositionStep,
		CreatedAt: now,
	}
	m.lists[l.ID] = &memList{
		UserID:    userID,
		List:      l,
		UpdatedAt: now,
		Dirty:     true,
	}
	return l, nil
}

func (m *MemoryStore) UpdateList(ctx context.Context, userID, listID uuid.UUID, in UpdateListInput) (TaskList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.lists[listID]
	if !ok || rec.UserID != userID {
		return TaskList{}, ErrNotFound
	}
	if in.Name != nil {
		rec.List.Name = *in.Name
		rec.Dirty = true
		rec.UpdatedAt = time.Now().UTC()
	}
	if in.Color != nil {
		rec.List.Color = *in.Color
	}
	if in.Position != nil {
		rec.List.Position = *in.Position
	}
	return rec.List, nil
}

func (m *MemoryStore) DeleteList(ctx context.Context, userID, listID uuid.UUID) error {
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
	now := time.Now().UTC()
	if rec.GoogleID != nil && *rec.GoogleID != "" {
		tomb := &GoogleSyncTombstone{
			ID:           newUUIDv7(),
			UserID:       userID,
			EntityType:   "list",
			GoogleListID: *rec.GoogleID,
			CreatedAt:    now,
		}
		m.tombstones[tomb.ID] = tomb
	}
	delete(m.lists, listID)
	for tid, t := range m.tasks {
		if t.UserID == userID && t.Task.ListID == listID {
			// If a task was moved here from another synced list and not yet synced, tombstone its old Google copy.
			if t.GoogleID != nil && *t.GoogleID != "" && t.GoogleListID != nil && *t.GoogleListID != "" {
				if rec.GoogleID == nil || *t.GoogleListID != *rec.GoogleID {
					tomb := &GoogleSyncTombstone{
						ID:           newUUIDv7(),
						UserID:       userID,
						EntityType:   "task",
						GoogleListID: *t.GoogleListID,
						GoogleTaskID: *t.GoogleID,
						CreatedAt:    now,
					}
					m.tombstones[tomb.ID] = tomb
				}
			}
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

func (m *MemoryStore) GetTasks(ctx context.Context, userID uuid.UUID, filter TaskFilter) ([]Task, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]Task, 0)
	for _, rec := range m.tasks {
		if rec.UserID != userID || rec.DeletedAt != nil {
			continue
		}
		if filter.ListID != nil && rec.Task.ListID != *filter.ListID {
			continue
		}
		if filter.Completed != nil && rec.Task.Completed != *filter.Completed {
			continue
		}
		if filter.Starred != nil && rec.Task.Starred != *filter.Starred {
			continue
		}
		out = append(out, m.cloneTaskWithSubtasksLocked(rec))
	}
	sortTasks(out)
	return out, nil
}

func (m *MemoryStore) CreateTask(ctx context.Context, userID uuid.UUID, in CreateTaskInput) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lst, ok := m.lists[in.ListID]
	if !ok || lst.UserID != userID {
		return Task{}, ErrInvalidList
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
	var dueCopy *string
	if in.DueDate != nil {
		s := *in.DueDate
		dueCopy = &s
	}
	t := Task{
		ID:        newUUIDv7(),
		ListID:    in.ListID,
		Title:     in.Title,
		Notes:     in.Notes,
		DueDate:   dueCopy,
		Starred:   in.Starred,
		Completed: false,
		Position:  minPos - PositionStep,
		CreatedAt: now,
		UpdatedAt: now,
		Subtasks:  make([]Subtask, 0),
	}
	m.tasks[t.ID] = &memTask{UserID: userID, Task: t, Dirty: true}
	return t, nil
}

func (m *MemoryStore) UpdateTask(ctx context.Context, userID, taskID uuid.UUID, in UpdateTaskInput) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.tasks[taskID]
	if !ok || rec.UserID != userID || rec.DeletedAt != nil {
		return Task{}, ErrNotFound
	}
	syncedFieldChanged := false
	if in.ListID != nil {
		lst, exists := m.lists[*in.ListID]
		if !exists || lst.UserID != userID {
			return Task{}, ErrInvalidList
		}
		rec.Task.ListID = *in.ListID
		syncedFieldChanged = true
	}
	if in.Title != nil {
		rec.Task.Title = *in.Title
		syncedFieldChanged = true
	}
	if in.Notes != nil {
		rec.Task.Notes = *in.Notes
		syncedFieldChanged = true
	}
	if in.DueDateSet {
		if in.DueDate == nil {
			rec.Task.DueDate = nil
		} else {
			s := *in.DueDate
			rec.Task.DueDate = &s
		}
		syncedFieldChanged = true
	}
	if in.Starred != nil {
		rec.Task.Starred = *in.Starred
	}
	now := time.Now().UTC()
	if in.Completed != nil {
		rec.Task.Completed = *in.Completed
		if *in.Completed {
			if rec.CompletedAt == nil {
				t := now
				rec.CompletedAt = &t
			}
		} else {
			rec.CompletedAt = nil
		}
		syncedFieldChanged = true
	}
	if in.Position != nil {
		rec.Task.Position = *in.Position
	}
	if syncedFieldChanged {
		rec.Dirty = true
		rec.Task.UpdatedAt = now
	}
	return m.cloneTaskWithSubtasksLocked(rec), nil
}

func (m *MemoryStore) SoftDeleteTask(ctx context.Context, userID, taskID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.tasks[taskID]
	if !ok || rec.UserID != userID || rec.DeletedAt != nil {
		return ErrNotFound
	}
	now := time.Now().UTC()
	rec.DeletedAt = &now
	rec.Task.UpdatedAt = now
	rec.Dirty = true
	return nil
}

func (m *MemoryStore) BulkSoftDeleteTasks(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]uuid.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	deleted := make([]uuid.UUID, 0)
	seen := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if rec, ok := m.tasks[id]; ok && rec.UserID == userID && rec.DeletedAt == nil {
			t := now
			rec.DeletedAt = &t
			rec.Task.UpdatedAt = now
			rec.Dirty = true
			deleted = append(deleted, id)
		}
	}
	return deleted, nil
}

func (m *MemoryStore) RestoreTasks(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	out := make([]Task, 0)
	seen := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if rec, ok := m.tasks[id]; ok && rec.UserID == userID && rec.DeletedAt != nil {
			rec.DeletedAt = nil
			rec.Task.UpdatedAt = now
			rec.Dirty = true
			out = append(out, m.cloneTaskWithSubtasksLocked(rec))
		}
	}
	sortTasks(out)
	return out, nil
}

func (m *MemoryStore) CreateSubtask(ctx context.Context, userID, taskID uuid.UUID, in CreateSubtaskInput) (Subtask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.tasks[taskID]
	if !ok || t.UserID != userID || t.DeletedAt != nil {
		return Subtask{}, ErrNotFound
	}
	maxPos := 0.0
	for _, st := range m.subtasks {
		if st.UserID == userID && st.Subtask.TaskID == taskID && st.Subtask.Position > maxPos {
			maxPos = st.Subtask.Position
		}
	}
	now := time.Now().UTC()
	st := Subtask{
		ID:        newUUIDv7(),
		TaskID:    taskID,
		Title:     in.Title,
		Completed: false,
		Position:  maxPos + PositionStep,
	}
	m.subtasks[st.ID] = &memSubtask{
		UserID:    userID,
		Subtask:   st,
		CreatedAt: now,
		UpdatedAt: now,
		Dirty:     true,
	}
	return st, nil
}

func (m *MemoryStore) UpdateSubtask(ctx context.Context, userID, taskID, subtaskID uuid.UUID, in UpdateSubtaskInput) (Subtask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.tasks[taskID]
	if !ok || t.UserID != userID || t.DeletedAt != nil {
		return Subtask{}, ErrNotFound
	}
	rec, ok := m.subtasks[subtaskID]
	if !ok || rec.UserID != userID || rec.Subtask.TaskID != taskID {
		return Subtask{}, ErrNotFound
	}
	syncedFieldChanged := false
	if in.Title != nil {
		rec.Subtask.Title = *in.Title
		syncedFieldChanged = true
	}
	if in.Completed != nil {
		rec.Subtask.Completed = *in.Completed
		syncedFieldChanged = true
	}
	if in.Position != nil {
		rec.Subtask.Position = *in.Position
	}
	if syncedFieldChanged {
		rec.Dirty = true
		rec.UpdatedAt = time.Now().UTC()
	}
	return rec.Subtask, nil
}

func (m *MemoryStore) DeleteSubtask(ctx context.Context, userID, taskID, subtaskID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.tasks[taskID]
	if !ok || t.UserID != userID || t.DeletedAt != nil {
		return ErrNotFound
	}
	rec, ok := m.subtasks[subtaskID]
	if !ok || rec.UserID != userID || rec.Subtask.TaskID != taskID {
		return ErrNotFound
	}
	if rec.GoogleID != nil && *rec.GoogleID != "" {
		gListID := ""
		if rec.GoogleListID != nil && *rec.GoogleListID != "" {
			gListID = *rec.GoogleListID
		} else if t.GoogleListID != nil && *t.GoogleListID != "" {
			gListID = *t.GoogleListID
		} else if lst, exists := m.lists[t.Task.ListID]; exists && lst.GoogleID != nil {
			gListID = *lst.GoogleID
		}
		if gListID != "" {
			tomb := &GoogleSyncTombstone{
				ID:           newUUIDv7(),
				UserID:       userID,
				EntityType:   "subtask",
				GoogleListID: gListID,
				GoogleTaskID: *rec.GoogleID,
				CreatedAt:    time.Now().UTC(),
			}
			m.tombstones[tomb.ID] = tomb
		}
	}
	delete(m.subtasks, subtaskID)
	return nil
}

func (m *MemoryStore) cloneTaskWithSubtasksLocked(rec *memTask) Task {
	cp := rec.Task
	if rec.Task.DueDate != nil {
		s := *rec.Task.DueDate
		cp.DueDate = &s
	}
	subs := make([]*memSubtask, 0)
	for _, st := range m.subtasks {
		if st.UserID == rec.UserID && st.Subtask.TaskID == rec.Task.ID {
			subs = append(subs, st)
		}
	}
	sort.Slice(subs, func(i, j int) bool {
		if subs[i].Subtask.Position != subs[j].Subtask.Position {
			return subs[i].Subtask.Position < subs[j].Subtask.Position
		}
		if !subs[i].CreatedAt.Equal(subs[j].CreatedAt) {
			return subs[i].CreatedAt.Before(subs[j].CreatedAt)
		}
		return subs[i].Subtask.ID.String() < subs[j].Subtask.ID.String()
	})
	cp.Subtasks = make([]Subtask, 0, len(subs))
	for _, st := range subs {
		cp.Subtasks = append(cp.Subtasks, st.Subtask)
	}
	return cp
}

func sortTasks(tasks []Task) {
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].Position != tasks[j].Position {
			return tasks[i].Position < tasks[j].Position
		}
		if !tasks[i].CreatedAt.Equal(tasks[j].CreatedAt) {
			return tasks[i].CreatedAt.After(tasks[j].CreatedAt)
		}
		return tasks[i].ID.String() > tasks[j].ID.String()
	})
}

var _ Store = (*MemoryStore)(nil)
var _ = errors.Is
