package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/damacus/tasks-expressive/internal/auth"
	"github.com/damacus/tasks-expressive/internal/store"
)

const (
	maxBodyBytes     = 1 << 20 // 1 MiB
	maxListNameLen   = 120
	maxTitleLen      = 500
	maxNotesLen      = 20000
	maxBulkIDs       = 500
	defaultListColor = "#3B82F6"
)

var (
	hexColorRe = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	isoDateRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

func (s *Server) handleGetMe(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, store.UserWithPreferences{
		User:        sa.User,
		Preferences: sa.Preferences,
	})
}

func (s *Server) handlePatchPreferences(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())

	var body struct {
		Theme   *string `json:"theme"`
		Mode    *string `json:"mode"`
		Ambient *bool   `json:"ambient"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	if body.Theme == nil && body.Mode == nil && body.Ambient == nil {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "At least one preference field must be provided")
		return
	}
	if body.Theme != nil {
		switch *body.Theme {
		case "frost", "sage", "terracotta", "iris":
		default:
			writeJSONError(w, http.StatusBadRequest, "validation_error", "theme must be one of: frost, sage, terracotta, iris")
			return
		}
	}
	if body.Mode != nil {
		switch *body.Mode {
		case "light", "dark":
		default:
			writeJSONError(w, http.StatusBadRequest, "validation_error", "mode must be one of: light, dark")
			return
		}
	}

	prefs, err := s.store.UpdatePreferences(r.Context(), sa.User.ID, store.UpdatePreferencesInput{
		Theme:   body.Theme,
		Mode:    body.Mode,
		Ambient: body.Ambient,
	})
	if err != nil {
		s.handleStoreError(w, "update preferences", err)
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

func (s *Server) handleGetWorkspace(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	ws, err := s.store.GetWorkspace(r.Context(), sa.User.ID)
	if err != nil {
		s.handleStoreError(w, "get workspace", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) handleGetLists(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	lists, err := s.store.GetLists(r.Context(), sa.User.ID)
	if err != nil {
		s.handleStoreError(w, "get lists", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lists": lists})
}

func (s *Server) handleCreateList(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())

	var body struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	name := strings.TrimSpace(body.Name)
	if name == "" || utf8.RuneCountInString(name) > maxListNameLen {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "name must be 1 to 120 non-whitespace characters")
		return
	}
	color := strings.TrimSpace(body.Color)
	if color == "" {
		color = defaultListColor
	}
	if !hexColorRe.MatchString(color) {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "color must be a 6-digit hex code like #3B82F6")
		return
	}

	list, err := s.store.CreateList(r.Context(), sa.User.ID, store.CreateListInput{
		Name:  name,
		Color: color,
	})
	if err != nil {
		s.handleStoreError(w, "create list", err)
		return
	}
	s.notifyGoogleSync(sa.User.ID)
	writeJSON(w, http.StatusCreated, list)
}

func (s *Server) handlePatchList(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	listID, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}

	var body struct {
		Name     *string  `json:"name"`
		Color    *string  `json:"color"`
		Position *float64 `json:"position"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	if body.Name == nil && body.Color == nil && body.Position == nil {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "At least one field must be provided")
		return
	}

	in := store.UpdateListInput{}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || utf8.RuneCountInString(name) > maxListNameLen {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "name must be 1 to 120 non-whitespace characters")
			return
		}
		in.Name = &name
	}
	if body.Color != nil {
		color := strings.TrimSpace(*body.Color)
		if !hexColorRe.MatchString(color) {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "color must be a 6-digit hex code like #3B82F6")
			return
		}
		in.Color = &color
	}
	if body.Position != nil {
		if !isFinite(*body.Position) {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "position must be a finite number")
			return
		}
		in.Position = body.Position
	}

	list, err := s.store.UpdateList(r.Context(), sa.User.ID, listID, in)
	if err != nil {
		s.handleStoreError(w, "update list", err)
		return
	}
	if in.Name != nil {
		s.notifyGoogleSync(sa.User.ID)
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDeleteList(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	listID, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteList(r.Context(), sa.User.ID, listID); err != nil {
		s.handleStoreError(w, "delete list", err)
		return
	}
	s.notifyGoogleSync(sa.User.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetTasks(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	q := r.URL.Query()
	var filter store.TaskFilter

	if rawList := strings.TrimSpace(q.Get("listId")); rawList != "" {
		id, err := uuid.Parse(rawList)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "listId must be a valid UUID")
			return
		}
		filter.ListID = &id
	}
	if rawCompleted := strings.TrimSpace(q.Get("completed")); rawCompleted != "" {
		b, err := strconv.ParseBool(rawCompleted)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "completed must be a boolean")
			return
		}
		filter.Completed = &b
	}
	if rawStarred := strings.TrimSpace(q.Get("starred")); rawStarred != "" {
		b, err := strconv.ParseBool(rawStarred)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "starred must be a boolean")
			return
		}
		filter.Starred = &b
	}

	tasks, err := s.store.GetTasks(r.Context(), sa.User.ID, filter)
	if err != nil {
		s.handleStoreError(w, "get tasks", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())

	var body struct {
		Title   string  `json:"title"`
		ListID  string  `json:"listId"`
		Notes   string  `json:"notes"`
		DueDate *string `json:"dueDate"`
		Starred bool    `json:"starred"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	title := strings.TrimSpace(body.Title)
	if title == "" || utf8.RuneCountInString(title) > maxTitleLen {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "title must be 1 to 500 non-whitespace characters")
		return
	}
	if utf8.RuneCountInString(body.Notes) > maxNotesLen {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "notes exceeds maximum length")
		return
	}
	listID, err := uuid.Parse(strings.TrimSpace(body.ListID))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "listId must be a valid UUID")
		return
	}
	dueDate, err := parseOptionalDueDate(body.DueDate)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "validation_error", err.Error())
		return
	}

	task, err := s.store.CreateTask(r.Context(), sa.User.ID, store.CreateTaskInput{
		ListID:  listID,
		Title:   title,
		Notes:   body.Notes,
		DueDate: dueDate,
		Starred: body.Starred,
	})
	if err != nil {
		s.handleStoreError(w, "create task", err)
		return
	}
	s.notifyGoogleSync(sa.User.ID)
	writeJSON(w, http.StatusCreated, task)
}

func (s *Server) handlePatchTask(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	taskID, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}

	var body struct {
		Title     *string          `json:"title"`
		Notes     *string          `json:"notes"`
		ListID    *string          `json:"listId"`
		DueDate   Optional[string] `json:"dueDate"`
		Starred   *bool            `json:"starred"`
		Completed *bool            `json:"completed"`
		Position  *float64         `json:"position"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	if body.Title == nil && body.Notes == nil && body.ListID == nil && !body.DueDate.Set &&
		body.Starred == nil && body.Completed == nil && body.Position == nil {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "At least one field must be provided")
		return
	}

	in := store.UpdateTaskInput{
		Starred:   body.Starred,
		Completed: body.Completed,
	}
	if body.Title != nil {
		title := strings.TrimSpace(*body.Title)
		if title == "" || utf8.RuneCountInString(title) > maxTitleLen {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "title must be 1 to 500 non-whitespace characters")
			return
		}
		in.Title = &title
	}
	if body.Notes != nil {
		if utf8.RuneCountInString(*body.Notes) > maxNotesLen {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "notes exceeds maximum length")
			return
		}
		in.Notes = body.Notes
	}
	if body.ListID != nil {
		lid, err := uuid.Parse(strings.TrimSpace(*body.ListID))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "listId must be a valid UUID")
			return
		}
		in.ListID = &lid
	}
	if body.DueDate.Set {
		due, err := parseOptionalDueDate(body.DueDate.Value)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "validation_error", err.Error())
			return
		}
		in.DueDateSet = true
		in.DueDate = due
	}
	if body.Position != nil {
		if !isFinite(*body.Position) {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "position must be a finite number")
			return
		}
		in.Position = body.Position
	}

	task, err := s.store.UpdateTask(r.Context(), sa.User.ID, taskID, in)
	if err != nil {
		s.handleStoreError(w, "update task", err)
		return
	}
	if in.Title != nil || in.Notes != nil || in.ListID != nil || in.DueDateSet || in.Completed != nil {
		s.notifyGoogleSync(sa.User.ID)
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	taskID, ok := parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.SoftDeleteTask(r.Context(), sa.User.ID, taskID); err != nil {
		s.handleStoreError(w, "delete task", err)
		return
	}
	s.notifyGoogleSync(sa.User.ID)
	writeJSON(w, http.StatusOK, map[string]any{"deletedId": taskID})
}

