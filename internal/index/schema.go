package index

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
)

// SchemaVersion is the schema version expected and created by this package.
const SchemaVersion = 1

const schemaSQL = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	id        TEXT PRIMARY KEY,
	source    TEXT NOT NULL,
	native_id TEXT NOT NULL,
	engine    TEXT NOT NULL,
	room      TEXT NOT NULL DEFAULT '',
	cwd       TEXT NOT NULL DEFAULT '',
	title     TEXT NOT NULL DEFAULT '',
	parent    TEXT NOT NULL DEFAULT '',
	kind      TEXT NOT NULL DEFAULT 'conversation',
	worker    INTEGER NOT NULL DEFAULT 0,
	finished  INTEGER NOT NULL DEFAULT 0,
	started   TEXT NOT NULL DEFAULT '',
	ended     TEXT NOT NULL DEFAULT '',
	unplaced  INTEGER NOT NULL DEFAULT 0,
	skipped   INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS turns (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	seq        INTEGER NOT NULL,
	time       TEXT NOT NULL DEFAULT '',
	role       TEXT NOT NULL,
	tool       TEXT NOT NULL DEFAULT '',
	model      TEXT NOT NULL DEFAULT '',
	cwd        TEXT NOT NULL DEFAULT '',
	branch     TEXT NOT NULL DEFAULT '',
	text       TEXT NOT NULL DEFAULT '',
	is_error   INTEGER NOT NULL DEFAULT 0,
	UNIQUE(session_id, seq)
);

CREATE TABLE IF NOT EXISTS session_cwds (
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	cwd        TEXT NOT NULL,
	PRIMARY KEY (session_id, cwd)
);

CREATE INDEX IF NOT EXISTS idx_turns_session ON turns(session_id);
CREATE INDEX IF NOT EXISTS idx_sessions_room ON sessions(room);
CREATE INDEX IF NOT EXISTS idx_sessions_ended ON sessions(ended);
CREATE INDEX IF NOT EXISTS idx_session_cwds_cwd ON session_cwds(cwd);

CREATE VIRTUAL TABLE IF NOT EXISTS turns_fts USING fts5(
	text,
	content='turns',
	content_rowid='id'
);

CREATE TRIGGER IF NOT EXISTS turns_ai AFTER INSERT ON turns BEGIN
	INSERT INTO turns_fts(rowid, text) VALUES (new.id, new.text);
END;

CREATE TRIGGER IF NOT EXISTS turns_ad AFTER DELETE ON turns BEGIN
	INSERT INTO turns_fts(turns_fts, rowid, text) VALUES('delete', old.id, old.text);
END;

CREATE TRIGGER IF NOT EXISTS turns_au AFTER UPDATE ON turns BEGIN
	INSERT INTO turns_fts(turns_fts, rowid, text) VALUES('delete', old.id, old.text);
	INSERT INTO turns_fts(rowid, text) VALUES (new.id, new.text);
END;

INSERT INTO turns_fts(turns_fts, rank) VALUES('secure-delete', 1);
`

func initSchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema init: %w", err)
	}
	if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("exec schema ddl: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO meta(key, value) VALUES('schema_version', ?)`,
		strconv.Itoa(SchemaVersion),
	); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("set schema version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema init: %w", err)
	}
	return nil
}
