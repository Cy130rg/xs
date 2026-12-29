package search

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/source"
)

const summaryColumns = `s.source, s.native_id, s.engine, s.room, s.cwd, s.title, s.kind, s.worker, s.finished, s.started, s.ended, (SELECT COUNT(*) FROM turns WHERE session_id = s.id)`

type judgeGroup struct {
	cwds     []string
	unplaced bool
	hasMain  bool
}

func (g *judgeGroup) placement() source.Placement {
	if g.unplaced {
		return source.Unplaced
	}
	if !g.hasMain {
		return source.MainGone
	}
	return source.Placed
}

type judge struct {
	dataDir string
	markers []string
	byID    map[string]*judgeGroup
	cache   map[string]bool
	judgeFn func(context.Context, string, []string, source.Placement, []string) (bool, error)
}

func newJudge(ctx context.Context, db *index.DB, dataDir string, markers []string) (*judge, error) {
	if db == nil || db.SQL() == nil || dataDir == "" || len(markers) == 0 {
		return nil, fmt.Errorf("search judge: nil database, empty data directory, or no marker names")
	}
	rows, err := db.SQL().QueryContext(ctx, `SELECT s.id, s.parent, s.kind, s.unplaced, c.cwd FROM sessions s LEFT JOIN session_cwds c ON c.session_id = s.id`)
	if err != nil {
		return nil, fmt.Errorf("search judge: %w", err)
	}
	defer func() { _ = rows.Close() }()

	groups := make(map[string]*judgeGroup)
	byID := make(map[string]*judgeGroup)
	for rows.Next() {
		var id, parent, kind string
		var unplaced int
		var cwd sql.NullString
		if err := rows.Scan(&id, &parent, &kind, &unplaced, &cwd); err != nil {
			return nil, fmt.Errorf("search judge: %w", err)
		}
		isSub := kind == string(core.KindSubagent) && parent != ""
		key := id
		if isSub {
			key = parent
		}
		g := groups[key]
		if g == nil {
			g = &judgeGroup{}
			groups[key] = g
		}
		if !isSub {
			g.hasMain = true
		}
		if unplaced != 0 {
			g.unplaced = true
		}
		if cwd.Valid && cwd.String != "" {
			g.cwds = append(g.cwds, cwd.String)
		}
		byID[id] = g
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search judge: %w", err)
	}
	for _, g := range groups {
		slices.Sort(g.cwds)
		g.cwds = slices.Compact(g.cwds)
	}
	return &judge{dataDir: dataDir, markers: slices.Clone(markers), byID: byID, cache: make(map[string]bool), judgeFn: leaveout.Judge}, nil
}

func (j *judge) leftOut(ctx context.Context, id string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, fmt.Errorf("search left-out: %w", err)
	}
	g, ok := j.byID[id]
	if !ok {
		return true, nil
	}
	p := g.placement()
	key := fmt.Sprintf("%d\x00%s", p, strings.Join(g.cwds, "\x00"))
	if out, cached := j.cache[key]; cached {
		return out, nil
	}
	out, err := j.judgeFn(ctx, j.dataDir, g.cwds, p, j.markers)
	if err != nil {
		return true, err
	}
	j.cache[key] = out
	return out, nil
}

// NamedByParent returns the sorted IDs of sessions in db whose parent is
// parentID and that are not left out according to newJudge.
func NamedByParent(ctx context.Context, db *index.DB, dataDir, parentID string, markers []string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("search named by parent: %w", err)
	}
	if db == nil || db.SQL() == nil || dataDir == "" || parentID == "" || len(markers) == 0 {
		return nil, fmt.Errorf("search named by parent: nil database, empty argument, or no marker names")
	}
	rows, err := db.SQL().QueryContext(ctx, `SELECT id FROM sessions WHERE parent = ? ORDER BY id ASC`, parentID)
	if err != nil {
		return nil, fmt.Errorf("search named by parent: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var raw []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("search named by parent: %w", err)
		}
		raw = append(raw, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search named by parent: %w", err)
	}
	_ = rows.Close()
	if len(raw) == 0 {
		return nil, nil
	}
	j, err := newJudge(ctx, db, dataDir, markers)
	if err != nil {
		return nil, err
	}
	var kept []string
	for _, id := range raw {
		out, err := j.leftOut(ctx, id)
		if err != nil {
			return nil, err
		}
		if !out {
			kept = append(kept, id)
		}
	}
	return kept, nil
}

func scanSummary(rows *sql.Rows, extra ...any) (core.SessionSummary, error) {
	if rows == nil {
		return core.SessionSummary{}, fmt.Errorf("scan summary: nil rows")
	}
	var s core.SessionSummary
	var kind, startedStr, ended string
	var worker, finished int
	dest := append([]any{
		&s.ID.Source, &s.ID.Native, &s.Engine, &s.Room, &s.Cwd, &s.Title,
		&kind, &worker, &finished, &startedStr, &ended, &s.TurnCount,
	}, extra...)
	if err := rows.Scan(dest...); err != nil {
		return core.SessionSummary{}, fmt.Errorf("scan summary: %w", err)
	}
	var err error
	if s.Started, err = index.ParseTime(startedStr); err != nil {
		return core.SessionSummary{}, fmt.Errorf("scan summary started: %w", err)
	}
	if s.Ended, err = index.ParseTime(ended); err != nil {
		return core.SessionSummary{}, fmt.Errorf("scan summary ended: %w", err)
	}
	s.Kind, s.Worker, s.Untrusted, s.Finished = core.Kind(kind), worker != 0, worker != 0, finished != 0
	return s, nil
}
