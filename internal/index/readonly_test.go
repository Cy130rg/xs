package index

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createTestSQLiteDB(t *testing.T, path string, setup ...string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	dsn := buildDSN(path, false)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("sql.Open %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range setup {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	return db
}

func TestOpenSQLiteReadOnlyBasicAndRejectsWrites(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "list.db")
	wdb := createTestSQLiteDB(t, dbPath,
		`CREATE TABLE items (id TEXT PRIMARY KEY, val TEXT)`,
		`INSERT INTO items VALUES ('a', 'hello')`,
	)
	if err := wdb.Close(); err != nil {
		t.Fatal(err)
	}

	ro, err := OpenSQLiteReadOnly(ctx, dbPath, 0)
	if err != nil {
		t.Fatalf("OpenSQLiteReadOnly(): %v", err)
	}
	defer func() { _ = ro.Close() }()

	var got string
	if err := ro.QueryRowContext(ctx, `SELECT val FROM items WHERE id = 'a'`).Scan(&got); err != nil {
		t.Fatalf("select: %v", err)
	}
	if got != "hello" {
		t.Fatalf("val = %q, want %q", got, "hello")
	}

	if _, err := ro.ExecContext(ctx, `CREATE TABLE bad (x TEXT)`); err == nil {
		t.Error("expected CREATE TABLE to fail on read-only db")
	}
	if _, err := ro.ExecContext(ctx, `INSERT INTO items VALUES ('b', 'nope')`); err == nil {
		t.Error("expected INSERT to fail on read-only db")
	}
}

func TestOpenSQLiteReadOnlyErrors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	t.Run("empty_path", func(t *testing.T) {
		if _, err := OpenSQLiteReadOnly(ctx, "", 0); err == nil {
			t.Fatal("expected error for empty path")
		}
	})

	t.Run("missing_file", func(t *testing.T) {
		if _, err := OpenSQLiteReadOnly(ctx, filepath.Join(dir, "missing.db"), 0); err == nil {
			t.Fatal("expected error for missing file")
		}
	})

	t.Run("symlink_refused", func(t *testing.T) {
		realPath := filepath.Join(dir, "real.db")
		wdb := createTestSQLiteDB(t, realPath, `CREATE TABLE t (x TEXT)`)
		_ = wdb.Close()
		linkPath := filepath.Join(dir, "link.db")
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenSQLiteReadOnly(ctx, linkPath, 0); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("err = %v, want symlink refusal", err)
		}
	})

	t.Run("directory_refused", func(t *testing.T) {
		sub := filepath.Join(dir, "subdir")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenSQLiteReadOnly(ctx, sub, 0); err == nil {
			t.Fatal("expected error for directory path")
		}
	})

	t.Run("not_a_database", func(t *testing.T) {
		badPath := filepath.Join(dir, "notdb.db")
		if err := os.WriteFile(badPath, []byte("not a sqlite database at all"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenSQLiteReadOnly(ctx, badPath, 0); err == nil {
			t.Fatal("expected error for non-database file")
		}
	})
}

func TestOpenSQLiteReadOnlySpecialCharsPath(t *testing.T) {
	ctx := context.Background()
	specialDir := filepath.Join(t.TempDir(), "dir?a#b%20c")
	dbPath := filepath.Join(specialDir, "list?1#2%3.db")
	wdb := createTestSQLiteDB(t, dbPath,
		`CREATE TABLE items (id TEXT PRIMARY KEY, val TEXT)`,
		`INSERT INTO items VALUES ('s1', 'special-ok')`,
	)
	_ = wdb.Close()

	ro, err := OpenSQLiteReadOnly(ctx, dbPath, 0)
	if err != nil {
		t.Fatalf("OpenSQLiteReadOnly(%q): %v", dbPath, err)
	}
	defer func() { _ = ro.Close() }()

	var got string
	if err := ro.QueryRowContext(ctx, `SELECT val FROM items WHERE id = 's1'`).Scan(&got); err != nil {
		t.Fatalf("select: %v", err)
	}
	if got != "special-ok" {
		t.Fatalf("val = %q, want %q", got, "special-ok")
	}
}

func TestOpenSQLiteReadOnlyWALUncheckpointed(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "wal.db")
	wdb := createTestSQLiteDB(t, dbPath,
		`PRAGMA journal_mode=WAL`,
		`PRAGMA wal_autocheckpoint=0`,
		`CREATE TABLE items (id TEXT PRIMARY KEY, val TEXT)`,
		`INSERT INTO items VALUES ('before', 'one')`,
	)
	// Keep writer open and commit a new row without checkpointing.
	if _, err := wdb.Exec(`INSERT INTO items VALUES ('after', 'two')`); err != nil {
		t.Fatal(err)
	}
	walInfo, err := os.Stat(dbPath + "-wal")
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty -wal file, info=%v err=%v", walInfo, err)
	}

	ro, err := OpenSQLiteReadOnly(ctx, dbPath, 0)
	if err != nil {
		t.Fatalf("OpenSQLiteReadOnly(WAL): %v", err)
	}
	defer func() { _ = ro.Close() }()

	var got string
	if err := ro.QueryRowContext(ctx, `SELECT val FROM items WHERE id = 'after'`).Scan(&got); err != nil {
		t.Fatalf("select uncheckpointed row: %v", err)
	}
	if got != "two" {
		t.Fatalf("val = %q, want %q", got, "two")
	}
}

func TestOpenSQLiteReadOnlyLockedTimeout(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "locked.db")
	wdb := createTestSQLiteDB(t, dbPath,
		`CREATE TABLE items (id TEXT PRIMARY KEY, val TEXT)`,
		`INSERT INTO items VALUES ('x', 'y')`,
	)
	conn, err := wdb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		_ = conn.Close()
	}()
	if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}

	timeout := 100 * time.Millisecond
	start := time.Now()
	_, err = OpenSQLiteReadOnly(ctx, dbPath, timeout)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error when database is exclusively locked")
	}
	if elapsed < 50*time.Millisecond {
		t.Errorf("returned too fast (%v) for busy timeout %v: err=%v", elapsed, timeout, err)
	}
}
