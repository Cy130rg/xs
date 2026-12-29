package collect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/forget"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/rebuild"
	"xs/internal/scrub"
	"xs/internal/source"
)

// Report summarizes one collect pass. Done and Failed keys hold no session id
// and no path. Complete is true when Run finished without error and every
// source's own folder could be listed. MainGoneLeftOut counts sessions left out
// only because their main conversation file is gone and at least one folder is
// on the leave-out list. Gone holds configured source folders that disappeared
// after sessions were indexed. Details holds one entry for each error from
// listing a source or copying a session.
type Report struct {
	Done            map[string]int
	Failed          map[string]int
	MainGoneLeftOut int
	Complete        bool
	Gone            []string
	Details         []string
}

type run struct {
	held       *lock.Held
	cfg        config.Config
	sources    []source.Source
	secrets    []string
	forgotten  []core.SessionID
	mem        memory
	db         *index.DB
	rep        Report
	mainGone   map[string]bool
	incomplete bool
	after      func(string) error // stops a test between two steps
}

// Run collects new sessions from sources, scrubs, indexes, and packs quiet copies under held as of now.
func Run(ctx context.Context, held *lock.Held, cfg config.Config, sources []source.Source, now time.Time) (Report, error) {
	return (&run{held: held, cfg: cfg, sources: sources}).all(ctx, now)
}

func (r *run) all(ctx context.Context, now time.Time) (_ Report, err error) {
	r.rep = Report{Done: map[string]int{}, Failed: map[string]int{}}
	r.mainGone = map[string]bool{}
	if r.held == nil || r.cfg.DataDir == "" {
		return r.rep, errors.New("collect: nil lock or empty data dir")
	}
	if r.secrets, err = scrub.LoadSecrets(ctx, r.cfg.SecretFiles); err != nil {
		if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			return r.rep, errors.Join(ctx.Err(), fmt.Errorf("collect: %w", err))
		}
		return r.rep, fmt.Errorf("collect: %w", err)
	}
	if r.forgotten, err = forget.List(ctx, r.cfg.DataDir); err == nil {
		_, err = leaveout.List(ctx, r.cfg.DataDir)
	}
	if err != nil {
		return r.rep, errors.Join(ctx.Err(), errors.New("collect: can't read the forget or the leave-out list"))
	}
	r.mem = loadMemory(r.cfg.DataDir)
	if err = r.rules(ctx); err != nil {
		return r.rep, err
	}
	if r.db, err = index.Open(ctx, filepath.Join(r.cfg.DataDir, index.FileName)); err != nil {
		return r.rep, errors.Join(ctx.Err(), errors.New("collect: can't open the index, or it is old; run xs rebuild"))
	}
	defer func() { _ = r.db.Close() }()
	if err = r.markFolders(ctx); err != nil {
		return r.rep, err
	}
	for _, src := range r.sources {
		if err = r.copyNew(ctx, src); err != nil {
			return r.rep, err
		}
	}
	err = r.finish(ctx, now)
	r.rep.MainGoneLeftOut = len(r.mainGone)
	if rebuild.Clean(r.cfg.DataDir) != nil {
		r.rep.Failed["leftover files not deleted"]++
	}
	if err != nil {
		return r.rep, err
	}
	r.rep.Complete = !r.incomplete
	return r.rep, nil
}

// keepOut puts the marked folders among cwds on the leave-out list, so that they stay out when the marker is deleted.
func (r *run) keepOut(ctx context.Context, cwds []string) error {
	marked, err := leaveout.Marked(cwds, leaveout.Markers(r.cfg.LeaveOutMarkers))
	for _, dir := range marked {
		err = errors.Join(err, leaveout.Add(ctx, r.held, r.cfg.DataDir, dir))
	}
	return err
}

func (r *run) markFolders(ctx context.Context) error {
	rows, err := r.db.SQL().QueryContext(ctx, `SELECT DISTINCT cwd FROM session_cwds`)
	if err != nil {
		return errors.Join(ctx.Err(), errors.New("collect: can't read the index"))
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var dir string
		if err = rows.Scan(&dir); err != nil {
			break
		}
		if r.keepOut(ctx, []string{dir}) != nil {
			r.rep.Failed["folders not checked for a marker"]++
		}
	}
	if err = errors.Join(err, rows.Err(), ctx.Err()); err != nil {
		return errors.Join(ctx.Err(), errors.New("collect: can't read the index"))
	}
	return nil
}