func (s *Server) handleBulkDeleteTasks(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	ids, ok := decodeUUIDListBody(w, r)
	if !ok {
		return
	}
	deletedIDs, err := s.store.BulkSoftDeleteTasks(r.Context(), sa.User.ID, ids)
	if err != nil {
		s.handleStoreError(w, "bulk delete tasks", err)
		return
	}
	if len(deletedIDs) > 0 {
		s.notifyGoogleSync(sa.User.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deletedIds": deletedIDs})
}

func (s *Server) handleRestoreTasks(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	ids, ok := decodeUUIDListBody(w, r)
	if !ok {
		return
	}
	tasks, err := s.store.RestoreTasks(r.Context(), sa.User.ID, ids)
	if err != nil {
		s.handleStoreError(w, "restore tasks", err)
		return
	}
	if len(tasks) > 0 {
		s.notifyGoogleSync(sa.User.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleCreateSubtask(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	taskID, ok := parsePathUUID(w, r, "taskId")
	if !ok {
		return
	}

	var body struct {
		Title string `json:"title"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" || utf8.RuneCountInString(title) > maxTitleLen {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "title must be 1 to 500 non-whitespace characters")
		return
	}

	st, err := s.store.CreateSubtask(r.Context(), sa.User.ID, taskID, store.CreateSubtaskInput{Title: title})
	if err != nil {
		s.handleStoreError(w, "create subtask", err)
		return
	}
	s.notifyGoogleSync(sa.User.ID)
	writeJSON(w, http.StatusCreated, st)
}

func (s *Server) handlePatchSubtask(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	taskID, ok := parsePathUUID(w, r, "taskId")
	if !ok {
		return
	}
	subtaskID, ok := parsePathUUID(w, r, "subtaskId")
	if !ok {
		return
	}

	var body struct {
		Title     *string  `json:"title"`
		Completed *bool    `json:"completed"`
		Position  *float64 `json:"position"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if body.Title == nil && body.Completed == nil && body.Position == nil {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "At least one field must be provided")
		return
	}

	in := store.UpdateSubtaskInput{Completed: body.Completed}
	if body.Title != nil {
		title := strings.TrimSpace(*body.Title)
		if title == "" || utf8.RuneCountInString(title) > maxTitleLen {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "title must be 1 to 500 non-whitespace characters")
			return
		}
		in.Title = &title
	}
	if body.Position != nil {
		if !isFinite(*body.Position) {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "position must be a finite number")
			return
		}
		in.Position = body.Position
	}

	st, err := s.store.UpdateSubtask(r.Context(), sa.User.ID, taskID, subtaskID, in)
	if err != nil {
		s.handleStoreError(w, "update subtask", err)
		return
	}
	if in.Title != nil || in.Completed != nil {
		s.notifyGoogleSync(sa.User.ID)
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleDeleteSubtask(w http.ResponseWriter, r *http.Request) {
	sa, _ := auth.SessionFromContext(r.Context())
	taskID, ok := parsePathUUID(w, r, "taskId")
	if !ok {
		return
	}
	subtaskID, ok := parsePathUUID(w, r, "subtaskId")
	if !ok {
		return
	}
	if err := s.store.DeleteSubtask(r.Context(), sa.User.ID, taskID, subtaskID); err != nil {
		s.handleStoreError(w, "delete subtask", err)
		return
	}
	s.notifyGoogleSync(sa.User.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleStoreError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "not_found", "Resource not found")
	case errors.Is(err, store.ErrLastList):
		writeJSONError(w, http.StatusConflict, "last_list", "Cannot delete your only remaining list")
	case errors.Is(err, store.ErrInvalidList):
		writeJSONError(w, http.StatusBadRequest, "invalid_list", "Referenced list does not exist")
	default:
		s.logger.Error("store operation failed", "op", op, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "Internal server error")
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("request body is required")
		}
		return errors.New("malformed JSON payload")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func decodeUUIDListBody(w http.ResponseWriter, r *http.Request) ([]uuid.UUID, bool) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return nil, false
	}
	if len(body.IDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "ids must contain at least one UUID")
		return nil, false
	}
	if len(body.IDs) > maxBulkIDs {
		writeJSONError(w, http.StatusBadRequest, "validation_error", "ids exceeds maximum batch size")
		return nil, false
	}
	out := make([]uuid.UUID, 0, len(body.IDs))
	for _, raw := range body.IDs {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "validation_error", "all ids must be valid UUIDs")
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

func parsePathUUID(w http.ResponseWriter, r *http.Request, param string) (uuid.UUID, bool) {
	id, err := uuid.Parse(strings.TrimSpace(r.PathValue(param)))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "validation_error", param+" must be a valid UUID")
		return uuid.Nil, false
	}
	return id, true
}

func parseOptionalDueDate(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, nil
	}
	if !isoDateRe.MatchString(trimmed) {
		return nil, errors.New("dueDate must be formatted as YYYY-MM-DD")
	}
	if _, err := time.Parse("2006-01-02", trimmed); err != nil {
		return nil, errors.New("dueDate is not a valid calendar date")
	}
	return &trimmed, nil
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
