package search

import (
	"context"
	"fmt"

	"xs/internal/core"
	"xs/internal/index"
)

// RecentResult holds recent session summaries and the mandatory evidence notice.
type RecentResult struct {
	Notice   string                `json:"notice"`
	Sessions []core.SessionSummary `json:"sessions"`
}

// Recent lists recent sessions matching f, newest first, excluding left-out
// sessions (which do not count toward limit).
func Recent(ctx context.Context, db *index.DB, dataDir string, f Filter, limit int, markers []string) (RecentResult, error) {
	if limit < 1 {
		return RecentResult{}, fmt.Errorf("search recent: limit must be at least 1")
	}
	where, args, err := sessionWhere(ctx, db, f)
	if err != nil {
		return RecentResult{}, err
	}
	j, err := newJudge(ctx, db, dataDir, markers)
	if err != nil {
		return RecentResult{}, err
	}

	q := `SELECT ` + summaryColumns + ` FROM sessions s WHERE ` + where +
		` ORDER BY CASE WHEN s.ended != '' THEN s.ended ELSE s.started END = '' ASC,` +
		` CASE WHEN s.ended != '' THEN s.ended ELSE s.started END DESC, s.id ASC`
	rows, err := db.SQL().QueryContext(ctx, q, args...)
	if err != nil {
		return RecentResult{}, fmt.Errorf("search recent: %w", err)
	}
	defer func() { _ = rows.Close() }()

	sessions := []core.SessionSummary{}
	for rows.Next() {
		s, err := scanSummary(rows)
		if err != nil {
			return RecentResult{}, err
		}
		out, err := j.leftOut(ctx, s.ID.String())
		if err != nil {
			return RecentResult{}, err
		}
		if out {
			continue
		}
		sessions = append(sessions, s)
		if len(sessions) == limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return RecentResult{}, fmt.Errorf("search recent: %w", err)
	}
	return RecentResult{Notice: core.Notice, Sessions: sessions}, nil
}
