package search

import (
	"context"
	"fmt"

	"xs/internal/core"
	"xs/internal/index"
)

const showMaxCandidates = 20

// ShowResult holds the matching session (or ambiguous prefix candidates),
// worker trust status, and the mandatory evidence notice.
type ShowResult struct {
	Notice     string                `json:"notice"`
	Session    *core.Session         `json:"session,omitempty"`
	Untrusted  bool                  `json:"untrusted,omitempty"`
	Candidates []core.SessionSummary `json:"candidates,omitempty"`
	More       bool                  `json:"more,omitempty"`
}

type showCand struct {
	summary  core.SessionSummary
	parent   string
	unplaced bool
	skipped  int
}

// Show loads a session by full ID or unique prefix across sessions matching f.
// Without f.Workers, worker sessions are included too and Untrusted is true
// when the matched session is a worker's. Left-out sessions are removed first.
func Show(ctx context.Context, db *index.DB, dataDir, idPrefix string, f Filter, markers []string) (ShowResult, error) {
	if idPrefix == "" || db == nil || db.SQL() == nil || dataDir == "" {
		return ShowResult{}, fmt.Errorf("search show: empty id prefix, nil database, or empty data directory")
	}
	where, args, err := sessionWhere(ctx, db, f)
	if err != nil {
		return ShowResult{}, err
	}
	if !f.Workers {
		fw := f
		fw.Workers = true
		w1, a1, err := sessionWhere(ctx, db, fw)
		if err != nil {
			return ShowResult{}, err
		}
		where, args = "(("+where+") OR ("+w1+"))", append(args, a1...)
	}
	j, err := newJudge(ctx, db, dataDir, markers)
	if err != nil {
		return ShowResult{}, err
	}
	matched, err := showCandidates(ctx, db, j, where, args, idPrefix)
	if err != nil {
		return ShowResult{}, err
	}
	if len(matched) == 0 {
		return ShowResult{Notice: core.Notice}, nil
	}
	win, ok := showPick(matched, idPrefix)
	if !ok {
		n := min(len(matched), showMaxCandidates)
		cands := make([]core.SessionSummary, n)
		for i := range n {
			cands[i] = matched[i].summary
		}
		return ShowResult{Notice: core.Notice, Candidates: cands, More: len(matched) > showMaxCandidates}, nil
	}
	sid := win.summary.ID.String()
	cwds, err := queryStrings(ctx, db, `SELECT cwd FROM session_cwds WHERE session_id = ? ORDER BY cwd`, sid)
	if err != nil {
		return ShowResult{}, err
	}
	turns, err := showLoadTurns(ctx, db, sid)
	if err != nil {
		return ShowResult{}, err
	}
	s := win.summary
	sess := &core.Session{
		ID: s.ID, Engine: s.Engine, Room: s.Room, Cwd: s.Cwd, Title: s.Title,
		Parent: win.parent, Kind: s.Kind, Worker: s.Worker, Finished: s.Finished,
		Started: s.Started, Ended: s.Ended, Cwds: cwds,
		Unplaced: win.unplaced, Skipped: win.skipped, Turns: turns,
	}
	return ShowResult{Notice: core.Notice, Session: sess, Untrusted: sess.Worker}, nil
}

func showCandidates(ctx context.Context, db *index.DB, j *judge, where string, args []any, idPrefix string) ([]showCand, error) {
	q := `SELECT ` + summaryColumns + `, s.parent, s.unplaced, s.skipped FROM sessions s WHERE ` + where +
		` AND (substr(s.id, 1, length(?)) = ? OR substr(s.native_id, 1, length(?)) = ?)` +
		` ORDER BY CASE WHEN s.ended != '' THEN s.ended ELSE s.started END = '' ASC,` +
		` CASE WHEN s.ended != '' THEN s.ended ELSE s.started END DESC, s.id ASC`
	rows, err := db.SQL().QueryContext(ctx, q, append(args, idPrefix, idPrefix, idPrefix, idPrefix)...)
	if err != nil {
		return nil, fmt.Errorf("search show: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var raw []showCand
	for rows.Next() {
		var c showCand
		var unplaced int
		if c.summary, err = scanSummary(rows, &c.parent, &unplaced, &c.skipped); err != nil {
			return nil, err
		}
		c.unplaced = unplaced != 0
		raw = append(raw, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search show: %w", err)
	}
	_ = rows.Close()
	var matched []showCand
	for _, c := range raw {
		out, err := j.leftOut(ctx, c.summary.ID.String())
		if err != nil {
			return nil, err
		}
		if !out {
			matched = append(matched, c)
		}
	}
	return matched, nil
}

func showPick(matched []showCand, idPrefix string) (showCand, bool) {
	var whole, native, nonSub []showCand
	for _, c := range matched {
		if c.summary.ID.String() == idPrefix {
			whole = append(whole, c)
		}
		if c.summary.ID.Native == idPrefix {
			native = append(native, c)
		}
		if c.summary.Kind != core.KindSubagent {
			nonSub = append(nonSub, c)
		}
	}
	switch {
	case len(whole) == 1:
		return whole[0], true
	case len(native) == 1:
		return native[0], true
	case len(matched) == 1:
		return matched[0], true
	case len(nonSub) == 1:
		pid := nonSub[0].summary.ID.String()
		for _, c := range matched {
			if c.summary.ID.String() != pid && (c.summary.Kind != core.KindSubagent || c.parent != pid) {
				return showCand{}, false
			}
		}
		return nonSub[0], true
	}
	return showCand{}, false
}

func showLoadTurns(ctx context.Context, db *index.DB, sid string) ([]core.Turn, error) {
	rows, err := db.SQL().QueryContext(ctx,
		`SELECT seq, time, role, tool, model, cwd, branch, text, is_error FROM turns WHERE session_id = ? ORDER BY seq ASC`, sid)
	if err != nil {
		return nil, fmt.Errorf("search show turns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var turns []core.Turn
	for rows.Next() {
		var t core.Turn
		var timeStr, role string
		var isErr int
		if err := rows.Scan(&t.Seq, &timeStr, &role, &t.Tool, &t.Model, &t.Cwd, &t.Branch, &t.Text, &isErr); err != nil {
			return nil, fmt.Errorf("search show turns: %w", err)
		}
		if t.Time, err = index.ParseTime(timeStr); err != nil {
			return nil, fmt.Errorf("search show turn time: %w", err)
		}
		t.Role, t.IsError = core.Role(role), isErr != 0
		turns = append(turns, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search show turns: %w", err)
	}
	return turns, nil
}
