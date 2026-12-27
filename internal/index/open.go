package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	// Register the pure-Go SQLite driver; internal/index is its sole importer.
	_ "modernc.org/sqlite"

	"xs/internal/fsx"
)

var (
	// ErrNewerIndex is returned when meta.schema_version is newer than
	// SchemaVersion or cannot be parsed as a known version.
	ErrNewerIndex = errors.New("index schema version is newer or unknown")
	// ErrOldIndex is returned when meta.schema_version is older than SchemaVersion.
	ErrOldIndex = errors.New("index schema version is older than supported")
)

// FileName is the name of the index file in the data folder. A rebuild writes
// its new file beside it as FileName + ".new".
const FileName = "index.db"

const busyTimeoutMS = 30000

// DB wraps an opened xs search index database.
type DB struct {
	sql  *sql.DB
	path string
}

// SQL returns the underlying database handle.
func (db *DB) SQL() *sql.DB {
	return db.sql
}

// Path returns the filesystem path of the index file.
func (db *DB) Path() string {
	return db.path
}

// Close closes the underlying database handle.
func (db *DB) Close() error {
	if db == nil || db.sql == nil {
		return nil
	}
	if err := db.sql.Close(); err != nil {
		return fmt.Errorf("close index %s: %w", db.path, err)
	}
	return nil
}

// Open opens path for reading and writing, creating and initializing the index
// with mode 0600 if it does not exist. If an existing file has an older, newer,
// or unknown schema version, Open returns ErrOldIndex or ErrNewerIndex without
// modifying the file.
func Open(ctx context.Context, path string) (*DB, error) {
	if path == "" {
		return nil, fmt.Errorf("open index: empty path")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open index %s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("open index %s: abs: %w", path, err)
	}

	fi, statErr := os.Stat(abs)
	exists := statErr == nil && fi.Size() > 0
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("open index %s: stat: %w", abs, statErr)
	}

	if exists {
		// Open read-write without writing so SQLite can roll back a hot journal
		// left by a killed writer while still leaving a newer or older file
		// untouched byte-for-byte when schema_version mismatches.
	} else {
		dir := filepath.Dir(abs)
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			if err := fsx.MkdirPrivate(dir); err != nil {
				return nil, fmt.Errorf("open index %s: %w", abs, err)
			}
		} else if err != nil {
			return nil, fmt.Errorf("open index %s: stat dir: %w", abs, err)
		}
		f, err := fsx.OpenPrivate(abs)
		if err != nil {
			return nil, fmt.Errorf("open index %s: %w", abs, err)
		}
		if sfi, statErr := f.Stat(); statErr == nil && sfi.Size() > 0 {
			exists = true
		}
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("open index %s: close new file: %w", abs, err)
		}
	}

	dsn := buildDSN(abs, false)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open index %s: %w", abs, err)
	}
	sqlDB.SetMaxOpenConns(1)

	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("open index %s: ping: %w", abs, err)
	}
	if !exists {
		if err := initSchema(ctx, sqlDB); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("open index %s: %w", abs, err)
		}
	} else if err := checkSchemaVersion(ctx, sqlDB, abs); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("open index %s: chmod: %w", abs, err)
	}
	return &DB{sql: sqlDB, path: abs}, nil
}

// OpenRead opens an existing index file in read-only mode and validates its
// schema version without modifying the file.
func OpenRead(ctx context.Context, path string) (*DB, error) {
	if path == "" {
		return nil, fmt.Errorf("open index read-only: empty path")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open index read-only %s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("open index read-only %s: abs: %w", path, err)
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("open index read-only %s: %w", abs, err)
	}

	dsn := buildDSN(abs, true)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open index read-only %s: %w", abs, err)
	}
	sqlDB.SetMaxOpenConns(1)

	if err := checkSchemaVersion(ctx, sqlDB, abs); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return &DB{sql: sqlDB, path: abs}, nil
}

func checkSchemaVersion(ctx context.Context, db *sql.DB, abs string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("open index %s: %w", abs, err)
	}
	var tableName string
	err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'meta'`).Scan(&tableName)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("open index %s: missing meta table: %w", abs, ErrNewerIndex)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("open index %s: %w", abs, ctxErr)
		}
		return fmt.Errorf("open index %s: check meta table: %w", abs, err)
	}
	var raw string
	err = db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("open index %s: missing schema_version: %w", abs, ErrNewerIndex)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("open index %s: %w", abs, ctxErr)
		}
		return fmt.Errorf("open index %s: read schema_version: %w", abs, err)
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("open index %s: unknown schema_version %q: %w", abs, raw, ErrNewerIndex)
	}
	if v > SchemaVersion {
		return fmt.Errorf("open index %s: version %d > %d: %w", abs, v, SchemaVersion, ErrNewerIndex)
	}
	if v < SchemaVersion {
		return fmt.Errorf("open index %s: version %d < %d: %w", abs, v, SchemaVersion, ErrOldIndex)
	}
	return nil
}

func buildDSN(abs string, readOnly bool) string {
	u := url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(abs),
	}
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMS))
	q.Add("_pragma", "secure_delete(1)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "recursive_triggers(1)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}
