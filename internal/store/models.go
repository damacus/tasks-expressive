package store

import (
	"time"

	"github.com/google/uuid"
)

const PositionStep = 65536.0

// User represents an authenticated user profile scoped by OIDC sub claim.
type User struct {
	ID      uuid.UUID `json:"id"`
	Sub     string    `json:"sub"`
	Email   string    `json:"email"`
	Name    string    `json:"name"`
	Picture string    `json:"picture"`
}

// Preferences holds per-user UI theme & ambient surface settings.
type Preferences struct {
	Theme   string `json:"theme"`
	Mode    string `json:"mode"`
	Ambient bool   `json:"ambient"`
}

// UserWithPreferences pairs a user profile with their persisted theme preferences.
type UserWithPreferences struct {
	User        User        `json:"user"`
	Preferences Preferences `json:"preferences"`
}

// Session represents a server-side authenticated browser session.
type Session struct {
	TokenHash  []byte
	UserID     uuid.UUID
	OIDCSub    string
	ExpiresAt  time.Time
	CreatedAt  time.Time
	LastSeenAt time.Time
}

// SessionAuth bundles an active session with its associated user and preferences.
type SessionAuth struct {
	Session     Session
	User        User
	Preferences Preferences
}

// TaskList represents a user's custom list / Kanban column.
type TaskList struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Color     string    `json:"color"`
	Position  float64   `json:"position"`
	CreatedAt time.Time `json:"createdAt"`
}

// Subtask represents a checklist step under a parent task.
type Subtask struct {
	ID        uuid.UUID `json:"id"`
	TaskID    uuid.UUID `json:"taskId"`
	Title     string    `json:"title"`
	Completed bool      `json:"completed"`
	Position  float64   `json:"position"`
}

// Task represents a task item with nested subtasks.
type Task struct {
	ID        uuid.UUID `json:"id"`
	ListID    uuid.UUID `json:"listId"`
	Title     string    `json:"title"`
	Notes     string    `json:"notes"`
	DueDate   *string   `json:"dueDate"` // "YYYY-MM-DD" or null
	Starred   bool      `json:"starred"`
	Completed bool      `json:"completed"`
	Position  float64   `json:"position"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Subtasks  []Subtask `json:"subtasks"`
}

// Workspace is the single round-trip bootstrap payload for the UI.
type Workspace struct {
	Lists []TaskList `json:"lists"`
	Tasks []Task     `json:"tasks"`
}

type UpsertUserInput struct {
	Sub     string
	Email   string
	Name    string
	Picture string
}

type UpdatePreferencesInput struct {
	Theme   *string
	Mode    *string
	Ambient *bool
}

type CreateListInput struct {
	Name  string
	Color string
}

type UpdateListInput struct {
	Name     *string
	Color    *string
	Position *float64
}

type TaskFilter struct {
	ListID    *uuid.UUID
	Completed *bool
	Starred   *bool
}

type CreateTaskInput struct {
	ListID  uuid.UUID
	Title   string
	Notes   string
	DueDate *string // "YYYY-MM-DD" or nil
	Starred bool
}

type UpdateTaskInput struct {
	Title      *string
	Notes      *string
	ListID     *uuid.UUID
	DueDateSet bool
	DueDate    *string // valid when DueDateSet is true; nil clears due_date
	Starred    *bool
	Completed  *bool
	Position   *float64
}

type CreateSubtaskInput struct {
	Title string
}

type UpdateSubtaskInput struct {
	Title     *string
	Completed *bool
	Position  *float64
}

type starterListSpec struct {
	Name  string
	Color string
}

// StarterLists mirrors the 4 default lists from the prototype on first user creation.
var StarterLists = []starterListSpec{
	{Name: "Personal", Color: "#10B981"},
	{Name: "Work", Color: "#3B82F6"},
	{Name: "Projects", Color: "#8B5CF6"},
	{Name: "Errands", Color: "#F59E0B"},
}

func newUUIDv7() uuid.UUID {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.New()
	}
	return id
}
