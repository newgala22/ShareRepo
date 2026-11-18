// Package db opens the SQLite database and applies the schema.
package db

import (
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// Open 以 WAL 模式打开 SQLite（单写连接），并建表。
func Open(path string) (*sql.DB, error) {
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		path,
	)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// A single writer keeps SQLite happy and is plenty for low traffic.
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	if _, err := conn.Exec(schema); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return conn, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT NOT NULL UNIQUE,
	email         TEXT NOT NULL UNIQUE,
	display_name  TEXT NOT NULL DEFAULT '',
	password_hash TEXT,
	avatar_url    TEXT NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS identities (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	provider    TEXT NOT NULL,
	provider_id TEXT NOT NULL,
	UNIQUE (provider, provider_id)
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	csrf_token TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_user_id ON sessions(user_id);

CREATE TABLE IF NOT EXISTS push_tokens (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token_hash   TEXT NOT NULL UNIQUE,
	name         TEXT NOT NULL DEFAULT '',
	last_used_at INTEGER,
	created_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS repos (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	owner_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name           TEXT NOT NULL,
	description    TEXT NOT NULL DEFAULT '',
	website        TEXT NOT NULL DEFAULT '',
	default_branch TEXT NOT NULL DEFAULT 'main',
	size_bytes     INTEGER NOT NULL DEFAULT 0,
	created_at     INTEGER NOT NULL,
	UNIQUE (owner_id, name)
);

CREATE TABLE IF NOT EXISTS shares (
	id            TEXT PRIMARY KEY,
	repo_id       INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
	password      TEXT,
	expires_at    INTEGER,
	revoked_at    INTEGER,
	view_count    INTEGER NOT NULL DEFAULT 0,
	last_view_at  INTEGER,
	created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS shares_repo_id ON shares(repo_id);

CREATE TABLE IF NOT EXISTS visits (
	id           TEXT PRIMARY KEY,
	share_id     TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
	repo_id      INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
	ip           TEXT NOT NULL DEFAULT '',
	province     TEXT NOT NULL DEFAULT '',
	user_agent   TEXT NOT NULL DEFAULT '',
	started_at   INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL,
	duration_ms  INTEGER NOT NULL DEFAULT 0,
	page_views   INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS visits_share_id ON visits(share_id);
CREATE INDEX IF NOT EXISTS visits_repo_id ON visits(repo_id);
CREATE INDEX IF NOT EXISTS visits_started_at ON visits(started_at);
`