// copyNew copies what is new at src. The ids are on the redo list, and saved, before any copy or note changes.
func (r *run) copyNew(ctx context.Context, src source.Source) error {
	items, err := src.List(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		r.rep.Failed[src.Name()+": source not read completely"]++
		r.rep.Details = appendDetails(r.rep.Details, err)
		if errors.Is(err, source.ErrRoot) {
			r.incomplete = true
		}
	} else if len(items) == 0 {
		if path := r.sourcePath(src.Name()); path != "" {
			if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
				has, hasErr := r.hasSource(ctx, src.Name())
				if hasErr != nil {
					return errors.Join(ctx.Err(), errors.New("collect: can't read the index"))
				}
				if has {
					r.incomplete = true
					r.rep.Failed[src.Name()+": source folder is gone"]++
					r.rep.Gone = append(r.rep.Gone, path)
					return nil
				}
			}
		}
	}
	items = slices.DeleteFunc(items, func(it source.Item) bool {
		return slices.Contains(r.forgotten, it.ID) || r.upToDate(ctx, it)
	})
	for _, it := range items {
		r.mem.Redo[it.ID.String()] = r.mem.Redo[it.ID.String()]
	}
	if len(items) > 0 && r.save() != nil {
		return errors.New("collect: can't save " + memoryFile)
	}
	for _, it := range items {
		copied, err := r.copyOne(ctx, src, it)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			r.rep.Failed[src.Name()+": sessions not copied"]++
			r.rep.Details = appendDetails(r.rep.Details, err)
		} else if copied {
			r.rep.Done[src.Name()+": copied"]++
			if r.after != nil {
				if err = r.after("copy"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (r *run) upToDate(ctx context.Context, it source.Item) bool {
	st, err := raw.LoadState(ctx, r.cfg.DataDir, it.ID)
	return err == nil && st.LeftOut == nil && len(st.Files) > 0 && st.Updated.Equal(it.Modified) &&
		!slices.ContainsFunc(it.Files, func(f source.File) bool {
			if f.Sum != "" {
				return !slices.ContainsFunc(st.Files, func(p raw.FileProgress) bool { return p.Rel == f.Rel && p.Sum == f.Sum })
			}
			if size, ok := st.Seen[f.Rel]; ok && size == f.Size {
				return false
			}
			return !slices.ContainsFunc(st.Files, func(p raw.FileProgress) bool { return p.Rel == f.Rel && p.SourceOffset == f.Size })
		})
}

func (r *run) copyOne(ctx context.Context, src source.Source, it source.Item) (bool, error) {
	st, err := raw.LoadState(ctx, r.cfg.DataDir, it.ID)
	if err != nil {
		return false, err
	}
	all := it
	all.Files = slices.Clone(it.Files)
	atSource := make(map[string]bool, len(it.Files))
	for _, f := range it.Files {
		atSource[f.Rel] = true
	}
	for _, fp := range st.Files {
		if !atSource[fp.Rel] {
			all.Files = append(all.Files, source.File{Rel: fp.Rel, Size: fp.CopyLength})
		}
	}
	rawOpen := raw.Open(r.cfg.DataDir, it.ID)
	cwds, placement, err := src.Cwds(ctx, all, func(ctx context.Context, f source.File) (io.ReadCloser, error) {
		if atSource[f.Rel] {
			return src.Open(ctx, it, f)
		}
		return rawOpen(ctx, f)
	})
	if err == nil {
		if slices.ContainsFunc(cwds, func(c string) bool { return strings.Contains(c, "[REDACTED:") }) {
			placement = source.Unplaced
		}
		err = r.keepOut(ctx, cwds)
	}
	if err != nil {
		return false, err
	}
	markers := leaveout.Markers(r.cfg.LeaveOutMarkers)
	out, err := leaveout.Judge(ctx, r.cfg.DataDir, cwds, placement, markers)
	if err == nil && out && placement == source.MainGone {
		placedOut, perr := leaveout.Judge(ctx, r.cfg.DataDir, cwds, source.Placed, markers)
		if perr != nil {
			return false, perr
		}
		if !placedOut {
			r.mainGone[it.ID.String()] = true
		}
	}
	held := len(st.Files) > 0
	switch {
	case err != nil || out && !held:
		return false, err
	case out:
		return false, raw.Note(ctx, r.held, r.cfg.DataDir, it.ID, r.placement(cwds, placement == source.Unplaced))
	case held:
		if err = raw.Note(ctx, r.held, r.cfg.DataDir, it.ID, nil); err != nil {
			return false, err
		}
	}
	return raw.Copy(ctx, r.held, r.cfg.DataDir, src, it, r.scrub)
}

// finish brings the index up to date with the copies, for what is on the redo list or has no turns
// and isn't already known empty, and packs what is quiet.
func (r *run) finish(ctx context.Context, now time.Time) error {
	items, listErr := raw.List(ctx, r.cfg.DataDir)
	if listErr != nil {
		r.rep.Failed["state files not read"]++
	}
	leftOutList, listLeftOutErr := leaveout.List(ctx, r.cfg.DataDir)
	hasLeftOut := listLeftOutErr != nil || len(leftOutList) > 0
	redo := map[string]bool{}
	empty := map[string]bool{}
	for _, it := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if slices.Contains(r.forgotten, it.ID) {
			continue
		}
		id := it.ID.String()
		again, listed := r.mem.Redo[id]
		if again && r.rewrite(ctx, it) != nil {
			r.rep.Failed[it.ID.Source+": copies not scrubbed again"]++
			redo[id] = true
			continue
		}
		si := r.sourceOf(it.ID)
		if si < 0 {
			if r.mem.Empty[id] && !listed {
				empty[id] = true
			}
		} else {
			hasTurns := r.hasTurns(ctx, it.ID)
			recheckMainGone := hasLeftOut && !r.hasMainSession(ctx, it.ID)
			switch {
			case !listed && !hasTurns && r.mem.Empty[id] && !recheckMainGone:
				empty[id] = true
			case listed || !hasTurns || recheckMainGone:
				outcome, err := rebuild.Item(ctx, r.held, r.cfg, r.secrets, r.db, r.sources[si], it)
				if err != nil {
					r.rep.Failed[it.ID.Source+": sessions not indexed"]++
					redo[id] = false
					continue
				}
				if outcome == rebuild.ItemMainGoneLeftOut {
					r.mainGone[id] = true
				}
				if outcome == rebuild.ItemIndexed && r.hasTurns(ctx, it.ID) {
					r.rep.Done[it.ID.Source+": indexed"]++
				} else if outcome == rebuild.ItemIndexed && ctx.Err() == nil {
					empty[id] = true
				}
			}
		}
		if st, err := raw.LoadState(ctx, r.cfg.DataDir, it.ID); err == nil && (!st.Packed || raw.Unfinished(r.cfg.DataDir, st)) && !it.Modified.IsZero() && now.Sub(it.Modified) >= time.Duration(r.cfg.PackAfterDays)*24*time.Hour {
			if raw.Pack(ctx, r.held, r.cfg.DataDir, it.ID) != nil {
				r.rep.Failed[it.ID.Source+": sessions not packed"]++
			} else {
				r.rep.Done[it.ID.Source+": packed"]++
			}
		}
	}
	if listErr == nil {
		r.mem.Redo = redo
		r.mem.Empty = empty
	}
	return errors.Join(ctx.Err(), r.save())
}

func (r *run) hasTurns(ctx context.Context, id core.SessionID) bool {
	var n int
	sid := id.String()
	return r.db.SQL().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM turns WHERE session_id = ? OR session_id IN (SELECT id FROM sessions WHERE source = ? AND parent = ? AND kind = ?))`,
		sid, id.Source, sid, string(core.KindSubagent),
	).Scan(&n) == nil && n == 1
}

func (r *run) hasMainSession(ctx context.Context, id core.SessionID) bool {
	var n int
	return r.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE id = ?)`, id.String()).Scan(&n) == nil && n == 1
}

func (r *run) sourcePath(name string) string {
	for _, s := range r.cfg.Sources {
		if s.Name == name {
			return s.Path
		}
	}
	return ""
}

func (r *run) hasSource(ctx context.Context, name string) (bool, error) {
	var n int
	if err := r.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE source = ?)`, name).Scan(&n); err != nil {
		return false, err
	}
	return n == 1, nil
}

func appendDetails(dst []string, err error) []string {
	if err == nil {
		return dst
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		parts := multi.Unwrap()
		if len(parts) > 0 {
			strs := make([]string, 0, len(parts))
			for _, p := range parts {
				if p != nil {
					strs = append(strs, p.Error())
				}
			}
			if len(strs) > 0 && strings.Join(strs, "\n") == err.Error() {
				for _, p := range parts {
					dst = appendDetails(dst, p)
				}
				return dst
			}
		}
	}
	return append(dst, err.Error())
}
