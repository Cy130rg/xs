package rebuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/forget"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/rooms"
	"xs/internal/scrub"
	"xs/internal/source"
)

// SkippedError reports unreadable items; its text has only quoted IDs and the unknown count.
type SkippedError struct {
	IDs     []core.SessionID
	Unknown int
}

// Error formats the skipped IDs and unknown count without leaking file paths.
func (e *SkippedError) Error() string {
	var parts []string
	if e != nil && len(e.IDs) > 0 {
		q := make([]string, len(e.IDs))
		for i, id := range e.IDs {
			q[i] = fmt.Sprintf("%q", id.String())
		}
		parts = append(parts, "unreadable sessions: "+strings.Join(q, ", "))
	}
	if e != nil && e.Unknown > 0 {
		parts = append(parts, fmt.Sprintf("%d unreadable %s", e.Unknown, map[bool]string{true: "item", false: "items"}[e.Unknown == 1]))
	}
	if len(parts) == 0 {
		return "rebuild skipped nothing"
	}
	return "rebuild skipped " + strings.Join(parts, "; ")
}

// Sessions parses it from raw storage, resolves empty rooms from cwd, and scrubs all text.
func Sessions(ctx context.Context, cfg config.Config, secrets []string, src source.Source, it source.Item) ([]core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("rebuild sessions: %w", err)
	}
	if cfg.DataDir == "" || src == nil {
		return nil, errors.New("rebuild sessions: empty data dir or nil source")
	}
	sessions, err := src.Parse(ctx, it, raw.Open(cfg.DataDir, it.ID))
	if err != nil {
		return nil, fmt.Errorf("rebuild sessions %s: %w", it.ID, err)
	}
	for i := range sessions {
		if s := &sessions[i]; s.Room == "" && s.Cwd != "" {
			dir := s.Cwd
			if steps := config.Follow(cfg.Moved, dir); len(steps) > 0 {
				dir = steps[len(steps)-1]
			}
			if s.Room, err = rooms.Resolve(dir, cfg.Rooms); err != nil {
				return nil, fmt.Errorf("rebuild sessions %s: %w", s.ID, err)
			}
		} else if s.Room == "" && i > 0 {
			s.Room = sessions[0].Room
		}
	}
	for i := range sessions {
		if err = scrubSession(&sessions[i], secrets); err != nil {
			return nil, fmt.Errorf("rebuild sessions %s: %w", sessions[i].ID, err)
		}
	}
	return sessions, nil
}

// Run builds a fresh index beside the existing one under held and swaps it into place.
func Run(ctx context.Context, held *lock.Held, cfg config.Config, sources []source.Source) error {
	return run(ctx, held, cfg, sources, nil)
}

