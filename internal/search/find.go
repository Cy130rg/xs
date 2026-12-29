package search

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/query"
)

const (
	findFrom        = ` FROM turns_fts JOIN turns t ON t.id = turns_fts.rowid JOIN sessions s ON s.id = t.session_id WHERE turns_fts MATCH ? AND `
	findFromNoWords = ` FROM turns t JOIN sessions s ON s.id = t.session_id WHERE `

	headSnippetRunes = 200
)

func findSource(match string, args []any) (string, []any) {
	if match == "" {
		return findFromNoWords, args
	}
	return findFrom, append([]any{match}, args...)
}

func headSnippet(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut, count := 0, 0
	for i := range s {
		if count == max-1 {
			cut = i
		}
		if count == max {
			return s[:cut] + "…"
		}
		count++
	}
	return s
}

// HiddenCount records the number of matching allowed hits in one hidden source.
type HiddenCount struct {
	Source string `json:"source"`
	Hits   int    `json:"hits"`
}

// FindResult holds matching hits, the total allowed hit count, the count
// of allowed hits in other folders, and hit counts in hidden sources.
type FindResult struct {
	Notice    string        `json:"notice"`
	Hits      []core.Hit    `json:"hits"`
	Total     int           `json:"total"`
	Elsewhere int           `json:"elsewhere"`
	Hidden    []HiddenCount `json:"hidden"`
}

// Find searches the index for words matching f, returning at most limit hits
// newest first after excluding left-out sessions. When words is empty, it
// lists the newest turns matching f without querying turns_fts.
func Find(ctx context.Context, db *index.DB, dataDir, words string, f Filter, limit int, markers []string) (FindResult, error) {
	if limit < 1 {
		return FindResult{}, fmt.Errorf("search find: limit must be at least 1")
	}
	if !f.sourcesSet {
		return FindResult{}, fmt.Errorf("search filter: sources not set")
	}
	match := ""
	if words != "" {
		var err error
		if match, err = query.CompileWords(words); err != nil {
			return FindResult{}, fmt.Errorf("search find: %w", err)
		}
	}
	where, args, err := turnWhere(ctx, db, f)
	if err != nil {
		return FindResult{}, err
	}
	j, err := newJudge(ctx, db, dataDir, markers)
	if err != nil {
		return FindResult{}, err
	}
	hitIDs, total, err := findMatches(ctx, db, match, where, args, j, limit)
	if err != nil {
		return FindResult{}, err
	}
	hits := make([]core.Hit, 0, len(hitIDs))
	for _, id := range hitIDs {
		h, err := findHit(ctx, db, match, id)
		if err != nil {
			return FindResult{}, err
		}
		hits = append(hits, h)
	}
	elsewhere := 0
	if f.Room != "" && !f.AllRooms && !f.Workers {
		_, _, all := roomPrefix(f.Room)
		if !f.RoomBelow || !all {
			if elsewhere, err = findElsewhere(ctx, db, match, f, j); err != nil {
				return FindResult{}, err
			}
		}
	}
	hidden := []HiddenCount{}
	if f.Source == "" && !f.Workers {
		if hidden, err = findHidden(ctx, db, match, f, j); err != nil {
			return FindResult{}, err
		}
	}
	return FindResult{Notice: core.Notice, Hits: hits, Total: total, Elsewhere: elsewhere, Hidden: hidden}, nil
}

