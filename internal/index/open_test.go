package index

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestOpenModeJournalAndSecureDelete(t *testing.T) {
	old := syscall.Umask(0o000)
	defer syscall.Umask(old)

	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %04o, want 0600", fi.Mode().Perm())
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	// Reopen and verify journal mode and both secure-delete settings persist.
	db2, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reopen Open(): %v", err)
	}
	defer func() { _ = db2.Close() }()

	var journalMode string
	if err := db2.SQL().QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if strings.EqualFold(journalMode, "wal") {
		t.Fatalf("journal_mode = %q, must never be WAL", journalMode)
	}
	if !strings.EqualFold(journalMode, "delete") {
		t.Errorf("journal_mode = %q, want delete", journalMode)
	}

	var secureDelete int
	if err := db2.SQL().QueryRow(`PRAGMA secure_delete`).Scan(&secureDelete); err != nil {
		t.Fatalf("query secure_delete: %v", err)
	}
	if secureDelete != 1 {
		t.Errorf("PRAGMA secure_delete = %d, want 1", secureDelete)
	}

	var ftsSecureDelete int
	if err := db2.SQL().QueryRow(`SELECT v FROM turns_fts_config WHERE k = 'secure-delete'`).Scan(&ftsSecureDelete); err != nil {
		t.Fatalf("query turns_fts_config secure-delete: %v", err)
	}
	if ftsSecureDelete != 1 {
		t.Errorf("FTS5 secure-delete = %d, want 1", ftsSecureDelete)
	}

	var busyTimeout int
	if err := db2.SQL().QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatalf("query busy_timeout: %v", err)
	}
	if busyTimeout != busyTimeoutMS {
		t.Errorf("PRAGMA busy_timeout = %d, want %d", busyTimeout, busyTimeoutMS)
	}

	var recursiveTriggers int
	if err := db2.SQL().QueryRow(`PRAGMA recursive_triggers`).Scan(&recursiveTriggers); err != nil {
		t.Fatalf("query recursive_triggers: %v", err)
	}
	if recursiveTriggers != 1 {
		t.Errorf("PRAGMA recursive_triggers = %d, want 1", recursiveTriggers)
	}
}

func TestVersionMismatchLeavesFileUnchanged(t *testing.T) {
	cases := []struct {
		name    string
		version string
		wantErr error
	}{
		{"newer", "99", ErrNewerIndex},
		{"unknown", "future-v2", ErrNewerIndex},
		{"older", "0", ErrOldIndex},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)

			db, err := Open(context.Background(), path)
			if err != nil {
				t.Fatalf("Open(): %v", err)
			}
			if _, err := db.SQL().Exec(`UPDATE meta SET value = ? WHERE key = 'schema_version'`, tc.version); err != nil {
				t.Fatalf("update schema_version: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("Close(): %v", err)
			}

			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read before: %v", err)
			}

			if _, err := Open(context.Background(), path); !errors.Is(err, tc.wantErr) {
				t.Errorf("Open() error = %v, want %v", err, tc.wantErr)
			}
			if _, err := OpenRead(context.Background(), path); !errors.Is(err, tc.wantErr) {
				t.Errorf("OpenRead() error = %v, want %v", err, tc.wantErr)
			}

			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read after: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("index file changed on %s schema version mismatch", tc.name)
			}
		})
	}
}

func TestOpenReadFindsPlainSQLTurn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if _, err := db.SQL().Exec(`
		INSERT INTO sessions(id, source, native_id, engine, room, worker, unplaced, skipped)
		VALUES('claude:s1', 'claude', 's1', 'claude', 'alpha', 0, 0, 0);
		INSERT INTO turns(session_id, seq, role, text)
		VALUES('claude:s1', 1, 'user', 'findable lantern token');
	`); err != nil {
		t.Fatalf("insert sql: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	ro, err := OpenRead(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenRead(): %v", err)
	}
	defer func() { _ = ro.Close() }()

	var gotID int64
	if err := ro.SQL().QueryRow(`SELECT rowid FROM turns_fts WHERE turns_fts MATCH 'lantern'`).Scan(&gotID); err != nil {
		t.Fatalf("FTS match failed: %v", err)
	}
	if gotID <= 0 {
		t.Errorf("expected positive rowid, got %d", gotID)
	}

	// Verify read-only rejects writes.
	if _, err := ro.SQL().Exec(`DELETE FROM turns`); err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Errorf("expected error writing to OpenRead handle, got %v", err)
	}
}

