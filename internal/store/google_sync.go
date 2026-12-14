package store

import (
	"time"

	"github.com/google/uuid"
)

// GoogleConnection stores a user's encrypted Google OAuth tokens and sync state.
type GoogleConnection struct {
	UserID          uuid.UUID
	GoogleEmail     string
	AccessTokenEnc  []byte
	RefreshTokenEnc []byte
	TokenExpiry     time.Time
	Status          string // "connected", "syncing", "error"
	LastSyncedAt    *time.Time
	LastError       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// SyncTaskList is a TaskList enriched with Google Tasks sync metadata.
type SyncTaskList struct {
	TaskList
	UpdatedAt       time.Time
	GoogleID        *string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
	Dirty           bool
}

// SyncSubtask is a Subtask enriched with Google Tasks sync metadata.
type SyncSubtask struct {
	Subtask
	CreatedAt       time.Time
	UpdatedAt       time.Time
	GoogleID        *string
	GoogleListID    *string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
	Dirty           bool
}

// SyncTask is a Task enriched with Google Tasks sync metadata (including soft-deleted rows).
type SyncTask struct {
	Task
	CompletedAt     *time.Time
	DeletedAt       *time.Time
	GoogleID        *string
	GoogleListID    *string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
	Dirty           bool
	SyncSubtasks    []SyncSubtask
}

// GoogleSyncTombstone records an asynchronously pending remote delete for a list, task, or subtask.
type GoogleSyncTombstone struct {
	ID           uuid.UUID
	UserID       uuid.UUID
	EntityType   string // "list", "task", "subtask"
	GoogleListID string
	GoogleTaskID string
	CreatedAt    time.Time
}

type UpsertGoogleConnectionInput struct {
	UserID          uuid.UUID
	GoogleEmail     string
	AccessTokenEnc  []byte
	RefreshTokenEnc []byte
	TokenExpiry     time.Time
	Status          string
	LastError       string
}

type UpdateGoogleTokensInput struct {
	AccessTokenEnc  []byte
	RefreshTokenEnc []byte // optional: only updated if len > 0
	TokenExpiry     time.Time
}

type UpdateGoogleStatusInput struct {
	Status       string
	LastSyncedAt *time.Time // if non-nil, updates last_synced_at
	LastError    string
}

type SyncCreateListInput struct {
	Name            string
	Color           string
	GoogleID        string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
}

type SyncUpdateListInput struct {
	Name              *string
	GoogleID          *string
	ClearGoogleID     bool
	GoogleETag        *string
	GoogleUpdatedAt   *time.Time
	Dirty             *bool
	UpdatedAt         *time.Time
	ExpectedUpdatedAt *time.Time // optimistic check: only clear Dirty if row's updated_at still matches
}

type SyncCreateTaskInput struct {
	ListID          uuid.UUID
	Title           string
	Notes           string
	DueDate         *string
	Completed       bool
	CompletedAt     *time.Time
	GoogleID        string
	GoogleListID    string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
}

type SyncUpdateTaskInput struct {
	ListID            *uuid.UUID
	Title             *string
	Notes             *string
	DueDateSet        bool
	DueDate           *string
	Completed         *bool
	CompletedAtSet    bool
	CompletedAt       *time.Time
	GoogleID          *string
	GoogleListID      *string
	ClearGoogleID     bool
	GoogleETag        *string
	GoogleUpdatedAt   *time.Time
	Dirty             *bool
	UpdatedAt         *time.Time
	ExpectedUpdatedAt *time.Time // optimistic check: only clear Dirty if row's updated_at still matches
}

type SyncCreateSubtaskInput struct {
	TaskID          uuid.UUID
	Title           string
	Completed       bool
	GoogleID        string
	GoogleListID    string
	GoogleETag      string
	GoogleUpdatedAt *time.Time
}

type SyncUpdateSubtaskInput struct {
	Title             *string
	Completed         *bool
	GoogleID          *string
	GoogleListID      *string
	ClearGoogleID     bool
	GoogleETag        *string
	GoogleUpdatedAt   *time.Time
	Dirty             *bool
	UpdatedAt         *time.Time
	ExpectedUpdatedAt *time.Time // optimistic check: only clear Dirty if row's updated_at still matches
}
