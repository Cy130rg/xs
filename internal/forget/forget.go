package forget

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/rooms"
)

const sameSourceParentSQL = `kind = 'subagent' AND parent != '' AND substr(parent, 1, length(source)+1) = source || ':'`

// Session records id in forgotten.json, removes it and its subagents from the
// index, deletes its raw copies and state file, and cleans up leftovers and
// extra index files (never index.db-journal) under held.
func Session(ctx context.Context, held *lock.Held, dataDir string, db *index.DB, id core.SessionID) error {
	return session(ctx, held, dataDir, db, id, nil)
}

func session(ctx context.Context, held *lock.Held, dataDir string, db *index.DB, id core.SessionID, after func(string) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("forget session: %w", err)
	}
	if held == nil || dataDir == "" || db == nil || db.SQL() == nil || !id.Valid() {
		return fmt.Errorf("forget session: nil lock, invalid arg, or session id %q", id.String())
	}
	if err := forgetOne(ctx, held, dataDir, db, id, after); err != nil {
		return err
	}
	return cleanDataDir(dataDir, after)
}

func forgetOne(ctx context.Context, held *lock.Held, dataDir string, db *index.DB, id core.SessionID, after func(string) error) error {
	forgotten, err := List(ctx, dataDir)
	if err != nil {
		return err
	}
	var parent string
	err = db.SQL().QueryRowContext(ctx,
		`SELECT CASE WHEN `+sameSourceParentSQL+` THEN parent ELSE '' END FROM sessions WHERE id = ?`,
		id.String(),
	).Scan(&parent)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("forget session %q: %w", id.String(), err)
	}
	inIndex := err == nil
	if inIndex && parent != "" {
		return fmt.Errorf("forget session %q: subagent session; forget %q instead", id.String(), parent)
	}
	if !inIndex && !slices.Contains(forgotten, id) {
		st, err := raw.LoadState(ctx, dataDir, id)
		if err != nil {
			return fmt.Errorf("forget session %q: %w", id.String(), err)
		}
		if len(st.Files) == 0 {
			return fmt.Errorf("no session %q", id.String())
		}
	}
	for _, s := range []struct {
		name string
		fn   func() error
	}{
		{"list", func() error { return add(ctx, dataDir, id) }},
		{"index", func() error { return db.RemoveSession(ctx, held, id) }},
		{"raw", func() error { return raw.Remove(ctx, held, dataDir, id) }},
	} {
		if err := s.fn(); err != nil {
			return err
		}
		if after != nil {
			if err := after(s.name); err != nil {
				return err
			}
		}
	}
	return nil
}

func cleanDataDir(dataDir string, after func(string) error) error {
	root, err := os.OpenRoot(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("forget clean: %w", err)
	}
	defer func() { _ = root.Close() }()

	left, err := fsx.Leftovers(dataDir)
	if err != nil {
		return err
	}
	for _, p := range left {
		rel, rerr := filepath.Rel(dataDir, p)
		if rerr != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("forget leftover %q: %w", rel, err)
		}
		if parts := strings.Split(filepath.ToSlash(rel), "/"); len(parts) >= 4 && parts[0] == "raw" {
			stop := filepath.Join("raw", parts[1])
			for d := filepath.Dir(rel); d != stop && d != "." && d != "raw"; d = filepath.Dir(d) {
				if err := root.Remove(d); err != nil && !errors.Is(err, os.ErrNotExist) {
					break
				}
			}
		}
	}
	if after != nil {
		if err := after("leftovers"); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return fmt.Errorf("forget clean: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, index.FileName+".") {
			continue
		}
		if fi, err := root.Lstat(name); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("forget extra index %q: %w", name, err)
		}
	}
	if after != nil {
		return after("index-extra")
	}
	return nil
}

