-- +goose Up
-- +goose StatementBegin
CREATE TABLE google_connections (
    user_id           UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    google_email      TEXT NOT NULL DEFAULT '',
    access_token_enc  BYTEA NOT NULL,
    refresh_token_enc BYTEA NOT NULL,
    token_expiry      TIMESTAMPTZ NOT NULL,
    status            TEXT NOT NULL DEFAULT 'connected' CHECK (status IN ('connected', 'syncing', 'error')),
    last_synced_at    TIMESTAMPTZ NULL,
    last_error        TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE task_lists
    ADD COLUMN google_id         TEXT NULL,
    ADD COLUMN google_etag       TEXT NOT NULL DEFAULT '',
    ADD COLUMN google_updated_at TIMESTAMPTZ NULL,
    ADD COLUMN dirty             BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE tasks
    ADD COLUMN google_id         TEXT NULL,
    ADD COLUMN google_list_id    TEXT NULL,
    ADD COLUMN google_etag       TEXT NOT NULL DEFAULT '',
    ADD COLUMN google_updated_at TIMESTAMPTZ NULL,
    ADD COLUMN dirty             BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE subtasks
    ADD COLUMN google_id         TEXT NULL,
    ADD COLUMN google_list_id    TEXT NULL,
    ADD COLUMN google_etag       TEXT NOT NULL DEFAULT '',
    ADD COLUMN google_updated_at TIMESTAMPTZ NULL,
    ADD COLUMN dirty             BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE google_sync_tombstones (
    id             UUID PRIMARY KEY,
    user_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    entity_type    TEXT NOT NULL CHECK (entity_type IN ('list', 'task', 'subtask')),
    google_list_id TEXT NOT NULL,
    google_task_id TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX idx_task_lists_user_google_id
    ON task_lists (user_id, google_id)
    WHERE google_id IS NOT NULL;

CREATE UNIQUE INDEX idx_tasks_user_google_id
    ON tasks (user_id, google_id)
    WHERE google_id IS NOT NULL;

CREATE UNIQUE INDEX idx_subtasks_user_google_id
    ON subtasks (user_id, google_id)
    WHERE google_id IS NOT NULL;

CREATE INDEX idx_task_lists_user_dirty
    ON task_lists (user_id)
    WHERE dirty = TRUE;

CREATE INDEX idx_tasks_user_dirty
    ON tasks (user_id)
    WHERE dirty = TRUE;

CREATE INDEX idx_subtasks_user_dirty
    ON subtasks (user_id)
    WHERE dirty = TRUE;

CREATE INDEX idx_google_sync_tombstones_user
    ON google_sync_tombstones (user_id, created_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_google_sync_tombstones_user;
DROP INDEX IF EXISTS idx_subtasks_user_dirty;
DROP INDEX IF EXISTS idx_tasks_user_dirty;
DROP INDEX IF EXISTS idx_task_lists_user_dirty;
DROP INDEX IF EXISTS idx_subtasks_user_google_id;
DROP INDEX IF EXISTS idx_tasks_user_google_id;
DROP INDEX IF EXISTS idx_task_lists_user_google_id;

DROP TABLE IF EXISTS google_sync_tombstones;

ALTER TABLE subtasks
    DROP COLUMN IF EXISTS dirty,
    DROP COLUMN IF EXISTS google_updated_at,
    DROP COLUMN IF EXISTS google_etag,
    DROP COLUMN IF EXISTS google_list_id,
    DROP COLUMN IF EXISTS google_id;

ALTER TABLE tasks
    DROP COLUMN IF EXISTS dirty,
    DROP COLUMN IF EXISTS google_updated_at,
    DROP COLUMN IF EXISTS google_etag,
    DROP COLUMN IF EXISTS google_list_id,
    DROP COLUMN IF EXISTS google_id;

ALTER TABLE task_lists
    DROP COLUMN IF EXISTS dirty,
    DROP COLUMN IF EXISTS google_updated_at,
    DROP COLUMN IF EXISTS google_etag,
    DROP COLUMN IF EXISTS google_id;

DROP TABLE IF EXISTS google_connections;
-- +goose StatementEnd
