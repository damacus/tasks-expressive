-- +goose Up
-- +goose StatementBegin
CREATE TABLE users (
    id           UUID PRIMARY KEY,
    oidc_sub     TEXT NOT NULL UNIQUE,
    email        TEXT NOT NULL DEFAULT '',
    display_name TEXT NOT NULL DEFAULT '',
    avatar_url   TEXT NOT NULL DEFAULT '',
    theme        TEXT NOT NULL DEFAULT 'frost' CHECK (theme IN ('frost', 'sage', 'terracotta', 'iris')),
    mode         TEXT NOT NULL DEFAULT 'light' CHECK (mode IN ('light', 'dark')),
    ambient      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE task_lists (
    id         UUID PRIMARY KEY,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL CHECK (char_length(trim(name)) BETWEEN 1 AND 120),
    color      TEXT NOT NULL DEFAULT '#3B82F6' CHECK (color ~ '^#[0-9A-Fa-f]{6}$'),
    position   DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (id, user_id)
);

CREATE TABLE tasks (
    id           UUID PRIMARY KEY,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    list_id      UUID NOT NULL,
    title        TEXT NOT NULL CHECK (char_length(trim(title)) BETWEEN 1 AND 500),
    notes        TEXT NOT NULL DEFAULT '',
    due_date     DATE NULL,
    starred      BOOLEAN NOT NULL DEFAULT FALSE,
    completed    BOOLEAN NOT NULL DEFAULT FALSE,
    completed_at TIMESTAMPTZ NULL,
    position     DOUBLE PRECISION NOT NULL DEFAULT 0,
    deleted_at   TIMESTAMPTZ NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (list_id, user_id) REFERENCES task_lists(id, user_id) ON DELETE CASCADE,
    UNIQUE (id, user_id)
);

CREATE TABLE subtasks (
    id         UUID PRIMARY KEY,
    task_id    UUID NOT NULL,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title      TEXT NOT NULL CHECK (char_length(trim(title)) BETWEEN 1 AND 500),
    completed  BOOLEAN NOT NULL DEFAULT FALSE,
    position   DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (task_id, user_id) REFERENCES tasks(id, user_id) ON DELETE CASCADE
);

CREATE TABLE sessions (
    token_hash   BYTEA PRIMARY KEY,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    oidc_sub     TEXT NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_task_lists_user_pos
    ON task_lists (user_id, position, created_at, id);

CREATE INDEX idx_tasks_user_pos
    ON tasks (user_id, position, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;

CREATE INDEX idx_tasks_user_list_pos
    ON tasks (user_id, list_id, position)
    WHERE deleted_at IS NULL;

CREATE INDEX idx_tasks_user_due
    ON tasks (user_id, due_date)
    WHERE deleted_at IS NULL AND completed = FALSE;

CREATE INDEX idx_tasks_user_starred
    ON tasks (user_id, position)
    WHERE deleted_at IS NULL AND starred = TRUE;

CREATE INDEX idx_tasks_deleted_purge
    ON tasks (deleted_at)
    WHERE deleted_at IS NOT NULL;

CREATE INDEX idx_subtasks_task_pos
    ON subtasks (task_id, position, created_at, id);

CREATE INDEX idx_subtasks_user_id
    ON subtasks (user_id);

CREATE INDEX idx_sessions_user_id
    ON sessions (user_id);

CREATE INDEX idx_sessions_expires_at
    ON sessions (expires_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS subtasks;
DROP TABLE IF EXISTS tasks;
DROP TABLE IF EXISTS task_lists;
DROP TABLE IF EXISTS users;
-- +goose StatementEnd