// InFolder returns sorted session IDs with a folder in session_cwds equal to
// or below dir. Subagents count as their parent; workers count.
func InFolder(ctx context.Context, db *index.DB, dir string) ([]core.SessionID, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("forget in folder: %w", err)
	}
	if db == nil || db.SQL() == nil || dir == "" || strings.ContainsRune(dir, 0) || !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("forget in folder: nil database or non-absolute path %q", dir)
	}
	dirForms := pathForms(dir, false)
	rows, err := db.SQL().QueryContext(ctx, `
		SELECT DISTINCT CASE WHEN `+sameSourceParentSQL+` THEN parent ELSE id END, session_cwds.cwd
		FROM session_cwds JOIN sessions ON sessions.id = session_cwds.session_id`)
	if err != nil {
		return nil, fmt.Errorf("forget in folder %q: %w", dir, err)
	}
	defer func() { _ = rows.Close() }()

	cwdMatch := map[string]bool{}
	var ids []core.SessionID
	for rows.Next() {
		var rawID, cwd string
		if err := rows.Scan(&rawID, &cwd); err != nil {
			return nil, fmt.Errorf("forget in folder %q: %w", dir, err)
		}
		if _, ok := cwdMatch[cwd]; !ok {
			match, err := anyBelow(pathForms(cwd, true), dirForms)
			if err != nil {
				return nil, fmt.Errorf("forget in folder %q: %w", dir, err)
			}
			cwdMatch[cwd] = match
		}
		if !cwdMatch[cwd] {
			continue
		}
		id, err := core.ParseSessionID(rawID)
		if err != nil {
			return nil, fmt.Errorf("forget in folder %q: %w", dir, err)
		}
		ids = append(ids, id)
	}
	slices.SortFunc(ids, compareID)
	return slices.Compact(ids), rows.Err()
}

// Folder finishes any sessions already in forgotten.json, forgets every
// session in InFolder, and returns how many of InFolder succeeded. Leftovers
// and extra index files are always removed at the end, even on error or when
// InFolder finds nothing.
func Folder(ctx context.Context, held *lock.Held, dataDir string, db *index.DB, dir string) (int, error) {
	return folder(ctx, held, dataDir, db, dir, nil)
}

func folder(ctx context.Context, held *lock.Held, dataDir string, db *index.DB, dir string, after func(string) error) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("forget folder: %w", err)
	}
	if held == nil || dataDir == "" || db == nil || db.SQL() == nil {
		return 0, fmt.Errorf("forget folder: nil lock, empty data dir, or nil database")
	}
	ids, err := InFolder(ctx, db, dir)
	if err != nil {
		return 0, err
	}
	listed, err := List(ctx, dataDir)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, id := range listed {
		errs = append(errs, db.RemoveSession(ctx, held, id), raw.Remove(ctx, held, dataDir, id))
	}
	if uerr := unindexedRaw(ctx, dataDir, db); uerr != nil {
		errs = append(errs, uerr)
	}
	stopped := false
	var hook func(string) error
	if after != nil {
		hook = func(step string) error {
			if err := after(step); err != nil {
				stopped = true
				return err
			}
			return nil
		}
	}
	erased := 0
	for _, id := range ids {
		if err := forgetOne(ctx, held, dataDir, db, id, hook); err != nil {
			errs = append(errs, err)
			if stopped {
				return erased, errors.Join(errs...)
			}
			continue
		}
		erased++
	}
	errs = append(errs, cleanDataDir(dataDir, hook))
	return erased, errors.Join(errs...)
}

func unindexedRaw(ctx context.Context, dataDir string, db *index.DB) error {
	rows, err := db.SQL().QueryContext(ctx, `SELECT id FROM sessions UNION SELECT parent FROM sessions WHERE `+sameSourceParentSQL)
	if err != nil {
		return fmt.Errorf("forget check raw: %w", err)
	}
	defer func() { _ = rows.Close() }()
	indexed := map[string]struct{}{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("forget check raw: %w", err)
		}
		indexed[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("forget check raw: %w", err)
	}
	items, listErr := raw.List(ctx, dataDir)
	var unindexed []string
	for _, it := range items {
		if _, ok := indexed[it.ID.String()]; !ok {
			unindexed = append(unindexed, fmt.Sprintf("%q", it.ID.String()))
		}
	}
	if len(unindexed) == 0 {
		return listErr
	}
	slices.Sort(unindexed)
	return errors.Join(listErr, fmt.Errorf("%d raw session(s) not in index cannot be placed and were left untouched (%s); run xs collect and then run this again",
		len(unindexed), strings.Join(unindexed, ", ")))
}

func pathForms(p string, withMain bool) []string {
	if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) {
		return nil
	}
	clean := filepath.Clean(p)
	resolved := rooms.ResolveLinks(clean)
	out := []string{clean}
	if resolved != clean {
		out = append(out, resolved)
	}
	if withMain {
		if main := filepath.Clean(rooms.MainCheckout(resolved)); !slices.Contains(out, main) {
			out = append(out, main)
		}
	}
	return out
}

func anyBelow(paths, ancestors []string) (bool, error) {
	for _, p := range paths {
		for _, a := range ancestors {
			below, err := rooms.Below(p, a)
			if err != nil {
				return false, err
			}
			if below {
				return true, nil
			}
		}
	}
	return false, nil
}
