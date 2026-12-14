package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrNotFound is returned when a requested resource does not exist or is not owned by the user.
	ErrNotFound = errors.New("resource not found")
	// ErrLastList is returned when attempting to delete the user's sole remaining list.
	ErrLastList = errors.New("cannot delete the last remaining list")
	// ErrInvalidList is returned when a referenced list does not exist or is not owned by the user.
	ErrInvalidList = errors.New("invalid list")
)

// Store defines all user-scoped persistence operations for Tasks Expressive.
type Store interface {
	Ping(ctx context.Context) error

	// Users & Sessions
	UpsertUser(ctx context.Context, in UpsertUserInput) (UserWithPreferences, error)
	UpdatePreferences(ctx context.Context, userID uuid.UUID, in UpdatePreferencesInput) (Preferences, error)
	CreateSession(ctx context.Context, sess Session) error
	GetSessionAuth(ctx context.Context, tokenHash []byte) (*SessionAuth, error)
	RenewSession(ctx context.Context, tokenHash []byte, newExpiresAt, lastSeenAt time.Time) error
	DeleteSession(ctx context.Context, tokenHash []byte) error

	// Workspace & Lists
	GetWorkspace(ctx context.Context, userID uuid.UUID) (Workspace, error)
	GetLists(ctx context.Context, userID uuid.UUID) ([]TaskList, error)
	CreateList(ctx context.Context, userID uuid.UUID, in CreateListInput) (TaskList, error)
	UpdateList(ctx context.Context, userID, listID uuid.UUID, in UpdateListInput) (TaskList, error)
	DeleteList(ctx context.Context, userID, listID uuid.UUID) error

	// Tasks (active tasks always exclude deleted_at IS NOT NULL)
	GetTasks(ctx context.Context, userID uuid.UUID, filter TaskFilter) ([]Task, error)
	CreateTask(ctx context.Context, userID uuid.UUID, in CreateTaskInput) (Task, error)
	UpdateTask(ctx context.Context, userID, taskID uuid.UUID, in UpdateTaskInput) (Task, error)
	SoftDeleteTask(ctx context.Context, userID, taskID uuid.UUID) error
	BulkSoftDeleteTasks(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]uuid.UUID, error)
	RestoreTasks(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]Task, error)

	// Subtasks (always verify parent task belongs to user and has deleted_at IS NULL)
	CreateSubtask(ctx context.Context, userID, taskID uuid.UUID, in CreateSubtaskInput) (Subtask, error)
	UpdateSubtask(ctx context.Context, userID, taskID, subtaskID uuid.UUID, in UpdateSubtaskInput) (Subtask, error)
	DeleteSubtask(ctx context.Context, userID, taskID, subtaskID uuid.UUID) error

	// Google Tasks Sync connections
	GetGoogleConnection(ctx context.Context, userID uuid.UUID) (*GoogleConnection, error)
	UpsertGoogleConnection(ctx context.Context, in UpsertGoogleConnectionInput) (GoogleConnection, error)
	UpdateGoogleTokens(ctx context.Context, userID uuid.UUID, in UpdateGoogleTokensInput) error
	UpdateGoogleStatus(ctx context.Context, userID uuid.UUID, in UpdateGoogleStatusInput) error
	DeleteGoogleConnection(ctx context.Context, userID uuid.UUID) error
	ListActiveGoogleConnections(ctx context.Context) ([]GoogleConnection, error)

	// Google Tasks Sync state & non-dirtying reconciliation helpers
	GetSyncLists(ctx context.Context, userID uuid.UUID) ([]SyncTaskList, error)
	GetSyncTasks(ctx context.Context, userID uuid.UUID) ([]SyncTask, error)
	GetGoogleSyncTombstones(ctx context.Context, userID uuid.UUID) ([]GoogleSyncTombstone, error)
	DeleteGoogleSyncTombstone(ctx context.Context, userID, tombstoneID uuid.UUID) error

	SyncCreateList(ctx context.Context, userID uuid.UUID, in SyncCreateListInput) (SyncTaskList, error)
	SyncUpdateList(ctx context.Context, userID, listID uuid.UUID, in SyncUpdateListInput) (SyncTaskList, error)
	SyncDeleteList(ctx context.Context, userID, listID uuid.UUID) error

	SyncCreateTask(ctx context.Context, userID uuid.UUID, in SyncCreateTaskInput) (SyncTask, error)
	SyncUpdateTask(ctx context.Context, userID, taskID uuid.UUID, in SyncUpdateTaskInput) (SyncTask, error)
	SyncSoftDeleteTask(ctx context.Context, userID, taskID uuid.UUID) error
	SyncClearDeletedTaskSyncState(ctx context.Context, userID, taskID uuid.UUID) error

	SyncCreateSubtask(ctx context.Context, userID uuid.UUID, in SyncCreateSubtaskInput) (SyncSubtask, error)
	SyncUpdateSubtask(ctx context.Context, userID, subtaskID uuid.UUID, in SyncUpdateSubtaskInput) (SyncSubtask, error)
	SyncDeleteSubtask(ctx context.Context, userID, subtaskID uuid.UUID) error
}