func run(ctx context.Context, held *lock.Held, cfg config.Config, sources []source.Source, after func(string) error) error {
	if held == nil || cfg.DataDir == "" {
		return errors.New("rebuild: nil lock or empty data dir")
	}
	secrets, err := scrub.LoadSecrets(ctx, cfg.SecretFiles)
	var forgotten []core.SessionID
	if err == nil {
		forgotten, err = forget.List(ctx, cfg.DataDir)
	}
	if err == nil {
		_, err = leaveout.List(ctx, cfg.DataDir)
	}
	if err != nil {
		return fmt.Errorf("rebuild: %w", err)
	}
	items, listErr := raw.List(ctx, cfg.DataDir)
	if listErr != nil && len(items) == 0 {
		return fmt.Errorf("rebuild: %w", listErr)
	}
	stopped, swapped := false, false
	stop := func(name string, err error) error {
		if err != nil {
			return fmt.Errorf("rebuild: %w", err)
		}
		if after != nil {
			err = after(name)
			stopped = err != nil
		}
		return err
	}
	oldPath, newPath := filepath.Join(cfg.DataDir, index.FileName), filepath.Join(cfg.DataDir, index.FileName+".new")
	if fi, err := os.Lstat(oldPath); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
		if oldDB, err := index.Open(ctx, oldPath); err == nil {
			_ = oldDB.Close()
		}
	}
	if err = stop("settle", nil); err != nil {
		return err
	}
	if err = stop("clean-before", removeDotFiles(cfg.DataDir)); err != nil {
		return err
	}
	var db *index.DB
	defer func() {
		_ = db.Close()
		if !swapped && !stopped {
			_ = removeDotFiles(cfg.DataDir)
		}
	}()
	if db, err = index.Open(ctx, newPath); err != nil {
		return fmt.Errorf("rebuild: %w", err)
	}
	skipped := SkippedError{Unknown: map[bool]int{true: 1}[listErr != nil]}
	for i, it := range items {
		if err = ctx.Err(); err != nil {
			return fmt.Errorf("rebuild: %w", err)
		}
		if slices.Contains(forgotten, it.ID) {
			continue
		}
		si := slices.IndexFunc(sources, func(s source.Source) bool { return s != nil && s.Name() == it.ID.Source })
		if si < 0 {
			skipped.Unknown++
			continue
		}
		if err = stop(fmt.Sprintf("item:%d", i), writeItem(ctx, held, cfg, secrets, db, sources[si], it, &skipped)); err != nil {
			return err
		}
	}
	if err = stop("close-new", db.Close()); err != nil {
		return err
	}
	if err = stop("remove-sidecars", removeRegular(oldPath+"-journal", oldPath+"-wal", oldPath+"-shm")); err != nil {
		return err
	}
	if err = ctx.Err(); err == nil {
		err = os.Rename(newPath, oldPath)
	}
	if err = stop("rename", err); err != nil {
		return err
	}
	swapped = true
	// After the rename the new index is live; ignore cleanup errors (next rebuild removes them).
	_ = removeDotFiles(cfg.DataDir)
	left, _ := fsx.Leftovers(cfg.DataDir)
	_ = removeRegular(left...)
	if err = stop("clean-after", nil); err != nil {
		return err
	}
	if len(skipped.IDs) > 0 || skipped.Unknown > 0 {
		slices.SortFunc(skipped.IDs, func(a, b core.SessionID) int { return strings.Compare(a.String(), b.String()) })
		return &skipped
	}
	return nil
}

var errFolders, errSessions = errors.New("unreadable folders"), errors.New("unreadable sessions")

// ItemOutcome reports what Item did with a session.
type ItemOutcome int

const (
	// ItemIndexed means the session was indexed (or Item returned an error).
	ItemIndexed ItemOutcome = iota
	// ItemLeftOut means the session was left out for a reason other than a missing main file alone.
	ItemLeftOut
	// ItemMainGoneLeftOut means the session was left out only because its main conversation file is gone and the leave-out list is non-empty.
	ItemMainGoneLeftOut
)

// Item writes or removes it in db under held from raw copies and any left-out note,
// reporting what it did with the session.
func Item(ctx context.Context, held *lock.Held, cfg config.Config, secrets []string, db *index.DB, src source.Source, it source.Item) (ItemOutcome, error) {
	if err := ctx.Err(); err != nil {
		return ItemIndexed, fmt.Errorf("rebuild item: %w", err)
	}
	if held == nil || cfg.DataDir == "" || db == nil || db.SQL() == nil || src == nil || !it.ID.Valid() {
		return ItemIndexed, errors.New("rebuild item: nil lock, database, source, empty data dir, or invalid session id")
	}
	cwds, placement, err := src.Cwds(ctx, it, raw.Open(cfg.DataDir, it.ID))
	var marked []string
	if err == nil {
		var st raw.State
		if st, err = raw.LoadState(ctx, cfg.DataDir, it.ID); err == nil {
			if st.LeftOut != nil {
				if st.LeftOut.Unplaced {
					placement = source.Unplaced
				}
				cwds = append(slices.Clone(cwds), st.LeftOut.Cwds...)
			}
			marked, err = leaveout.Marked(cwds, leaveout.Markers(cfg.LeaveOutMarkers))
		}
	}
	if err != nil {
		return ItemIndexed, fmt.Errorf("%w: %w", errFolders, err)
	}
	for _, dir := range marked {
		if err = leaveout.Add(ctx, held, cfg.DataDir, dir); err != nil {
			return ItemIndexed, err
		}
	}
	markers := leaveout.Markers(cfg.LeaveOutMarkers)
	if leftOut, err := leaveout.Judge(ctx, cfg.DataDir, cwds, placement, markers); err != nil {
		return ItemIndexed, err
	} else if leftOut {
		outcome := ItemLeftOut
		if placement == source.MainGone {
			placedOut, perr := leaveout.Judge(ctx, cfg.DataDir, cwds, source.Placed, markers)
			if perr != nil {
				return ItemIndexed, perr
			}
			if !placedOut {
				outcome = ItemMainGoneLeftOut
			}
		}
		if err = db.RemoveSession(ctx, held, it.ID); err != nil || placement != source.Placed || len(cwds) == 0 {
			if err != nil {
				return ItemIndexed, err
			}
			return outcome, nil
		}
		for _, c := range cwds {
			if out, err := scrubText(c, secrets); err != nil || out != c {
				if err != nil {
					return ItemIndexed, err
				}
				return outcome, nil
			}
		}
		err = db.WriteSession(ctx, held, core.Session{ID: it.ID, Kind: core.KindConversation, Worker: slices.ContainsFunc(cfg.Sources, func(sc config.Source) bool { return sc.Name == it.ID.Source && sc.Worker }), Cwds: cwds})
		if err != nil {
			return ItemIndexed, err
		}
		return outcome, nil
	}
	sessions, err := Sessions(ctx, cfg, secrets, src, it)
	if err != nil {
		return ItemIndexed, fmt.Errorf("%w: %w", errSessions, err)
	}
	for _, s := range sessions {
		if err = db.WriteSession(ctx, held, s); err != nil {
			return ItemIndexed, err
		}
	}
	return ItemIndexed, nil
}

