package index

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"xs/internal/core"
	"xs/internal/lock"
)

const timeLayout = "2006-01-02T15:04:05.000Z"

// beforeCommitHook is used by tests to cancel a context mid-transaction.
var beforeCommitHook func()

// FormatTime formats t in fixed-width UTC ("2006-01-02T15:04:05.000Z") so text
// order matches chronological order. A zero time formats as "".
func FormatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeLayout)
}

// ParseTime parses a timestamp produced by FormatTime back into UTC. An empty
// string parses as the zero time.
func ParseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if len(s) != len(timeLayout) {
		return time.Time{}, fmt.Errorf("parse time %q: expected %s", s, timeLayout)
	}
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse time %q: %w", s, err)
	}
	return t.UTC(), nil
}

type turnRow struct {
	time    string
	role    string
	tool    string
	model   string
	cwd     string
	branch  string
	text    string
	isError int
}

type storedTurn struct {
	id  int64
	row turnRow
}

// WriteSession stores or updates s, its folders in session_cwds, and its turns
// in a single transaction under the caller's held lock. Unchanged turns are not
// rewritten and keep their row id. FTS5 entries are kept in sync by triggers.
func (db *DB) WriteSession(ctx context.Context, held *lock.Held, s core.Session) error {
	if db == nil || db.sql == nil {
		return fmt.Errorf("write session: nil database")
	}
	if held == nil {
		return fmt.Errorf("write session: nil lock")
	}
	if err := validateSession(s); err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write session %s: %w", s.ID, err)
	}

	sid := s.ID.String()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return ctxErr(ctx, fmt.Sprintf("write session %s: begin", sid), err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sessions(
			id, source, native_id, engine, room, cwd, title, parent, kind,
			worker, finished, started, ended, unplaced, skipped
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			source=excluded.source, native_id=excluded.native_id,
			engine=excluded.engine, room=excluded.room, cwd=excluded.cwd,
			title=excluded.title, parent=excluded.parent, kind=excluded.kind,
			worker=excluded.worker, finished=excluded.finished,
			started=excluded.started, ended=excluded.ended,
			unplaced=excluded.unplaced, skipped=excluded.skipped`,
		sid, s.ID.Source, s.ID.Native, s.Engine, s.Room, s.Cwd, s.Title, s.Parent,
		string(s.Kind), boolInt(s.Worker), boolInt(s.Finished),
		FormatTime(s.Started), FormatTime(s.Ended), boolInt(s.Unplaced), s.Skipped,
	); err != nil {
		return ctxErr(ctx, fmt.Sprintf("write session %s: upsert session", sid), err)
	}

	if err := syncCwds(ctx, tx, sid, s.Cwds, s.Cwd); err != nil {
		return ctxErr(ctx, fmt.Sprintf("write session %s: sync cwds", sid), err)
	}
	if err := syncTurns(ctx, tx, sid, s.Turns); err != nil {
		return ctxErr(ctx, fmt.Sprintf("write session %s: sync turns", sid), err)
	}

	if beforeCommitHook != nil {
		beforeCommitHook()
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write session %s: %w", sid, err)
	}
	if err := tx.Commit(); err != nil {
		return ctxErr(ctx, fmt.Sprintf("write session %s: commit", sid), err)
	}
	return nil
}

func validateSession(s core.Session) error {
	if !s.ID.Valid() {
		return fmt.Errorf("invalid session id %q", s.ID)
	}
	if !s.Kind.Valid() {
		return fmt.Errorf("invalid session kind %q", s.Kind)
	}
	seen := make(map[int]struct{}, len(s.Turns))
	for _, t := range s.Turns {
		if !t.Role.Valid() {
			return fmt.Errorf("turn %d: invalid role %q", t.Seq, t.Role)
		}
		if _, dup := seen[t.Seq]; dup {
			return fmt.Errorf("duplicate turn seq %d", t.Seq)
		}
		seen[t.Seq] = struct{}{}
	}
	return nil
}

func syncCwds(ctx context.Context, tx *sql.Tx, sid string, cwds []string, primary string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_cwds WHERE session_id = ?`, sid); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(cwds)+1)
	for _, cwd := range append(append([]string(nil), cwds...), primary) {
		if cwd == "" {
			continue
		}
		if _, ok := seen[cwd]; ok {
			continue
		}
		seen[cwd] = struct{}{}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO session_cwds(session_id, cwd) VALUES (?, ?)`, sid, cwd,
		); err != nil {
			return err
		}
	}
	return nil
}

func syncTurns(ctx context.Context, tx *sql.Tx, sid string, turns []core.Turn) error {
	existing, err := loadTurns(ctx, tx, sid)
	if err != nil {
		return err
	}
	for _, t := range turns {
		want := turnRow{
			time:    FormatTime(t.Time),
			role:    string(t.Role),
			tool:    t.Tool,
			model:   t.Model,
			cwd:     t.Cwd,
			branch:  t.Branch,
			text:    t.Text,
			isError: boolInt(t.IsError),
		}
		if cur, ok := existing[t.Seq]; ok {
			delete(existing, t.Seq)
			if cur.row == want {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE turns
				SET time = ?, role = ?, tool = ?, model = ?, cwd = ?, branch = ?, text = ?, is_error = ?
				WHERE id = ?`,
				want.time, want.role, want.tool, want.model, want.cwd, want.branch, want.text, want.isError, cur.id,
			); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO turns(session_id, seq, time, role, tool, model, cwd, branch, text, is_error)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sid, t.Seq, want.time, want.role, want.tool, want.model, want.cwd, want.branch, want.text, want.isError,
		); err != nil {
			return err
		}
	}
	for _, cur := range existing {
		if _, err := tx.ExecContext(ctx, `DELETE FROM turns WHERE id = ?`, cur.id); err != nil {
			return err
		}
	}
	return nil
}

func loadTurns(ctx context.Context, tx *sql.Tx, sid string) (map[int]storedTurn, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, seq, time, role, tool, model, cwd, branch, text, is_error
		FROM turns WHERE session_id = ?`, sid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int]storedTurn)
	for rows.Next() {
		var seq int
		var st storedTurn
		if err := rows.Scan(
			&st.id, &seq, &st.row.time, &st.row.role, &st.row.tool,
			&st.row.model, &st.row.cwd, &st.row.branch, &st.row.text, &st.row.isError,
		); err != nil {
			return nil, err
		}
		out[seq] = st
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func ctxErr(ctx context.Context, op string, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return fmt.Errorf("%s: %w", op, cerr)
	}
	return fmt.Errorf("%s: %w", op, err)
}
