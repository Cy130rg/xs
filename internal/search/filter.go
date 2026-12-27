package search

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/query"
	"xs/internal/rooms"
)

// Filter captures the constraints shared by search, recent, and show.
// Kind, Role, Tool, and Session are optional; empty values mean no filter.
// Role and Tool apply only to turn queries.
type Filter struct {
	Room      string
	RoomBelow bool
	AllRooms  bool
	Engine    string
	Model     string
	Since     time.Time
	Until     time.Time
	Workers   bool
	Kind      core.Kind
	Role      core.Role
	Tool      string
	Session   string
	rooms     []string
}

func invalidWhen(s string) error {
	return fmt.Errorf("invalid time %q: use e.g. 30m, 12h, 3d, 2w, or 2026-12-24", s)
}

// ParseWhen parses a --since or --until value relative to now. It accepts
// whole-number durations (30m, 12h, 3d, 2w), calendar dates (2026-12-24),
// local date-times (2026-12-24T18:30 with or without seconds), and RFC 3339.
// When end is true, a bare date resolves to the start of the next calendar day
// in now's location.
func ParseWhen(s string, now time.Time, end bool) (time.Time, error) {
	if s == "" {
		return time.Time{}, invalidWhen(s)
	}
	if len(s) >= 2 {
		units := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}
		if unit := units[s[len(s)-1]]; unit > 0 {
			num := s[:len(s)-1]
			for i := range len(num) {
				if num[i] < '0' || num[i] > '9' {
					return time.Time{}, invalidWhen(s)
				}
			}
			n, err := strconv.ParseInt(num, 10, 64)
			if err != nil || n > int64(math.MaxInt64/unit) {
				return time.Time{}, invalidWhen(s)
			}
			return now.Add(-time.Duration(n) * unit), nil
		}
	}
	loc := now.Location()
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		if end {
			t = t.AddDate(0, 0, 1)
		}
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Time{}, invalidWhen(s)
}

// Validate checks that f contains a valid combination of filter options
// without reading any file or database.
func (f Filter) Validate() error {
	if f.Room != "" && f.AllRooms {
		return fmt.Errorf("search filter: cannot combine folder and all-folders")
	}
	if !f.Since.IsZero() && !f.Until.IsZero() && !f.Since.Before(f.Until) {
		return fmt.Errorf("search filter: since (%s) must be before until (%s)", f.Since.Format(time.RFC3339), f.Until.Format(time.RFC3339))
	}
	if f.Model != "" {
		if _, err := query.NormalizeModel(f.Model); err != nil {
			return fmt.Errorf("search filter: invalid model: %w", err)
		}
	}
	if f.Kind != "" && !f.Kind.Valid() {
		return fmt.Errorf("search filter: invalid kind %q (valid: %s, %s, %s)",
			f.Kind, core.KindConversation, core.KindJob, core.KindSubagent)
	}
	if f.Role != "" && !f.Role.Valid() {
		return fmt.Errorf("search filter: invalid role %q (valid: %s, %s, %s, %s, %s)",
			f.Role, core.RoleUser, core.RoleAssistant, core.RoleToolCall, core.RoleToolResult, core.RoleHarness)
	}
	return nil
}