func TestOpenErrorClassification(t *testing.T) {
	t.Run("canceled_context", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, FileName)

		db, err := Open(context.Background(), path)
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close(): %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if _, err := Open(ctx, path); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNewerIndex) {
			t.Errorf("Open(canceledCtx) = %v, want context.Canceled and not ErrNewerIndex", err)
		}
		if _, err := OpenRead(ctx, path); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNewerIndex) {
			t.Errorf("OpenRead(canceledCtx) = %v, want context.Canceled and not ErrNewerIndex", err)
		}
	})

	t.Run("corrupt_file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, FileName)
		content := []byte("not a sqlite database")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatalf("write corrupt file: %v", err)
		}

		if _, err := Open(context.Background(), path); err == nil || errors.Is(err, ErrNewerIndex) || errors.Is(err, ErrOldIndex) {
			t.Errorf("Open(corrupt) = %v, want non-version error", err)
		}
		if _, err := OpenRead(context.Background(), path); err == nil || errors.Is(err, ErrNewerIndex) || errors.Is(err, ErrOldIndex) {
			t.Errorf("OpenRead(corrupt) = %v, want non-version error", err)
		}

		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read after: %v", err)
		}
		if !bytes.Equal(content, after) {
			t.Fatalf("corrupt file changed on failed open")
		}
	})

	t.Run("unreadable_file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, FileName)
		db, err := Open(context.Background(), path)
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close(): %v", err)
		}
		if err := os.Chmod(path, 0o000); err != nil {
			t.Fatalf("chmod 0000: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(path, 0o600)
		})

		if _, err := Open(context.Background(), path); err == nil || errors.Is(err, ErrNewerIndex) || errors.Is(err, ErrOldIndex) {
			t.Errorf("Open(unreadable) = %v, want non-version error", err)
		}
		if _, err := OpenRead(context.Background(), path); err == nil || errors.Is(err, ErrNewerIndex) || errors.Is(err, ErrOldIndex) {
			t.Errorf("OpenRead(unreadable) = %v, want non-version error", err)
		}
	})

	t.Run("missing_meta_table", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, FileName)
		db, err := sql.Open("sqlite", buildDSN(path, false))
		if err != nil {
			t.Fatalf("sql.Open(): %v", err)
		}
		if _, err := db.Exec(`CREATE TABLE other (id INTEGER PRIMARY KEY)`); err != nil {
			_ = db.Close()
			t.Fatalf("create table: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close(): %v", err)
		}

		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read before: %v", err)
		}
		if _, err := Open(context.Background(), path); !errors.Is(err, ErrNewerIndex) {
			t.Errorf("Open(missing meta) = %v, want ErrNewerIndex", err)
		}
		if _, err := OpenRead(context.Background(), path); !errors.Is(err, ErrNewerIndex) {
			t.Errorf("OpenRead(missing meta) = %v, want ErrNewerIndex", err)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read after: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("file changed when meta table is missing")
		}
	})

	t.Run("missing_schema_version_row", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, FileName)
		db, err := Open(context.Background(), path)
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if _, err := db.SQL().Exec(`DELETE FROM meta WHERE key = 'schema_version'`); err != nil {
			_ = db.Close()
			t.Fatalf("delete schema_version: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close(): %v", err)
		}

		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read before: %v", err)
		}
		if _, err := Open(context.Background(), path); !errors.Is(err, ErrNewerIndex) {
			t.Errorf("Open(missing row) = %v, want ErrNewerIndex", err)
		}
		if _, err := OpenRead(context.Background(), path); !errors.Is(err, ErrNewerIndex) {
			t.Errorf("OpenRead(missing row) = %v, want ErrNewerIndex", err)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read after: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("file changed when schema_version row is missing")
		}
	})

	t.Run("locked_database", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, FileName)
		db, err := Open(context.Background(), path)
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close(): %v", err)
		}

		locker, err := sql.Open("sqlite", buildDSN(path, false))
		if err != nil {
			t.Fatalf("open locker: %v", err)
		}
		locker.SetMaxOpenConns(1)
		if _, err := locker.Exec(`BEGIN EXCLUSIVE`); err != nil {
			_ = locker.Close()
			t.Fatalf("begin exclusive: %v", err)
		}
		t.Cleanup(func() {
			_, _ = locker.Exec(`ROLLBACK`)
			_ = locker.Close()
		})

		u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
		q := url.Values{}
		q.Add("_pragma", "busy_timeout(50)")
		u.RawQuery = q.Encode()
		db2, err := sql.Open("sqlite", u.String())
		if err != nil {
			t.Fatalf("open contender: %v", err)
		}
		defer func() { _ = db2.Close() }()
		db2.SetMaxOpenConns(1)

		err = checkSchemaVersion(context.Background(), db2, path)
		if err == nil {
			t.Fatalf("expected locked error, got nil")
		}
		if errors.Is(err, ErrNewerIndex) || errors.Is(err, ErrOldIndex) {
			t.Errorf("locked database misclassified as version error: %v", err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "locked") {
			t.Errorf("expected error mentioning locked, got: %v", err)
		}
	})
}

