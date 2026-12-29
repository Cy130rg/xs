package index

import (
	"context"
	"fmt"

	"xs/internal/core"
	"xs/internal/lock"
)

// RemoveSession deletes id and any same-source subagents whose parent is id in
// a single transaction under the caller's held lock. Turns, folders, and FTS5
// entries follow via cascade and triggers. An absent id is not an error.
func (db *DB) RemoveSession(ctx context.Context, held *lock.Held, id core.SessionID) error {
	if db == nil || db.sql == nil || held == nil || !id.Valid() {
		return fmt.Errorf("remove session: nil database, nil lock, or invalid id %q", id.String())
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("remove session %q: %w", id.String(), err)
	}
	sid := id.String()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return ctxErr(ctx, fmt.Sprintf("remove session %q: begin", sid), err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM sessions WHERE id = ? OR (source = ? AND parent = ? AND kind = ?)`,
		sid, id.Source, sid, string(core.KindSubagent),
	); err != nil {
		return ctxErr(ctx, fmt.Sprintf("remove session %q: delete", sid), err)
	}
	if err := tx.Commit(); err != nil {
		return ctxErr(ctx, fmt.Sprintf("remove session %q: commit", sid), err)
	}
	return nil
}