// WithRoom resolves f's room constraint so the returned Filter has either
// AllRooms true (with Room empty) or Room set to the full room name in db.
// When looking up a room by name, sessions are judged together with their
// parent and subagents via newJudge; rooms whose sessions are all left out are
// omitted from matches and suggestions so left-out rooms are never revealed.
func (f Filter) WithRoom(ctx context.Context, db *index.DB, dataDir, cwd string, rules []config.RoomRule, markers []string) (Filter, error) {
	if dataDir == "" || len(markers) == 0 {
		return Filter{}, fmt.Errorf("search filter with folder: empty data directory or no marker names")
	}
	if f.AllRooms && f.Room != "" {
		return Filter{}, fmt.Errorf("search filter: cannot combine folder and all-folders")
	}
	if f.AllRooms {
		return f, nil
	}
	if f.Room == "" && f.Workers {
		f.AllRooms = true
		return f, nil
	}
	if db == nil || db.SQL() == nil {
		return Filter{}, fmt.Errorf("search filter with folder: nil database")
	}
	known, err := queryStrings(ctx, db, `SELECT DISTINCT room FROM sessions WHERE worker = ? AND room != '' ORDER BY room`, boolInt(f.Workers))
	if err != nil {
		return Filter{}, err
	}
	if f.Room == "" {
		room, err := rooms.Resolve(cwd, rules)
		if err != nil {
			return Filter{}, fmt.Errorf("search filter with folder: %w", err)
		}
		f.Room = room
		f.rooms = matchingRooms(known, f.Room, f.RoomBelow)
		return f, nil
	}
	if r := f.Room; r == "." || r == ".." || strings.HasPrefix(r, "/") || strings.HasPrefix(r, "./") || strings.HasPrefix(r, "../") || strings.HasSuffix(r, "/") {
		cleaned := filepath.Clean(r)
		if !filepath.IsAbs(cleaned) {
			if cwd == "" || !filepath.IsAbs(cwd) {
				return Filter{}, fmt.Errorf("search filter with folder: cwd must be absolute for relative folder %q", r)
			}
			cleaned = filepath.Join(cwd, cleaned)
		}
		if slices.ContainsFunc(known, func(k string) bool {
			ok, err := rooms.Same(k, cleaned)
			return err == nil && ok
		}) {
			f.Room = cleaned
		} else {
			resolved, err := rooms.Resolve(cleaned, rules)
			if err != nil {
				return Filter{}, fmt.Errorf("search filter with folder: %w", err)
			}
			f.Room = resolved
		}
		f.RoomBelow = true
		f.rooms = matchingRooms(known, f.Room, true)
		return f, nil
	}

	allKnown := slices.Clone(known)
	j, err := newJudge(ctx, db, dataDir, markers)
	if err != nil {
		return Filter{}, err
	}
	checked := make(map[string]bool)
	for {
		match, sugs, err := rooms.Match(f.Room, known)
		if err != nil {
			return Filter{}, fmt.Errorf("search filter with folder: %w", err)
		}
		cands := sugs
		if match != "" {
			cands = []string{match}
		}
		if len(cands) == 0 {
			return Filter{}, fmt.Errorf("no folder called %q", f.Room)
		}
		var rejected []string
		for _, r := range cands {
			ok, seen := checked[r]
			if !seen {
				ok, err = roomPasses(ctx, db, r, f.Workers, j)
				if err != nil {
					return Filter{}, err
				}
				checked[r] = ok
			}
			if !ok {
				rejected = append(rejected, r)
			}
		}
		if len(rejected) > 0 {
			known = slices.DeleteFunc(known, func(r string) bool { return slices.Contains(rejected, r) })
			continue
		}
		if match == "" && allSameFolder(sugs) && isPlainMatch(f.Room, sugs[0]) {
			match = sugs[0]
		}
		if match != "" {
			f.Room = match
			f.rooms = matchingRooms(allKnown, f.Room, f.RoomBelow)
			return f, nil
		}
		return Filter{}, fmt.Errorf("%q is not the name of one folder; did you mean %s", f.Room, formatSuggestions(sugs))
	}
}

func formatSuggestions(sugs []string) string {
	n := min(len(sugs), 5)
	parts := make([]string, n)
	for i := range n {
		parts[i] = fmt.Sprintf("%q", sugs[i])
	}
	out := strings.Join(parts, ", ")
	if len(sugs) > 5 {
		out += fmt.Sprintf(", and %d more", len(sugs)-5)
	}
	return out
}

func roomPasses(ctx context.Context, db *index.DB, room string, workers bool, j *judge) (bool, error) {
	if j == nil {
		return false, fmt.Errorf("folder passes: nil judge")
	}
	ids, err := queryStrings(ctx, db,
		`SELECT id FROM sessions WHERE worker = ? AND room = ? ORDER BY CASE WHEN ended != '' THEN ended ELSE started END DESC, started DESC, id DESC`,
		boolInt(workers), room)
	if err != nil {
		return false, fmt.Errorf("query folder sessions: %w", err)
	}
	for _, id := range ids {
		out, err := j.leftOut(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			continue
		}
		if !out {
			return true, nil
		}
	}
	return false, nil
}

func queryStrings(ctx context.Context, db *index.DB, q string, args ...any) ([]string, error) {
	rows, err := db.SQL().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query strings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("scan string: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate strings: %w", err)
	}
	return out, nil
}

func sessionWhere(ctx context.Context, db *index.DB, f Filter) (string, []any, error) {
	return buildWhere(ctx, db, f, false)
}

func turnWhere(ctx context.Context, db *index.DB, f Filter) (string, []any, error) {
	return buildWhere(ctx, db, f, true)
}