func TestIndexKilledWriterHelper(t *testing.T) {
	if os.Getenv("XS_INDEX_KILL_HELPER") != "1" {
		return
	}
	path := os.Getenv("XS_INDEX_KILL_PATH")
	db, err := Open(context.Background(), path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper open failed: %v\n", err)
		os.Exit(1)
	}
	if _, err := db.SQL().Exec(`PRAGMA cache_size = 5`); err != nil {
		fmt.Fprintf(os.Stderr, "helper pragma failed: %v\n", err)
		os.Exit(1)
	}
	tx, err := db.SQL().Begin()
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper begin failed: %v\n", err)
		os.Exit(1)
	}
	if _, err := tx.Exec(`INSERT INTO sessions(id, source, native_id, engine) VALUES('claude:uncommitted', 'claude', 'uncommitted', 'claude')`); err != nil {
		fmt.Fprintf(os.Stderr, "helper insert session failed: %v\n", err)
		os.Exit(1)
	}
	payload := strings.Repeat("X", 4096)
	for i := 0; i < 60; i++ {
		if _, err := tx.Exec(`INSERT INTO turns(session_id, seq, role, text) VALUES('claude:uncommitted', ?, 'user', ?)`, i+1, payload); err != nil {
			fmt.Fprintf(os.Stderr, "helper insert turn %d failed: %v\n", i, err)
			os.Exit(1)
		}
	}
	fmt.Println("DIRTY")
	_, _ = io.ReadAll(os.Stdin)
	_ = tx.Rollback()
	_ = db.Close()
	os.Exit(0)
}

func TestKilledWriterRollback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if _, err := db.SQL().Exec(`
		INSERT INTO sessions(id, source, native_id, engine) VALUES('claude:old', 'claude', 'old', 'claude');
		INSERT INTO turns(session_id, seq, role, text) VALUES('claude:old', 1, 'user', 'committed old turn');
	`); err != nil {
		t.Fatalf("seed db: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestIndexKilledWriterHelper$")
	cmd.Env = append(os.Environ(), "XS_INDEX_KILL_HELPER=1", "XS_INDEX_KILL_PATH="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "DIRTY" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("helper failed: line=%q err=%v", line, err)
	}

	jfi, err := os.Stat(path + "-journal")
	if err != nil || jfi.Size() == 0 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("expected non-empty hot journal, stat err=%v", err)
	}

	_ = stdin.Close()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	_ = cmd.Wait()

	// OpenRead MUST be the first opener after the crash.
	ro, err := OpenRead(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenRead after killed writer: %v", err)
	}
	var oldText string
	if err := ro.SQL().QueryRow(`SELECT text FROM turns WHERE session_id = 'claude:old' AND seq = 1`).Scan(&oldText); err != nil {
		_ = ro.Close()
		t.Fatalf("read old turn via OpenRead: %v", err)
	}
	if oldText != "committed old turn" {
		t.Errorf("old turn = %q, want %q", oldText, "committed old turn")
	}
	var uncommittedCount int
	if err := ro.SQL().QueryRow(`SELECT count(*) FROM turns WHERE session_id = 'claude:uncommitted'`).Scan(&uncommittedCount); err != nil {
		_ = ro.Close()
		t.Fatalf("count uncommitted turns: %v", err)
	}
	if uncommittedCount != 0 {
		t.Errorf("uncommitted count = %d, want 0", uncommittedCount)
	}
	var integrity string
	if err := ro.SQL().QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		_ = ro.Close()
		t.Fatalf("integrity_check via OpenRead: %v", err)
	}
	if integrity != "ok" {
		t.Errorf("OpenRead integrity_check = %q, want ok", integrity)
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("close OpenRead: %v", err)
	}

	rw, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open after killed writer: %v", err)
	}
	defer func() { _ = rw.Close() }()
	if err := rw.SQL().QueryRow(`SELECT text FROM turns WHERE session_id = 'claude:old' AND seq = 1`).Scan(&oldText); err != nil {
		t.Fatalf("read old turn via Open: %v", err)
	}
	if oldText != "committed old turn" {
		t.Errorf("old turn after Open = %q, want %q", oldText, "committed old turn")
	}
	if err := rw.SQL().QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatalf("integrity_check via Open: %v", err)
	}
	if integrity != "ok" {
		t.Errorf("Open integrity_check = %q, want ok", integrity)
	}
}
