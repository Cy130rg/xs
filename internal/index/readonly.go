package index

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

const defaultReadOnlyBusyTimeout = 5 * time.Second

// OpenSQLiteReadOnly opens an existing SQLite database at path in read-only
// mode (mode=ro, query_only(1), no immutable) with the given busy timeout
// (defaulting to 5 seconds when busyTimeout <= 0). Symlinks at path are
// refused, path characters (?, #, %) are URI-escaped, and nothing is written.
func OpenSQLiteReadOnly(ctx context.Context, path string, busyTimeout time.Duration) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("open sqlite read-only: empty path")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open sqlite read-only %s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite read-only %s: abs: %w", path, err)
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return nil, fmt.Errorf("open sqlite read-only %s: %w", abs, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("open sqlite read-only %s: symlink is refused", abs)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("open sqlite read-only %s: not a regular file", abs)
	}

	if busyTimeout <= 0 {
		busyTimeout = defaultReadOnlyBusyTimeout
	}
	busyMS := busyTimeout.Milliseconds()
	if busyMS <= 0 {
		busyMS = 1
	}

	dsn := buildReadOnlyDSN(abs, busyMS)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite read-only %s: %w", abs, err)
	}
	sqlDB.SetMaxOpenConns(1)

	var n int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		_ = sqlDB.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("open sqlite read-only %s: %w", abs, ctxErr)
		}
		return nil, fmt.Errorf("open sqlite read-only %s: read schema: %w", abs, err)
	}
	return sqlDB, nil
}

func buildReadOnlyDSN(abs string, busyMS int64) string {
	u := url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(abs),
	}
	q := url.Values{}
	q.Add("mode", "ro")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyMS))
	q.Add("_pragma", "query_only(1)")
	u.RawQuery = q.Encode()
	return u.String()
}
