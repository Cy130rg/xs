package index

import (
	"context"
	"path/filepath"
	"testing"

	"xs/internal/testkit"
)

func TestSchemaFTSAndSecureDelete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}

	const secret = "ZXQ-REMOVED-SECRET-74195"
	if _, err := db.SQL().Exec(`
		INSERT INTO sessions(id, source, native_id, engine, room, worker, unplaced, skipped)
		VALUES('claude:s1', 'claude', 's1', 'claude', 'alpha', 0, 0, 0);
		INSERT INTO session_cwds(session_id, cwd) VALUES('claude:s1', '/workspace/alpha');
		INSERT INTO turns(session_id, seq, role, text)
		VALUES('claude:s1', 1, 'user', ?);
	`, "payload containing "+secret); err != nil {
		t.Fatalf("insert turn: %v", err)
	}

	var count int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+secret+`"`).Scan(&count); err != nil {
		t.Fatalf("FTS search: %v", err)
	}
	if count != 1 {
		t.Fatalf("FTS match count = %d, want 1", count)
	}

	if _, err := db.SQL().Exec(`DELETE FROM turns WHERE session_id = 'claude:s1' AND seq = 1`); err != nil {
		t.Fatalf("delete turn: %v", err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+secret+`"`).Scan(&count); err != nil {
		t.Fatalf("FTS search after delete: %v", err)
	}
	if count != 0 {
		t.Fatalf("FTS match count after delete = %d, want 0", count)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	testkit.NoSecretIn(t, dir, secret)
}

func TestSchemaUpdateTriggerAndCascadeDelete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}

	const replaceSecret = "ZXQ-REPLACED-VALUE-00112"
	const updateSecret = "ZXQ-OLD-VALUE-11223"
	const cascadeSecret = "ZXQ-NEW-VALUE-44556"

	if _, err := db.SQL().Exec(`
		INSERT INTO sessions(id, source, native_id, engine, room, worker, unplaced, skipped)
		VALUES('claude:s1', 'claude', 's1', 'claude', 'alpha', 0, 0, 0);
		INSERT INTO session_cwds(session_id, cwd) VALUES('claude:s1', '/workspace/alpha');
		INSERT INTO turns(session_id, seq, role, text)
		VALUES('claude:s1', 1, 'user', ?);
	`, "payload containing "+replaceSecret); err != nil {
		t.Fatalf("insert turn: %v", err)
	}

	var count int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+replaceSecret+`"`).Scan(&count); err != nil {
		t.Fatalf("FTS search replaceSecret: %v", err)
	}
	if count != 1 {
		t.Fatalf("replaceSecret FTS count = %d, want 1", count)
	}

	if _, err := db.SQL().Exec(`INSERT OR REPLACE INTO turns(session_id, seq, role, text) VALUES('claude:s1', 1, 'user', ?)`, "replaced with "+updateSecret); err != nil {
		t.Fatalf("insert or replace turn: %v", err)
	}
	var replacedCount, updatedCount int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+replaceSecret+`"`).Scan(&replacedCount); err != nil {
		t.Fatalf("FTS search replaceSecret after replace: %v", err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+updateSecret+`"`).Scan(&updatedCount); err != nil {
		t.Fatalf("FTS search updateSecret after replace: %v", err)
	}
	if replacedCount != 0 || updatedCount != 1 {
		t.Fatalf("after insert or replace: replacedCount=%d want 0, updatedCount=%d want 1", replacedCount, updatedCount)
	}

	if _, err := db.SQL().Exec(`UPDATE turns SET text = ? WHERE session_id = 'claude:s1' AND seq = 1`, "updated "+cascadeSecret); err != nil {
		t.Fatalf("update turn: %v", err)
	}

	var oldCount, newCount int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+updateSecret+`"`).Scan(&oldCount); err != nil {
		t.Fatalf("FTS search updateSecret: %v", err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+cascadeSecret+`"`).Scan(&newCount); err != nil {
		t.Fatalf("FTS search cascadeSecret: %v", err)
	}
	if oldCount != 0 || newCount != 1 {
		t.Fatalf("after update: oldCount=%d want 0, newCount=%d want 1", oldCount, newCount)
	}

	if _, err := db.SQL().Exec(`DELETE FROM sessions WHERE id = 'claude:s1'`); err != nil {
		t.Fatalf("delete session: %v", err)
	}

	var turnsCount, cwdsCount, ftsCount int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns`).Scan(&turnsCount); err != nil {
		t.Fatalf("count turns: %v", err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM session_cwds`).Scan(&cwdsCount); err != nil {
		t.Fatalf("count session_cwds: %v", err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, `"`+cascadeSecret+`"`).Scan(&ftsCount); err != nil {
		t.Fatalf("FTS search after cascade delete: %v", err)
	}
	if turnsCount != 0 || cwdsCount != 0 || ftsCount != 0 {
		t.Fatalf("after cascade delete: turns=%d cwds=%d fts=%d, want all 0", turnsCount, cwdsCount, ftsCount)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	testkit.NoSecretIn(t, dir, replaceSecret, updateSecret, cascadeSecret)
}
