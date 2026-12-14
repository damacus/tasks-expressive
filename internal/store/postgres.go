package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore implements Store backed by PostgreSQL via pgxpool.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a PostgreSQL-backed Store.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (s *PostgresStore) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

func (s *PostgresStore) UpsertUser(ctx context.Context, in UpsertUserInput) (UserWithPreferences, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UserWithPreferences{}, fmt.Errorf("begin upsert user tx: %w", err)
	}
	defer tx.Rollback(ctx)

	newID := newUUIDv7()
	var res UserWithPreferences
	var inserted bool

	err = tx.QueryRow(ctx, `
		INSERT INTO users (id, oidc_sub, email, display_name, avatar_url)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (oidc_sub) DO UPDATE SET
			email        = CASE WHEN EXCLUDED.email <> '' THEN EXCLUDED.email ELSE users.email END,
			display_name = CASE WHEN EXCLUDED.display_name <> '' THEN EXCLUDED.display_name ELSE users.display_name END,
			avatar_url   = CASE WHEN EXCLUDED.avatar_url <> '' THEN EXCLUDED.avatar_url ELSE users.avatar_url END,
			last_login_at = now(),
			updated_at    = now()
		RETURNING id, oidc_sub, email, display_name, avatar_url, theme, mode, ambient, (xmax = 0) AS inserted
	`, newID, in.Sub, in.Email, in.Name, in.Picture).Scan(
		&res.User.ID,
		&res.User.Sub,
		&res.User.Email,
		&res.User.Name,
		&res.User.Picture,
		&res.Preferences.Theme,
		&res.Preferences.Mode,
		&res.Preferences.Ambient,
		&inserted,
	)
	if err != nil {
		return UserWithPreferences{}, fmt.Errorf("upsert user: %w", err)
	}

	if inserted {
		for i, spec := range StarterLists {
			pos := PositionStep * float64(i+1)
			if _, err := tx.Exec(ctx, `
				INSERT INTO task_lists (id, user_id, name, color, position)
				VALUES ($1, $2, $3, $4, $5)
			`, newUUIDv7(), res.User.ID, spec.Name, spec.Color, pos); err != nil {
				return UserWithPreferences{}, fmt.Errorf("seed starter list %q: %w", spec.Name, err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return UserWithPreferences{}, fmt.Errorf("commit upsert user tx: %w", err)
	}
	return res, nil
}

func (s *PostgresStore) UpdatePreferences(ctx context.Context, userID uuid.UUID, in UpdatePreferencesInput) (Preferences, error) {
	var sets []string
	var args []any
	argIdx := 1

	if in.Theme != nil {
		sets = append(sets, fmt.Sprintf("theme = $%d", argIdx))
		args = append(args, *in.Theme)
		argIdx++
	}
	if in.Mode != nil {
		sets = append(sets, fmt.Sprintf("mode = $%d", argIdx))
		args = append(args, *in.Mode)
		argIdx++
	}
	if in.Ambient != nil {
		sets = append(sets, fmt.Sprintf("ambient = $%d", argIdx))
		args = append(args, *in.Ambient)
		argIdx++
	}
	sets = append(sets, "updated_at = now()")
	args = append(args, userID)

	query := fmt.Sprintf(`
		UPDATE users
		SET %s
		WHERE id = $%d
		RETURNING theme, mode, ambient
	`, strings.Join(sets, ", "), argIdx)

	var prefs Preferences
	if err := s.pool.QueryRow(ctx, query, args...).Scan(&prefs.Theme, &prefs.Mode, &prefs.Ambient); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Preferences{}, ErrNotFound
		}
		return Preferences{}, fmt.Errorf("update preferences: %w", err)
	}
	return prefs, nil
}

