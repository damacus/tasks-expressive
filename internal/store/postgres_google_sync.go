package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func (s *PostgresStore) GetGoogleConnection(ctx context.Context, userID uuid.UUID) (*GoogleConnection, error) {
	var c GoogleConnection
	err := s.pool.QueryRow(ctx, `
		SELECT user_id, google_email, access_token_enc, refresh_token_enc, token_expiry,
		       status, last_synced_at, last_error, created_at, updated_at
		FROM google_connections
		WHERE user_id = $1
	`, userID).Scan(
		&c.UserID, &c.GoogleEmail, &c.AccessTokenEnc, &c.RefreshTokenEnc, &c.TokenExpiry,
		&c.Status, &c.LastSyncedAt, &c.LastError, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get google connection: %w", err)
	}
	return &c, nil
}

func nonNilBytes(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

func (s *PostgresStore) UpsertGoogleConnection(ctx context.Context, in UpsertGoogleConnectionInput) (GoogleConnection, error) {
	status := in.Status
	if status == "" {
		status = "connected"
	}
	accessEnc := nonNilBytes(in.AccessTokenEnc)
	refreshEnc := nonNilBytes(in.RefreshTokenEnc)
	var c GoogleConnection
	err := s.pool.QueryRow(ctx, `
		INSERT INTO google_connections (
			user_id, google_email, access_token_enc, refresh_token_enc, token_expiry, status, last_error
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (user_id) DO UPDATE SET
			google_email      = EXCLUDED.google_email,
			access_token_enc  = EXCLUDED.access_token_enc,
			refresh_token_enc = CASE WHEN octet_length(EXCLUDED.refresh_token_enc) > 0 THEN EXCLUDED.refresh_token_enc ELSE google_connections.refresh_token_enc END,
			token_expiry      = EXCLUDED.token_expiry,
			status            = EXCLUDED.status,
			last_error        = EXCLUDED.last_error,
			updated_at        = now()
		RETURNING user_id, google_email, access_token_enc, refresh_token_enc, token_expiry,
		          status, last_synced_at, last_error, created_at, updated_at
	`, in.UserID, in.GoogleEmail, accessEnc, refreshEnc, in.TokenExpiry, status, in.LastError).Scan(
		&c.UserID, &c.GoogleEmail, &c.AccessTokenEnc, &c.RefreshTokenEnc, &c.TokenExpiry,
		&c.Status, &c.LastSyncedAt, &c.LastError, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return GoogleConnection{}, fmt.Errorf("upsert google connection: %w", err)
	}
	return c, nil
}

func (s *PostgresStore) UpdateGoogleTokens(ctx context.Context, userID uuid.UUID, in UpdateGoogleTokensInput) error {
	accessEnc := nonNilBytes(in.AccessTokenEnc)
	refreshEnc := nonNilBytes(in.RefreshTokenEnc)
	ct, err := s.pool.Exec(ctx, `
		UPDATE google_connections
		SET access_token_enc  = $2,
		    refresh_token_enc = CASE WHEN octet_length($3) > 0 THEN $3 ELSE refresh_token_enc END,
		    token_expiry      = $4,
		    updated_at        = now()
		WHERE user_id = $1
	`, userID, accessEnc, refreshEnc, in.TokenExpiry)
	if err != nil {
		return fmt.Errorf("update google tokens: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) UpdateGoogleStatus(ctx context.Context, userID uuid.UUID, in UpdateGoogleStatusInput) error {
	sets := []string{"last_error = $2", "updated_at = now()"}
	args := []any{userID, in.LastError}
	argIdx := 3

	if in.Status != "" {
		sets = append(sets, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, in.Status)
		argIdx++
	}
	if in.LastSyncedAt != nil {
		sets = append(sets, fmt.Sprintf("last_synced_at = $%d", argIdx))
		args = append(args, *in.LastSyncedAt)
		argIdx++
	}

	query := fmt.Sprintf(`UPDATE google_connections SET %s WHERE user_id = $1`, strings.Join(sets, ", "))
	ct, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update google status: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) DeleteGoogleConnection(ctx context.Context, userID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete google connection tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `DELETE FROM google_connections WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("delete google connection: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM google_sync_tombstones WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("delete google sync tombstones: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete google connection tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) ListActiveGoogleConnections(ctx context.Context) ([]GoogleConnection, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT user_id, google_email, access_token_enc, refresh_token_enc, token_expiry,
		       status, last_synced_at, last_error, created_at, updated_at
		FROM google_connections
		WHERE status <> 'error'
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list active google connections: %w", err)
	}
	defer rows.Close()

	out := make([]GoogleConnection, 0)
	for rows.Next() {
		var c GoogleConnection
		if err := rows.Scan(
			&c.UserID, &c.GoogleEmail, &c.AccessTokenEnc, &c.RefreshTokenEnc, &c.TokenExpiry,
			&c.Status, &c.LastSyncedAt, &c.LastError, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan google connection: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate google connections: %w", err)
	}
	return out, nil
}

func (s *PostgresStore) GetSyncLists(ctx context.Context, userID uuid.UUID) ([]SyncTaskList, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, color, position, created_at, updated_at,
		       google_id, google_etag, google_updated_at, dirty
		FROM task_lists
		WHERE user_id = $1
		ORDER BY position ASC, created_at ASC, id ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query sync lists: %w", err)
	}
	defer rows.Close()

	out := make([]SyncTaskList, 0)
	for rows.Next() {
		var l SyncTaskList
		if err := rows.Scan(
			&l.ID, &l.Name, &l.Color, &l.Position, &l.CreatedAt, &l.UpdatedAt,
			&l.GoogleID, &l.GoogleETag, &l.GoogleUpdatedAt, &l.Dirty,
		); err != nil {
			return nil, fmt.Errorf("scan sync list: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync lists: %w", err)
	}
	return out, nil
}

func (s *PostgresStore) GetSyncTasks(ctx context.Context, userID uuid.UUID) ([]SyncTask, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, list_id, title, notes, due_date, starred, completed, completed_at,
		       position, deleted_at, created_at, updated_at,
		       google_id, google_list_id, google_etag, google_updated_at, dirty
		FROM tasks
		WHERE user_id = $1
		  AND (deleted_at IS NULL OR dirty = TRUE OR google_id IS NOT NULL)
		ORDER BY position ASC, created_at DESC, id DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query sync tasks: %w", err)
	}
	defer rows.Close()

	tasks := make([]SyncTask, 0)
	indexByID := make(map[uuid.UUID]int)
	ids := make([]uuid.UUID, 0)

	for rows.Next() {
		var t SyncTask
		var due pgtype.Date
		if err := rows.Scan(
			&t.ID, &t.ListID, &t.Title, &t.Notes, &due, &t.Starred, &t.Completed, &t.CompletedAt,
			&t.Position, &t.DeletedAt, &t.CreatedAt, &t.UpdatedAt,
			&t.GoogleID, &t.GoogleListID, &t.GoogleETag, &t.GoogleUpdatedAt, &t.Dirty,
		); err != nil {
			return nil, fmt.Errorf("scan sync task: %w", err)
		}
		t.DueDate = pgDateToStringPtr(due)
		t.Subtasks = make([]Subtask, 0)
		t.SyncSubtasks = make([]SyncSubtask, 0)
		indexByID[t.ID] = len(tasks)
		ids = append(ids, t.ID)
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync tasks: %w", err)
	}
	if len(ids) == 0 {
		return tasks, nil
	}

	subRows, err := s.pool.Query(ctx, `
		SELECT id, task_id, title, completed, position, created_at, updated_at,
		       google_id, google_list_id, google_etag, google_updated_at, dirty
		FROM subtasks
		WHERE user_id = $1 AND task_id = ANY($2)
		ORDER BY position ASC, created_at ASC, id ASC
	`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("query sync subtasks: %w", err)
	}
	defer subRows.Close()

	for subRows.Next() {
		var st SyncSubtask
		if err := subRows.Scan(
			&st.ID, &st.TaskID, &st.Title, &st.Completed, &st.Position, &st.CreatedAt, &st.UpdatedAt,
			&st.GoogleID, &st.GoogleListID, &st.GoogleETag, &st.GoogleUpdatedAt, &st.Dirty,
		); err != nil {
			return nil, fmt.Errorf("scan sync subtask: %w", err)
		}
		if idx, ok := indexByID[st.TaskID]; ok {
			tasks[idx].Subtasks = append(tasks[idx].Subtasks, st.Subtask)
			tasks[idx].SyncSubtasks = append(tasks[idx].SyncSubtasks, st)
		}
	}
	if err := subRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync subtasks: %w", err)
	}
	return tasks, nil
}

func (s *PostgresStore) GetGoogleSyncTombstones(ctx context.Context, userID uuid.UUID) ([]GoogleSyncTombstone, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, entity_type, google_list_id, google_task_id, created_at
		FROM google_sync_tombstones
		WHERE user_id = $1
		ORDER BY created_at ASC, id ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query google sync tombstones: %w", err)
	}
	defer rows.Close()

	out := make([]GoogleSyncTombstone, 0)
	for rows.Next() {
		var t GoogleSyncTombstone
		if err := rows.Scan(&t.ID, &t.UserID, &t.EntityType, &t.GoogleListID, &t.GoogleTaskID, &t.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan google sync tombstone: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate google sync tombstones: %w", err)
	}
	return out, nil
}

func (s *PostgresStore) DeleteGoogleSyncTombstone(ctx context.Context, userID, tombstoneID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM google_sync_tombstones
		WHERE id = $1 AND user_id = $2
	`, tombstoneID, userID)
	if err != nil {
		return fmt.Errorf("delete google sync tombstone: %w", err)
	}
	return nil
}

func (s *PostgresStore) SyncCreateList(ctx context.Context, userID uuid.UUID, in SyncCreateListInput) (SyncTaskList, error) {
	updatedAt := time.Now().UTC()
	if in.GoogleUpdatedAt != nil {
		updatedAt = *in.GoogleUpdatedAt
	}
	var l SyncTaskList
	err := s.pool.QueryRow(ctx, `
		INSERT INTO task_lists (
			id, user_id, name, color, position, updated_at,
			google_id, google_etag, google_updated_at, dirty
		)
		VALUES (
			$1, $2, $3, $4,
			(SELECT COALESCE(MAX(position), 0.0) + $5 FROM task_lists WHERE user_id = $2),
			$6, $7, $8, $9, FALSE
		)
		RETURNING id, name, color, position, created_at, updated_at,
		          google_id, google_etag, google_updated_at, dirty
	`, newUUIDv7(), userID, in.Name, in.Color, PositionStep, updatedAt, in.GoogleID, in.GoogleETag, in.GoogleUpdatedAt).Scan(
		&l.ID, &l.Name, &l.Color, &l.Position, &l.CreatedAt, &l.UpdatedAt,
		&l.GoogleID, &l.GoogleETag, &l.GoogleUpdatedAt, &l.Dirty,
	)
	if err != nil {
		return SyncTaskList{}, fmt.Errorf("sync create list: %w", err)
	}
	return l, nil
}

func (s *PostgresStore) SyncUpdateList(ctx context.Context, userID, listID uuid.UUID, in SyncUpdateListInput) (SyncTaskList, error) {
	var sets []string
	var args []any
	argIdx := 1

	if in.Name != nil {
		sets = append(sets, fmt.Sprintf("name = $%d", argIdx))
		args = append(args, *in.Name)
		argIdx++
	}
	if in.ClearGoogleID {
		sets = append(sets, "google_id = NULL", "google_etag = ''", "google_updated_at = NULL")
	} else if in.GoogleID != nil {
		sets = append(sets, fmt.Sprintf("google_id = $%d", argIdx))
		args = append(args, *in.GoogleID)
		argIdx++
	}
	if in.GoogleETag != nil {
		sets = append(sets, fmt.Sprintf("google_etag = $%d", argIdx))
		args = append(args, *in.GoogleETag)
		argIdx++
	}
	if in.GoogleUpdatedAt != nil {
		sets = append(sets, fmt.Sprintf("google_updated_at = $%d", argIdx))
		args = append(args, *in.GoogleUpdatedAt)
		argIdx++
	}
	if in.Dirty != nil {
		if !*in.Dirty && in.ExpectedUpdatedAt != nil {
			sets = append(sets, fmt.Sprintf("dirty = CASE WHEN updated_at = $%d THEN FALSE ELSE dirty END", argIdx))
			args = append(args, *in.ExpectedUpdatedAt)
			argIdx++
		} else {
			sets = append(sets, fmt.Sprintf("dirty = $%d", argIdx))
			args = append(args, *in.Dirty)
			argIdx++
		}
	}
	if in.UpdatedAt != nil {
		sets = append(sets, fmt.Sprintf("updated_at = $%d", argIdx))
		args = append(args, *in.UpdatedAt)
		argIdx++
	}
	if len(sets) == 0 {
		sets = append(sets, "dirty = dirty")
	}
	args = append(args, listID, userID)

	query := fmt.Sprintf(`
		UPDATE task_lists
		SET %s
		WHERE id = $%d AND user_id = $%d
		RETURNING id, name, color, position, created_at, updated_at,
		          google_id, google_etag, google_updated_at, dirty
	`, strings.Join(sets, ", "), argIdx, argIdx+1)

	var l SyncTaskList
	if err := s.pool.QueryRow(ctx, query, args...).Scan(
		&l.ID, &l.Name, &l.Color, &l.Position, &l.CreatedAt, &l.UpdatedAt,
		&l.GoogleID, &l.GoogleETag, &l.GoogleUpdatedAt, &l.Dirty,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SyncTaskList{}, ErrNotFound
		}
		return SyncTaskList{}, fmt.Errorf("sync update list: %w", err)
	}
	return l, nil
}

func (s *PostgresStore) SyncDeleteList(ctx context.Context, userID, listID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin sync delete list tx: %w", err)
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `SELECT id FROM task_lists WHERE user_id = $1 FOR UPDATE`, userID)
	if err != nil {
		return fmt.Errorf("lock user lists for sync delete: %w", err)
	}
	var count int
	var found bool
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan list id: %w", err)
		}
		count++
		if id == listID {
			found = true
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

	if _, err := tx.Exec(ctx, `DELETE FROM task_lists WHERE id = $1 AND user_id = $2`, listID, userID); err != nil {
		return fmt.Errorf("sync delete list: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit sync delete list tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) SyncCreateTask(ctx context.Context, userID uuid.UUID, in SyncCreateTaskInput) (SyncTask, error) {
	updatedAt := time.Now().UTC()
	if in.GoogleUpdatedAt != nil {
		updatedAt = *in.GoogleUpdatedAt
	}
	var t SyncTask
	var due pgtype.Date
	err := s.pool.QueryRow(ctx, `
		INSERT INTO tasks (
			id, user_id, list_id, title, notes, due_date, starred, completed, completed_at,
			position, updated_at, google_id, google_list_id, google_etag, google_updated_at, dirty
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, FALSE, $7, $8,
			(SELECT COALESCE(MIN(position), $9) - $9 FROM tasks WHERE user_id = $2 AND deleted_at IS NULL),
			$10, $11, $12, $13, $14, FALSE
		)
		RETURNING id, list_id, title, notes, due_date, starred, completed, completed_at,
		          position, deleted_at, created_at, updated_at,
		          google_id, google_list_id, google_etag, google_updated_at, dirty
	`, newUUIDv7(), userID, in.ListID, in.Title, in.Notes, in.DueDate, in.Completed, in.CompletedAt,
		PositionStep, updatedAt, in.GoogleID, in.GoogleListID, in.GoogleETag, in.GoogleUpdatedAt).Scan(
		&t.ID, &t.ListID, &t.Title, &t.Notes, &due, &t.Starred, &t.Completed, &t.CompletedAt,
		&t.Position, &t.DeletedAt, &t.CreatedAt, &t.UpdatedAt,
		&t.GoogleID, &t.GoogleListID, &t.GoogleETag, &t.GoogleUpdatedAt, &t.Dirty,
	)
	if err != nil {
		if isForeignKeyViolation(err) {
			return SyncTask{}, ErrInvalidList
		}
		return SyncTask{}, fmt.Errorf("sync create task: %w", err)
	}
	t.DueDate = pgDateToStringPtr(due)
	t.Subtasks = make([]Subtask, 0)
	t.SyncSubtasks = make([]SyncSubtask, 0)
	return t, nil
}

func (s *PostgresStore) SyncUpdateTask(ctx context.Context, userID, taskID uuid.UUID, in SyncUpdateTaskInput) (SyncTask, error) {
	var sets []string
	var args []any
	argIdx := 1

	if in.ListID != nil {
		sets = append(sets, fmt.Sprintf("list_id = $%d", argIdx))
		args = append(args, *in.ListID)
		argIdx++
	}
	if in.Title != nil {
		sets = append(sets, fmt.Sprintf("title = $%d", argIdx))
		args = append(args, *in.Title)
		argIdx++
	}
	if in.Notes != nil {
		sets = append(sets, fmt.Sprintf("notes = $%d", argIdx))
		args = append(args, *in.Notes)
		argIdx++
	}
	if in.DueDateSet {
		sets = append(sets, fmt.Sprintf("due_date = $%d", argIdx))
		args = append(args, in.DueDate)
		argIdx++
	}
	if in.Completed != nil {
		sets = append(sets, fmt.Sprintf("completed = $%d", argIdx))
		args = append(args, *in.Completed)
		argIdx++
	}
	if in.CompletedAtSet {
		sets = append(sets, fmt.Sprintf("completed_at = $%d", argIdx))
		args = append(args, in.CompletedAt)
		argIdx++
	}
	if in.ClearGoogleID {
		sets = append(sets, "google_id = NULL", "google_list_id = NULL", "google_etag = ''", "google_updated_at = NULL")
	} else {
		if in.GoogleID != nil {
			sets = append(sets, fmt.Sprintf("google_id = $%d", argIdx))
			args = append(args, *in.GoogleID)
			argIdx++
		}
		if in.GoogleListID != nil {
			sets = append(sets, fmt.Sprintf("google_list_id = $%d", argIdx))
			args = append(args, *in.GoogleListID)
			argIdx++
		}
	}
	if in.GoogleETag != nil {
		sets = append(sets, fmt.Sprintf("google_etag = $%d", argIdx))
		args = append(args, *in.GoogleETag)
		argIdx++
	}
	if in.GoogleUpdatedAt != nil {
		sets = append(sets, fmt.Sprintf("google_updated_at = $%d", argIdx))
		args = append(args, *in.GoogleUpdatedAt)
		argIdx++
	}
	if in.Dirty != nil {
		if !*in.Dirty && in.ExpectedUpdatedAt != nil {
			sets = append(sets, fmt.Sprintf("dirty = CASE WHEN updated_at = $%d THEN FALSE ELSE dirty END", argIdx))
			args = append(args, *in.ExpectedUpdatedAt)
			argIdx++
		} else {
			sets = append(sets, fmt.Sprintf("dirty = $%d", argIdx))
			args = append(args, *in.Dirty)
			argIdx++
		}
	}
	if in.UpdatedAt != nil {
		sets = append(sets, fmt.Sprintf("updated_at = $%d", argIdx))
		args = append(args, *in.UpdatedAt)
		argIdx++
	}
	if len(sets) == 0 {
		sets = append(sets, "dirty = dirty")
	}
	args = append(args, taskID, userID)

	query := fmt.Sprintf(`
		UPDATE tasks
		SET %s
		WHERE id = $%d AND user_id = $%d
		RETURNING id, list_id, title, notes, due_date, starred, completed, completed_at,
		          position, deleted_at, created_at, updated_at,
		          google_id, google_list_id, google_etag, google_updated_at, dirty
	`, strings.Join(sets, ", "), argIdx, argIdx+1)

	var t SyncTask
	var due pgtype.Date
	if err := s.pool.QueryRow(ctx, query, args...).Scan(
		&t.ID, &t.ListID, &t.Title, &t.Notes, &due, &t.Starred, &t.Completed, &t.CompletedAt,
		&t.Position, &t.DeletedAt, &t.CreatedAt, &t.UpdatedAt,
		&t.GoogleID, &t.GoogleListID, &t.GoogleETag, &t.GoogleUpdatedAt, &t.Dirty,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SyncTask{}, ErrNotFound
		}
		if isForeignKeyViolation(err) {
			return SyncTask{}, ErrInvalidList
		}
		return SyncTask{}, fmt.Errorf("sync update task: %w", err)
	}
	t.DueDate = pgDateToStringPtr(due)
	t.Subtasks = make([]Subtask, 0)
	t.SyncSubtasks = make([]SyncSubtask, 0)
	return t, nil
}

func (s *PostgresStore) SyncSoftDeleteTask(ctx context.Context, userID, taskID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin sync soft delete task tx: %w", err)
	}
	defer tx.Rollback(ctx)

	ct, err := tx.Exec(ctx, `
		UPDATE tasks
		SET deleted_at = COALESCE(deleted_at, now()),
		    dirty = FALSE,
		    google_id = NULL,
		    google_list_id = NULL,
		    google_etag = '',
		    google_updated_at = NULL
		WHERE id = $1 AND user_id = $2
	`, taskID, userID)
	if err != nil {
		return fmt.Errorf("sync soft delete task: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `
		UPDATE subtasks
		SET dirty = FALSE,
		    google_id = NULL,
		    google_list_id = NULL,
		    google_etag = '',
		    google_updated_at = NULL
		WHERE task_id = $1 AND user_id = $2
	`, taskID, userID); err != nil {
		return fmt.Errorf("clear subtasks sync state on remote delete: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit sync soft delete task tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) SyncClearDeletedTaskSyncState(ctx context.Context, userID, taskID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin clear deleted task sync state tx: %w", err)
	}
	defer tx.Rollback(ctx)

	ct, err := tx.Exec(ctx, `
		UPDATE tasks
		SET dirty = FALSE,
		    google_id = NULL,
		    google_list_id = NULL,
		    google_etag = '',
		    google_updated_at = NULL
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NOT NULL
	`, taskID, userID)
	if err != nil {
		return fmt.Errorf("clear deleted task sync state: %w", err)
	}
	if ct.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE subtasks
			SET dirty = FALSE,
			    google_id = NULL,
			    google_list_id = NULL,
			    google_etag = '',
			    google_updated_at = NULL
			WHERE task_id = $1 AND user_id = $2
		`, taskID, userID); err != nil {
			return fmt.Errorf("clear deleted task subtasks sync state: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear deleted task sync state tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) SyncCreateSubtask(ctx context.Context, userID uuid.UUID, in SyncCreateSubtaskInput) (SyncSubtask, error) {
	updatedAt := time.Now().UTC()
	if in.GoogleUpdatedAt != nil {
		updatedAt = *in.GoogleUpdatedAt
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SyncSubtask{}, fmt.Errorf("begin sync create subtask tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM tasks WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL)
	`, in.TaskID, userID).Scan(&exists); err != nil {
		return SyncSubtask{}, fmt.Errorf("verify parent task for sync subtask: %w", err)
	}
	if !exists {
		return SyncSubtask{}, ErrNotFound
	}

	var st SyncSubtask
	err = tx.QueryRow(ctx, `
		INSERT INTO subtasks (
			id, task_id, user_id, title, completed, position, updated_at,
			google_id, google_list_id, google_etag, google_updated_at, dirty
		)
		VALUES (
			$1, $2, $3, $4, $5,
			(SELECT COALESCE(MAX(position), 0.0) + $6 FROM subtasks WHERE task_id = $2 AND user_id = $3),
			$7, $8, $9, $10, $11, FALSE
		)
		RETURNING id, task_id, title, completed, position, created_at, updated_at,
		          google_id, google_list_id, google_etag, google_updated_at, dirty
	`, newUUIDv7(), in.TaskID, userID, in.Title, in.Completed, PositionStep, updatedAt,
		in.GoogleID, in.GoogleListID, in.GoogleETag, in.GoogleUpdatedAt).Scan(
		&st.ID, &st.TaskID, &st.Title, &st.Completed, &st.Position, &st.CreatedAt, &st.UpdatedAt,
		&st.GoogleID, &st.GoogleListID, &st.GoogleETag, &st.GoogleUpdatedAt, &st.Dirty,
	)
	if err != nil {
		return SyncSubtask{}, fmt.Errorf("sync create subtask: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SyncSubtask{}, fmt.Errorf("commit sync create subtask tx: %w", err)
	}
	return st, nil
}

func (s *PostgresStore) SyncUpdateSubtask(ctx context.Context, userID, subtaskID uuid.UUID, in SyncUpdateSubtaskInput) (SyncSubtask, error) {
	var sets []string
	var args []any
	argIdx := 1

	if in.Title != nil {
		sets = append(sets, fmt.Sprintf("title = $%d", argIdx))
		args = append(args, *in.Title)
		argIdx++
	}
	if in.Completed != nil {
		sets = append(sets, fmt.Sprintf("completed = $%d", argIdx))
		args = append(args, *in.Completed)
		argIdx++
	}
	if in.ClearGoogleID {
		sets = append(sets, "google_id = NULL", "google_list_id = NULL", "google_etag = ''", "google_updated_at = NULL")
	} else {
		if in.GoogleID != nil {
			sets = append(sets, fmt.Sprintf("google_id = $%d", argIdx))
			args = append(args, *in.GoogleID)
			argIdx++
		}
		if in.GoogleListID != nil {
			sets = append(sets, fmt.Sprintf("google_list_id = $%d", argIdx))
			args = append(args, *in.GoogleListID)
			argIdx++
		}
	}
	if in.GoogleETag != nil {
		sets = append(sets, fmt.Sprintf("google_etag = $%d", argIdx))
		args = append(args, *in.GoogleETag)
		argIdx++
	}
	if in.GoogleUpdatedAt != nil {
		sets = append(sets, fmt.Sprintf("google_updated_at = $%d", argIdx))
		args = append(args, *in.GoogleUpdatedAt)
		argIdx++
	}
	if in.Dirty != nil {
		if !*in.Dirty && in.ExpectedUpdatedAt != nil {
			sets = append(sets, fmt.Sprintf("dirty = CASE WHEN updated_at = $%d THEN FALSE ELSE dirty END", argIdx))
			args = append(args, *in.ExpectedUpdatedAt)
			argIdx++
		} else {
			sets = append(sets, fmt.Sprintf("dirty = $%d", argIdx))
			args = append(args, *in.Dirty)
			argIdx++
		}
	}
	if in.UpdatedAt != nil {
		sets = append(sets, fmt.Sprintf("updated_at = $%d", argIdx))
		args = append(args, *in.UpdatedAt)
		argIdx++
	}
	if len(sets) == 0 {
		sets = append(sets, "dirty = dirty")
	}
	args = append(args, subtaskID, userID)

	query := fmt.Sprintf(`
		UPDATE subtasks
		SET %s
		WHERE id = $%d AND user_id = $%d
		RETURNING id, task_id, title, completed, position, created_at, updated_at,
		          google_id, google_list_id, google_etag, google_updated_at, dirty
	`, strings.Join(sets, ", "), argIdx, argIdx+1)

	var st SyncSubtask
	if err := s.pool.QueryRow(ctx, query, args...).Scan(
		&st.ID, &st.TaskID, &st.Title, &st.Completed, &st.Position, &st.CreatedAt, &st.UpdatedAt,
		&st.GoogleID, &st.GoogleListID, &st.GoogleETag, &st.GoogleUpdatedAt, &st.Dirty,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SyncSubtask{}, ErrNotFound
		}
		return SyncSubtask{}, fmt.Errorf("sync update subtask: %w", err)
	}
	return st, nil
}

func (s *PostgresStore) SyncDeleteSubtask(ctx context.Context, userID, subtaskID uuid.UUID) error {
	ct, err := s.pool.Exec(ctx, `
		DELETE FROM subtasks
		WHERE id = $1 AND user_id = $2
	`, subtaskID, userID)
	if err != nil {
		return fmt.Errorf("sync delete subtask: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

var _ Store = (*PostgresStore)(nil)