func buildWhere(ctx context.Context, db *index.DB, f Filter, forTurns bool) (string, []any, error) {
	if err := f.Validate(); err != nil {
		return "", nil, err
	}
	if !f.AllRooms && f.Room == "" {
		return "", nil, fmt.Errorf("search filter: folder or all-folders is required")
	}
	if db == nil || db.SQL() == nil {
		return "", nil, fmt.Errorf("search filter: nil database")
	}
	if !forTurns {
		if f.Role != "" {
			return "", nil, fmt.Errorf("search filter: role filter applies only to turns")
		}
		if f.Tool != "" {
			return "", nil, fmt.Errorf("search filter: tool filter applies only to turns")
		}
	}
	conds := []string{`s.worker = ?`}
	args := []any{boolInt(f.Workers)}
	if !f.AllRooms {
		all := false
		if f.RoomBelow {
			_, _, all = roomPrefix(f.Room)
		}
		if !all {
			switch len(f.rooms) {
			case 0:
				if f.RoomBelow {
					base, prefix, _ := roomPrefix(f.Room)
					conds = append(conds, `(s.room = ? OR substr(s.room, 1, length(?)) = ?)`)
					args = append(args, base, prefix, prefix)
				} else {
					conds = append(conds, `s.room = ?`)
					args = append(args, f.Room)
				}
			case 1:
				conds = append(conds, `s.room = ?`)
				args = append(args, f.rooms[0])
			default:
				ph := strings.TrimSuffix(strings.Repeat("?,", len(f.rooms)), ",")
				conds = append(conds, `s.room IN (`+ph+`)`)
				for _, r := range f.rooms {
					args = append(args, r)
				}
			}
		}
	}
	if f.Engine != "" {
		conds = append(conds, `LOWER(s.engine) = LOWER(?)`)
		args = append(args, f.Engine)
	}
	if f.Kind != "" {
		conds = append(conds, `s.kind = ?`)
		args = append(args, string(f.Kind))
	}
	if f.Session != "" {
		conds = append(conds, `(substr(s.id, 1, length(?)) = ? OR substr(s.native_id, 1, length(?)) = ?)`)
		args = append(args, f.Session, f.Session, f.Session, f.Session)
	}
	if f.Role != "" {
		conds = append(conds, `t.role = ?`)
		args = append(args, string(f.Role))
	}
	if f.Tool != "" {
		conds = append(conds, `LOWER(t.tool) = LOWER(?)`)
		args = append(args, f.Tool)
	}
	if !f.Since.IsZero() {
		if forTurns {
			conds = append(conds, `t.time != '' AND t.time >= ?`)
		} else {
			conds = append(conds, `COALESCE(NULLIF(s.ended, ''), NULLIF(s.started, '')) >= ?`)
		}
		args = append(args, index.FormatTime(f.Since))
	}
	if !f.Until.IsZero() {
		if forTurns {
			conds = append(conds, `t.time != '' AND t.time < ?`)
		} else {
			conds = append(conds, `COALESCE(NULLIF(s.started, ''), NULLIF(s.ended, '')) < ?`)
		}
		args = append(args, index.FormatTime(f.Until))
	}
	if f.Model != "" {
		all, err := queryStrings(ctx, db, `SELECT DISTINCT model FROM turns WHERE model != '' ORDER BY model`)
		if err != nil {
			return "", nil, err
		}
		var models []any
		for _, m := range all {
			if query.MatchModel(f.Model, m) {
				models = append(models, m)
			}
		}
		if len(models) == 0 {
			conds = append(conds, `1 = 0`)
		} else {
			ph := strings.TrimSuffix(strings.Repeat("?,", len(models)), ",")
			if forTurns {
				conds = append(conds, `t.model IN (`+ph+`)`)
			} else {
				conds = append(conds, `EXISTS (SELECT 1 FROM turns t WHERE t.session_id = s.id AND t.model IN (`+ph+`))`)
			}
			args = append(args, models...)
		}
	}
	return strings.Join(conds, " AND "), args, nil
}

func roomPrefix(room string) (base, prefix string, all bool) {
	if room == "/" {
		return "/", "/", true
	}
	base = strings.TrimRight(room, "/")
	if base == "" {
		return "/", "/", true
	}
	return base, base + "/", false
}

func (f Filter) matchesRoom(room string) bool {
	if f.AllRooms {
		return true
	}
	if f.RoomBelow {
		if _, _, all := roomPrefix(f.Room); all {
			return true
		}
	}
	if len(f.rooms) > 0 {
		return slices.Contains(f.rooms, room)
	}
	if f.RoomBelow {
		base, prefix, _ := roomPrefix(f.Room)
		return room == base || strings.HasPrefix(room, prefix)
	}
	return room == f.Room
}

func matchingRooms(known []string, target string, below bool) []string {
	out := []string{target}
	for _, k := range known {
		var ok bool
		var err error
		if below {
			ok, err = rooms.Below(k, target)
		} else {
			ok, err = rooms.Same(k, target)
		}
		if err == nil && ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func allSameFolder(paths []string) bool {
	if len(paths) < 2 {
		return false
	}
	for _, p := range paths[1:] {
		ok, err := rooms.Same(paths[0], p)
		if err != nil || !ok {
			return false
		}
	}
	return true
}

func isPlainMatch(query, cand string) bool {
	m, _, err := rooms.Match(query, []string{cand})
	return err == nil && m == cand
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