func (s *PostgresStore) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, oidc_sub, expires_at, created_at, last_seen_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, sess.TokenHash, sess.UserID, sess.OIDCSub, sess.ExpiresAt, sess.CreatedAt, sess.LastSeenAt)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetSessionAuth(ctx context.Context, tokenHash []byte) (*SessionAuth, error) {
	var out SessionAuth
	err := s.pool.QueryRow(ctx, `
		SELECT
			s.token_hash, s.user_id, s.oidc_sub, s.expires_at, s.created_at, s.last_seen_at,
			u.id, u.oidc_sub, u.email, u.display_name, u.avatar_url,
			u.theme, u.mode, u.ambient
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > now()
	`, tokenHash).Scan(
		&out.Session.TokenHash, &out.Session.UserID, &out.Session.OIDCSub,
		&out.Session.ExpiresAt, &out.Session.CreatedAt, &out.Session.LastSeenAt,
		&out.User.ID, &out.User.Sub, &out.User.Email, &out.User.Name, &out.User.Picture,
		&out.Preferences.Theme, &out.Preferences.Mode, &out.Preferences.Ambient,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get session auth: %w", err)
	}
	return &out, nil
}

func (s *PostgresStore) RenewSession(ctx context.Context, tokenHash []byte, newExpiresAt, lastSeenAt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE sessions
		SET expires_at = $2, last_seen_at = $3
		WHERE token_hash = $1
	`, tokenHash, newExpiresAt, lastSeenAt)
	if err != nil {
		return fmt.Errorf("renew session: %w", err)
	}
	return nil
}

func (s *PostgresStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetWorkspace(ctx context.Context, userID uuid.UUID) (Workspace, error) {
	lists, err := s.GetLists(ctx, userID)
	if err != nil {
		return Workspace{}, err
	}
	tasks, err := s.GetTasks(ctx, userID, TaskFilter{})
	if err != nil {
		return Workspace{}, err
	}
	return Workspace{Lists: lists, Tasks: tasks}, nil
}

func (s *PostgresStore) GetLists(ctx context.Context, userID uuid.UUID) ([]TaskList, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, color, position, created_at
		FROM task_lists
		WHERE user_id = $1
		ORDER BY position ASC, created_at ASC, id ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query task_lists: %w", err)
	}
	defer rows.Close()

	lists := make([]TaskList, 0)
	for rows.Next() {
		var l TaskList
		if err := rows.Scan(&l.ID, &l.Name, &l.Color, &l.Position, &l.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan task_list: %w", err)
		}
		lists = append(lists, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate task_lists: %w", err)
	}
	return lists, nil
}

func (s *PostgresStore) CreateList(ctx context.Context, userID uuid.UUID, in CreateListInput) (TaskList, error) {
	var l TaskList
	err := s.pool.QueryRow(ctx, `
		INSERT INTO task_lists (id, user_id, name, color, position, dirty)
		VALUES (
			$1, $2, $3, $4,
			(SELECT COALESCE(MAX(position), 0.0) + $5 FROM task_lists WHERE user_id = $2),
			TRUE
		)
		RETURNING id, name, color, position, created_at
	`, newUUIDv7(), userID, in.Name, in.Color, PositionStep).Scan(
		&l.ID, &l.Name, &l.Color, &l.Position, &l.CreatedAt,
	)
	if err != nil {
		return TaskList{}, fmt.Errorf("create list: %w", err)
	}
	return l, nil
}

func (s *PostgresStore) UpdateList(ctx context.Context, userID, listID uuid.UUID, in UpdateListInput) (TaskList, error) {
	var sets []string
	var args []any
	argIdx := 1

	if in.Name != nil {
		sets = append(sets, fmt.Sprintf("name = $%d", argIdx))
		args = append(args, *in.Name)
		argIdx++
		sets = append(sets, "dirty = TRUE")
	}
	if in.Color != nil {
		sets = append(sets, fmt.Sprintf("color = $%d", argIdx))
		args = append(args, *in.Color)
		argIdx++
	}
	if in.Position != nil {
		sets = append(sets, fmt.Sprintf("position = $%d", argIdx))
		args = append(args, *in.Position)
		argIdx++
	}
	sets = append(sets, "updated_at = now()")
	args = append(args, listID, userID)

	query := fmt.Sprintf(`
		UPDATE task_lists
		SET %s
		WHERE id = $%d AND user_id = $%d
		RETURNING id, name, color, position, created_at
	`, strings.Join(sets, ", "), argIdx, argIdx+1)

	var l TaskList
	if err := s.pool.QueryRow(ctx, query, args...).Scan(&l.ID, &l.Name, &l.Color, &l.Position, &l.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TaskList{}, ErrNotFound
		}
		return TaskList{}, fmt.Errorf("update list: %w", err)
	}
	return l, nil
}

func (s *PostgresStore) DeleteList(ctx context.Context, userID, listID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete list tx: %w", err)
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `SELECT id, google_id FROM task_lists WHERE user_id = $1 FOR UPDATE`, userID)
	if err != nil {
		return fmt.Errorf("lock user lists: %w", err)
	}

	var count int
	var found bool
	var targetGoogleID *string
	for rows.Next() {
		var id uuid.UUID
		var gid *string
		if err := rows.Scan(&id, &gid); err != nil {
			rows.Close()
			return fmt.Errorf("scan list id: %w", err)
		}
		count++
		if id == listID {
			found = true
			targetGoogleID = gid
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate list ids: %w", err)
	}
	if !found {
		return ErrNotFound
	}
	if count <= 1 {
		return ErrLastList
	}

	if targetGoogleID != nil && *targetGoogleID != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO google_sync_tombstones (id, user_id, entity_type, google_list_id, google_task_id)
			VALUES ($1, $2, 'list', $3, '')
		`, newUUIDv7(), userID, *targetGoogleID); err != nil {
			return fmt.Errorf("insert list tombstone: %w", err)
		}
	}

	// Record tombstones for any tasks in this list that originated from another synced Google list.
	taskRows, err := tx.Query(ctx, `
		SELECT google_list_id, google_id
		FROM tasks
		WHERE user_id = $1
		  AND list_id = $2
		  AND google_id IS NOT NULL
		  AND google_list_id IS NOT NULL
		  AND ($3::TEXT IS NULL OR google_list_id <> $3)
	`, userID, listID, targetGoogleID)
	if err != nil {
		return fmt.Errorf("query cross-list task tombstones: %w", err)
	}
	type taskRef struct {
		listID string
		taskID string
	}
	var extraTasks []taskRef
	for taskRows.Next() {
		var r taskRef
		if err := taskRows.Scan(&r.listID, &r.taskID); err != nil {
			taskRows.Close()
			return fmt.Errorf("scan cross-list task ref: %w", err)
		}
		extraTasks = append(extraTasks, r)
	}
	taskRows.Close()
	if err := taskRows.Err(); err != nil {
		return fmt.Errorf("iterate cross-list task refs: %w", err)
	}
	for _, r := range extraTasks {
		if _, err := tx.Exec(ctx, `
			INSERT INTO google_sync_tombstones (id, user_id, entity_type, google_list_id, google_task_id)
			VALUES ($1, $2, 'task', $3, $4)
		`, newUUIDv7(), userID, r.listID, r.taskID); err != nil {
			return fmt.Errorf("insert moved task tombstone: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM task_lists WHERE id = $1 AND user_id = $2`, listID, userID); err != nil {
		return fmt.Errorf("delete list: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete list tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetTasks(ctx context.Context, userID uuid.UUID, filter TaskFilter) ([]Task, error) {
	where := []string{"user_id = $1", "deleted_at IS NULL"}
	args := []any{userID}
	argIdx := 2

	if filter.ListID != nil {
		where = append(where, fmt.Sprintf("list_id = $%d", argIdx))
		args = append(args, *filter.ListID)
		argIdx++
	}
	if filter.Completed != nil {
		where = append(where, fmt.Sprintf("completed = $%d", argIdx))
		args = append(args, *filter.Completed)
		argIdx++
	}
	if filter.Starred != nil {
		where = append(where, fmt.Sprintf("starred = $%d", argIdx))
		args = append(args, *filter.Starred)
		argIdx++
	}

	query := fmt.Sprintf(`
		SELECT id, list_id, title, notes, due_date, starred, completed, position, created_at, updated_at
		FROM tasks
		WHERE %s
		ORDER BY position ASC, created_at DESC, id DESC
	`, strings.Join(where, " AND "))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query tasks: %w", err)
	}
	defer rows.Close()

	tasks, err := scanTasks(rows)
	if err != nil {
		return nil, err
	}
	if err := s.attachSubtasks(ctx, s.pool, userID, tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

func (s *PostgresStore) CreateTask(ctx context.Context, userID uuid.UUID, in CreateTaskInput) (Task, error) {
	var t Task
	var due pgtype.Date

	err := s.pool.QueryRow(ctx, `
		INSERT INTO tasks (id, user_id, list_id, title, notes, due_date, starred, position, dirty)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			(SELECT COALESCE(MIN(position), $8) - $8 FROM tasks WHERE user_id = $2 AND deleted_at IS NULL),
			TRUE
		)
		RETURNING id, list_id, title, notes, due_date, starred, completed, position, created_at, updated_at
	`, newUUIDv7(), userID, in.ListID, in.Title, in.Notes, in.DueDate, in.Starred, PositionStep).Scan(
		&t.ID, &t.ListID, &t.Title, &t.Notes, &due, &t.Starred, &t.Completed, &t.Position, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		if isForeignKeyViolation(err) {
			return Task{}, ErrInvalidList
		}
		return Task{}, fmt.Errorf("create task: %w", err)
	}
	t.DueDate = pgDateToStringPtr(due)
	t.Subtasks = make([]Subtask, 0)
	return t, nil
}

func (s *PostgresStore) UpdateTask(ctx context.Context, userID, taskID uuid.UUID, in UpdateTaskInput) (Task, error) {
	var sets []string
	var args []any
	argIdx := 1

	syncedFieldChanged := false
	if in.Title != nil {
		sets = append(sets, fmt.Sprintf("title = $%d", argIdx))
		args = append(args, *in.Title)
		argIdx++
		syncedFieldChanged = true
	}
	if in.Notes != nil {
		sets = append(sets, fmt.Sprintf("notes = $%d", argIdx))
		args = append(args, *in.Notes)
		argIdx++
		syncedFieldChanged = true
	}
	if in.ListID != nil {
		sets = append(sets, fmt.Sprintf("list_id = $%d", argIdx))
		args = append(args, *in.ListID)
		argIdx++
		syncedFieldChanged = true
	}
	if in.DueDateSet {
		sets = append(sets, fmt.Sprintf("due_date = $%d", argIdx))
		args = append(args, in.DueDate)
		argIdx++
		syncedFieldChanged = true
	}
	if in.Starred != nil {
		sets = append(sets, fmt.Sprintf("starred = $%d", argIdx))
		args = append(args, *in.Starred)
		argIdx++
	}
	if in.Completed != nil {
		sets = append(sets, fmt.Sprintf("completed = $%d", argIdx))
		args = append(args, *in.Completed)
		argIdx++
		if *in.Completed {
			sets = append(sets, "completed_at = COALESCE(completed_at, now())")
		} else {
			sets = append(sets, "completed_at = NULL")
		}
		syncedFieldChanged = true
	}
	if in.Position != nil {
		sets = append(sets, fmt.Sprintf("position = $%d", argIdx))
		args = append(args, *in.Position)
		argIdx++
	}

	if syncedFieldChanged {
		sets = append(sets, "dirty = TRUE")
	}
	sets = append(sets, "updated_at = now()")
	args = append(args, taskID, userID)

	query := fmt.Sprintf(`
		UPDATE tasks
		SET %s
		WHERE id = $%d AND user_id = $%d AND deleted_at IS NULL
		RETURNING id, list_id, title, notes, due_date, starred, completed, position, created_at, updated_at
	`, strings.Join(sets, ", "), argIdx, argIdx+1)

	var t Task
	var due pgtype.Date
	err := s.pool.QueryRow(ctx, query, args...).Scan(
		&t.ID, &t.ListID, &t.Title, &t.Notes, &due, &t.Starred, &t.Completed, &t.Position, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Task{}, ErrNotFound
		}
		if isForeignKeyViolation(err) {
			return Task{}, ErrInvalidList
		}
		return Task{}, fmt.Errorf("update task: %w", err)
	}
	t.DueDate = pgDateToStringPtr(due)
	tasks := []Task{t}
	if err := s.attachSubtasks(ctx, s.pool, userID, tasks); err != nil {
		return Task{}, err
	}
	return tasks[0], nil
}

func (s *PostgresStore) SoftDeleteTask(ctx context.Context, userID, taskID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE tasks
		SET deleted_at = now(), updated_at = now(), dirty = TRUE
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL
	`, taskID, userID)
	if err != nil {
		return fmt.Errorf("soft delete task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) BulkSoftDeleteTasks(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return make([]uuid.UUID, 0), nil
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE tasks
		SET deleted_at = now(), updated_at = now(), dirty = TRUE
		WHERE user_id = $1 AND id = ANY($2) AND deleted_at IS NULL
		RETURNING id
	`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("bulk soft delete tasks: %w", err)
	}
	defer rows.Close()

	deleted := make([]uuid.UUID, 0)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan deleted task id: %w", err)
		}
		deleted = append(deleted, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted task ids: %w", err)
	}
	return deleted, nil
}

func (s *PostgresStore) RestoreTasks(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]Task, error) {
	if len(ids) == 0 {
		return make([]Task, 0), nil
	}
	rows, err := s.pool.Query(ctx, `
		WITH restored AS (
			UPDATE tasks
			SET deleted_at = NULL, updated_at = now(), dirty = TRUE
			WHERE user_id = $1 AND id = ANY($2) AND deleted_at IS NOT NULL
			RETURNING id, list_id, title, notes, due_date, starred, completed, position, created_at, updated_at
		)
		SELECT id, list_id, title, notes, due_date, starred, completed, position, created_at, updated_at
		FROM restored
		ORDER BY position ASC, created_at DESC, id DESC
	`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("restore tasks: %w", err)
	}
	defer rows.Close()

	tasks, err := scanTasks(rows)
	if err != nil {
		return nil, err
	}
	if err := s.attachSubtasks(ctx, s.pool, userID, tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

func (s *PostgresStore) CreateSubtask(ctx context.Context, userID, taskID uuid.UUID, in CreateSubtaskInput) (Subtask, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Subtask{}, fmt.Errorf("begin create subtask tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM tasks WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL)
	`, taskID, userID).Scan(&exists); err != nil {
		return Subtask{}, fmt.Errorf("verify parent task: %w", err)
	}
	if !exists {
		return Subtask{}, ErrNotFound
	}

	var st Subtask
	err = tx.QueryRow(ctx, `
		INSERT INTO subtasks (id, task_id, user_id, title, position, dirty)
		VALUES (
			$1, $2, $3, $4,
			(SELECT COALESCE(MAX(position), 0.0) + $5 FROM subtasks WHERE task_id = $2 AND user_id = $3),
			TRUE
		)
		RETURNING id, task_id, title, completed, position
	`, newUUIDv7(), taskID, userID, in.Title, PositionStep).Scan(
		&st.ID, &st.TaskID, &st.Title, &st.Completed, &st.Position,
	)
	if err != nil {
		return Subtask{}, fmt.Errorf("create subtask: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Subtask{}, fmt.Errorf("commit create subtask tx: %w", err)
	}
	return st, nil
}

func (s *PostgresStore) UpdateSubtask(ctx context.Context, userID, taskID, subtaskID uuid.UUID, in UpdateSubtaskInput) (Subtask, error) {
	var sets []string
	var args []any
	argIdx := 1

	syncedFieldChanged := false
	if in.Title != nil {
		sets = append(sets, fmt.Sprintf("title = $%d", argIdx))
		args = append(args, *in.Title)
		argIdx++
		syncedFieldChanged = true
	}
	if in.Completed != nil {
		sets = append(sets, fmt.Sprintf("completed = $%d", argIdx))
		args = append(args, *in.Completed)
		argIdx++
		syncedFieldChanged = true
	}
	if in.Position != nil {
		sets = append(sets, fmt.Sprintf("position = $%d", argIdx))
		args = append(args, *in.Position)
		argIdx++
	}
	if syncedFieldChanged {
		sets = append(sets, "dirty = TRUE")
	}
	sets = append(sets, "updated_at = now()")
	args = append(args, subtaskID, taskID, userID)

	query := fmt.Sprintf(`
		UPDATE subtasks st
		SET %s
		FROM tasks t
		WHERE st.id = $%d
		  AND st.task_id = $%d
		  AND st.user_id = $%d
		  AND t.id = st.task_id
		  AND t.user_id = st.user_id
		  AND t.deleted_at IS NULL
		RETURNING st.id, st.task_id, st.title, st.completed, st.position
	`, strings.Join(sets, ", "), argIdx, argIdx+1, argIdx+2)

	var st Subtask
	if err := s.pool.QueryRow(ctx, query, args...).Scan(&st.ID, &st.TaskID, &st.Title, &st.Completed, &st.Position); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Subtask{}, ErrNotFound
		}
		return Subtask{}, fmt.Errorf("update subtask: %w", err)
	}
	return st, nil
}

func (s *PostgresStore) DeleteSubtask(ctx context.Context, userID, taskID, subtaskID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete subtask tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var googleID *string
	var googleListID *string
	err = tx.QueryRow(ctx, `
		SELECT st.google_id, COALESCE(st.google_list_id, t.google_list_id, l.google_id)
		FROM subtasks st
		JOIN tasks t ON t.id = st.task_id AND t.user_id = st.user_id
		JOIN task_lists l ON l.id = t.list_id AND l.user_id = t.user_id
		WHERE st.id = $1
		  AND st.task_id = $2
		  AND st.user_id = $3
		  AND t.deleted_at IS NULL
		FOR UPDATE OF st
	`, subtaskID, taskID, userID).Scan(&googleID, &googleListID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("lookup subtask for delete: %w", err)
	}

	if googleID != nil && *googleID != "" && googleListID != nil && *googleListID != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO google_sync_tombstones (id, user_id, entity_type, google_list_id, google_task_id)
			VALUES ($1, $2, 'subtask', $3, $4)
		`, newUUIDv7(), userID, *googleListID, *googleID); err != nil {
			return fmt.Errorf("insert subtask tombstone: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM subtasks
		WHERE id = $1 AND task_id = $2 AND user_id = $3
	`, subtaskID, taskID, userID); err != nil {
		return fmt.Errorf("delete subtask: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete subtask tx: %w", err)
	}
	return nil
}

type subtaskQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (s *PostgresStore) attachSubtasks(ctx context.Context, q subtaskQuerier, userID uuid.UUID, tasks []Task) error {
	if len(tasks) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(tasks))
	indexByID := make(map[uuid.UUID]int, len(tasks))
	for i := range tasks {
		tasks[i].Subtasks = make([]Subtask, 0)
		ids[i] = tasks[i].ID
		indexByID[tasks[i].ID] = i
	}

	rows, err := q.Query(ctx, `
		SELECT id, task_id, title, completed, position
		FROM subtasks
		WHERE user_id = $1 AND task_id = ANY($2)
		ORDER BY position ASC, created_at ASC, id ASC
	`, userID, ids)
	if err != nil {
		return fmt.Errorf("query subtasks: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var st Subtask
		if err := rows.Scan(&st.ID, &st.TaskID, &st.Title, &st.Completed, &st.Position); err != nil {
			return fmt.Errorf("scan subtask: %w", err)
		}
		if idx, ok := indexByID[st.TaskID]; ok {
			tasks[idx].Subtasks = append(tasks[idx].Subtasks, st)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate subtasks: %w", err)
	}
	return nil
}

func scanTasks(rows pgx.Rows) ([]Task, error) {
	tasks := make([]Task, 0)
	for rows.Next() {
		var t Task
		var due pgtype.Date
		if err := rows.Scan(
			&t.ID, &t.ListID, &t.Title, &t.Notes, &due,
			&t.Starred, &t.Completed, &t.Position, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan task: %w", err)
		}
		t.DueDate = pgDateToStringPtr(due)
		t.Subtasks = make([]Subtask, 0)
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tasks: %w", err)
	}
	return tasks, nil
}

func pgDateToStringPtr(d pgtype.Date) *string {
	if !d.Valid {
		return nil
	}
	s := d.Time.Format("2006-01-02")
	return &s
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