func findMatches(ctx context.Context, db *index.DB, match, where string, args []any, j *judge, limit int) ([]int64, int, error) {
	from, qArgs := findSource(match, args)
	q := `SELECT t.id, t.session_id` + from + `(` + where + `) ORDER BY t.time = '' ASC, t.time DESC, s.id ASC, t.seq DESC`
	rows, err := db.SQL().QueryContext(ctx, q, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("search find: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var hitIDs []int64
	total := 0
	for rows.Next() {
		var id int64
		var sid string
		if err := rows.Scan(&id, &sid); err != nil {
			return nil, 0, fmt.Errorf("search find: %w", err)
		}
		out, err := j.leftOut(ctx, sid)
		if err != nil {
			return nil, 0, err
		}
		if out {
			continue
		}
		total++
		if len(hitIDs) < limit {
			hitIDs = append(hitIDs, id)
		}
	}
	return hitIDs, total, rows.Err()
}

func findHit(ctx context.Context, db *index.DB, match string, turnID int64) (core.Hit, error) {
	snipExpr, idCond := `snippet(turns_fts, 0, '', '', '…', 24)`, `turns_fts.rowid = ?`
	if match == "" {
		snipExpr, idCond = `t.text`, `t.id = ?`
	}
	from, qArgs := findSource(match, []any{turnID})
	q := `SELECT ` + summaryColumns + `, t.seq, t.time, t.role, t.tool, t.model, ` + snipExpr + from + idCond
	rows, err := db.SQL().QueryContext(ctx, q, qArgs...)
	if err != nil {
		return core.Hit{}, fmt.Errorf("search find hit: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return core.Hit{}, fmt.Errorf("search find hit: %w", err)
		}
		return core.Hit{}, fmt.Errorf("search find hit: turn %d not found", turnID)
	}
	var h core.Hit
	var timeStr, role string
	sess, err := scanSummary(rows, &h.Seq, &timeStr, &role, &h.Tool, &h.Model, &h.Snippet)
	if err != nil {
		return core.Hit{}, err
	}
	if match == "" {
		h.Snippet = headSnippet(h.Snippet, headSnippetRunes)
	}
	if h.Time, err = index.ParseTime(timeStr); err != nil {
		return core.Hit{}, fmt.Errorf("search find hit time: %w", err)
	}
	h.Session, h.Role, h.Untrusted = sess, core.ParseRole(role), sess.Untrusted
	return h, rows.Err()
}

func findElsewhere(ctx context.Context, db *index.DB, match string, f Filter, j *judge) (int, error) {
	all := f
	all.Room, all.RoomBelow, all.AllRooms, all.rooms = "", false, true, nil
	where, args, err := turnWhere(ctx, db, all)
	if err != nil {
		return 0, err
	}
	from, qArgs := findSource(match, args)
	q := `SELECT t.session_id, s.room, COUNT(*)` + from + `(` + where + `) GROUP BY t.session_id, s.room`
	rows, err := db.SQL().QueryContext(ctx, q, qArgs...)
	if err != nil {
		return 0, fmt.Errorf("search find elsewhere: %w", err)
	}
	defer func() { _ = rows.Close() }()
	total := 0
	for rows.Next() {
		var sid, room string
		var n int
		if err := rows.Scan(&sid, &room, &n); err != nil {
			return 0, fmt.Errorf("search find elsewhere: %w", err)
		}
		if f.matchesRoom(room) {
			continue
		}
		out, err := j.leftOut(ctx, sid)
		if err != nil {
			return 0, err
		}
		if !out {
			total += n
		}
	}
	return total, rows.Err()
}

func findHidden(ctx context.Context, db *index.DB, match string, f Filter, j *judge) ([]HiddenCount, error) {
	where, args, err := hiddenTurnWhere(ctx, db, f)
	if err != nil {
		return nil, err
	}
	from, qArgs := findSource(match, args)
	q := `SELECT t.session_id, s.source, COUNT(*)` + from + `(` + where + `) GROUP BY t.session_id, s.source`
	rows, err := db.SQL().QueryContext(ctx, q, qArgs...)
	if err != nil {
		return nil, fmt.Errorf("search find hidden: %w", err)
	}
	defer func() { _ = rows.Close() }()
	counts := make(map[string]int)
	for rows.Next() {
		var sid, src string
		var n int
		if err := rows.Scan(&sid, &src, &n); err != nil {
			return nil, fmt.Errorf("search find hidden: %w", err)
		}
		out, err := j.leftOut(ctx, sid)
		if err != nil {
			return nil, err
		}
		if !out {
			counts[src] += n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]HiddenCount, 0, len(counts))
	for src, n := range counts {
		if n > 0 {
			out = append(out, HiddenCount{Source: src, Hits: n})
		}
	}
	slices.SortFunc(out, func(a, b HiddenCount) int {
		return strings.Compare(a.Source, b.Source)
	})
	return out, nil
}