func writeItem(ctx context.Context, held *lock.Held, cfg config.Config, secrets []string, db *index.DB, src source.Source, it source.Item, skipped *SkippedError) error {
	_, err := Item(ctx, held, cfg, secrets, db, src, it)
	if errors.Is(err, errFolders) {
		skipped.Unknown++
	} else if errors.Is(err, errSessions) {
		skipped.IDs = append(skipped.IDs, it.ID)
	} else {
		return err
	}
	return ctx.Err()
}

func scrubSession(s *core.Session, secrets []string) error {
	fields := []*string{&s.Engine, &s.Room, &s.Cwd, &s.Title}
	for i := range s.Cwds {
		fields = append(fields, &s.Cwds[i])
	}
	guess := []*string{&s.Title}
	for i := range s.Turns {
		t := &s.Turns[i]
		fields = append(fields, &t.Tool, &t.Model, &t.Cwd, &t.Branch, &t.Text)
		guess = append(guess, &t.Text)
	}
	var err error
	for _, p := range fields {
		if *p, err = scrubText(*p, secrets); err != nil {
			return err
		}
	}
	for _, p := range guess {
		if *p, err = scrub.Guess(*p); err != nil {
			return err
		}
	}
	return nil
}

func scrubText(s string, secrets []string) (string, error) {
	b, err := scrub.Known([]byte(s))
	if err == nil {
		b, err = scrub.Secrets(b, secrets)
	}
	return string(b), err
}

// Clean deletes leftover index.db.new files (and their SQLite sidecars) and
// temporary files found by fsx.Leftovers under dataDir. Only ordinary files
// are removed; other files starting with index.db. are left untouched.
func Clean(dataDir string) error {
	if dataDir == "" {
		return errors.New("rebuild clean: empty data dir")
	}
	newBase := filepath.Join(dataDir, index.FileName+".new")
	paths := []string{
		newBase,
		newBase + "-journal",
		newBase + "-wal",
		newBase + "-shm",
	}
	left, err := fsx.Leftovers(dataDir)
	paths = append(paths, left...)
	for _, p := range paths {
		fi, statErr := os.Lstat(p)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			err = errors.Join(err, fmt.Errorf("rebuild remove %q: %w", p, statErr))
			continue
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		if rmErr := os.Remove(p); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("rebuild remove %q: %w", p, rmErr))
		}
	}
	return err
}

func removeDotFiles(dataDir string) error {
	entries, err := os.ReadDir(dataDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("rebuild clean: %w", err)
	}
	var paths []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), index.FileName+".") {
			paths = append(paths, filepath.Join(dataDir, e.Name()))
		}
	}
	return removeRegular(paths...)
}

func removeRegular(paths ...string) error {
	for _, p := range paths {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("rebuild remove %q: %w", p, err)
			}
		}
	}
	return nil
}
