package leaveout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"xs/internal/rooms"
	"xs/internal/source"
)

// MarkerName is the built-in file name that marks a folder as left out.
const MarkerName = ".xs-leave-out"

type statFunc func(string) (os.FileInfo, error)

// Markers returns the built-in marker name followed by any extra marker names
// from settings, without duplicates. The built-in name is always first and
// cannot be removed.
func Markers(extra []string) []string {
	out := make([]string, 1, 1+len(extra))
	out[0] = MarkerName
	for _, name := range extra {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func validateMarkers(markers []string) ([]string, error) {
	if len(markers) == 0 {
		return nil, errors.New("no marker names")
	}
	out := make([]string, 1, 1+len(markers))
	out[0] = MarkerName
	for _, m := range markers {
		if m == "" || m == "." || m == ".." || strings.ContainsAny(m, "/\\\x00") {
			return nil, fmt.Errorf("invalid marker name %q", m)
		}
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out, nil
}

// Judge reports whether a session touching cwds (with placement indicating how
// well its folders are known) must be left out. A source.MainGone session is
// placed by cwds only while the left-out list is empty. markers must be
// non-empty; the built-in marker name always counts in addition to any names in
// markers. Unknown or invalid placement, unreadable folders, invalid or missing
// marker names, or a damaged list count as left out. Judge never writes any file.
func Judge(ctx context.Context, dataDir string, cwds []string, placement source.Placement, markers []string) (bool, error) {
	return judge(ctx, dataDir, cwds, placement, markers, os.Lstat)
}

// Marked returns, for each folder in cwds kept out by a marker in markers (or
// the built-in marker), the marker's folder plus the written folder when it is
// not below that folder (such as a linked git worktree or symlink). markers
// must be non-empty. Marked never writes any file.
func Marked(cwds, markers []string) ([]string, error) {
	return marked(cwds, markers, os.Lstat)
}

func judge(ctx context.Context, dataDir string, cwds []string, placement source.Placement, markers []string, lstat statFunc) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, fmt.Errorf("leaveout judge: %w", err)
	}
	names, err := validateMarkers(markers)
	if err != nil {
		return true, fmt.Errorf("leaveout judge: %w", err)
	}
	kept, err := readList(dataDir)
	if err != nil {
		return true, fmt.Errorf("leaveout judge: %w", err)
	}
	switch placement {
	case source.Placed:
	case source.MainGone:
		if len(kept) > 0 {
			return true, nil
		}
	default:
		return true, nil
	}
	if len(cwds) == 0 {
		return true, nil
	}
	for _, cwd := range cwds {
		if !isValidAbs(cwd) {
			return true, nil
		}
		cands, err := candidates(filepath.Clean(cwd), lstat)
		if err != nil {
			return true, nil
		}
		for _, cand := range cands {
			for _, e := range kept {
				below, err := rooms.Below(cand, e)
				if err != nil || below {
					return true, nil
				}
			}
			if m, err := findMarker(cand, names, lstat); err != nil || m != "" {
				return true, nil
			}
		}
	}
	return false, nil
}

func marked(cwds, markers []string, lstat statFunc) ([]string, error) {
	names, err := validateMarkers(markers)
	if err != nil {
		return nil, fmt.Errorf("leaveout marked: %w", err)
	}
	var out []string
	for _, cwd := range cwds {
		if !isValidAbs(cwd) {
			continue
		}
		written := filepath.Clean(cwd)
		cands, err := candidates(written, lstat)
		if err != nil {
			return nil, fmt.Errorf("leaveout marked %s: %w", cwd, err)
		}
		var dirs []string
		for _, cand := range cands {
			m, err := findMarker(cand, names, lstat)
			if err != nil {
				return nil, fmt.Errorf("leaveout marked %s: %w", cwd, err)
			}
			if m != "" {
				dirs = append(dirs, m)
			}
		}
		if len(dirs) == 0 {
			continue
		}
		out = append(out, dirs...)
		atOrBelow := false
		for _, m := range dirs {
			below, err := rooms.Below(written, m)
			if err != nil {
				return nil, fmt.Errorf("leaveout marked %s: %w", cwd, err)
			}
			if below {
				atOrBelow = true
				break
			}
		}
		if !atOrBelow {
			out = append(out, written)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func findMarker(start string, markers []string, lstat statFunc) (string, error) {
	for dir := start; ; {
		for _, name := range markers {
			if _, err := lstat(filepath.Join(dir, name)); err == nil {
				return dir, nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}
		dir = parent
	}
}

func candidates(written string, lstat statFunc) ([]string, error) {
	resolved, err := resolvePath(written, lstat)
	if err != nil {
		return nil, err
	}
	out := []string{written}
	for _, p := range []string{resolved, filepath.Clean(rooms.MainCheckout(resolved))} {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// resolvePath resolves the links in path. Parts that no longer exist stay as
// written; a link that leads nowhere is an error, since nobody can tell where.
func resolvePath(path string, lstat statFunc) (string, error) {
	for cur, gone := path, ""; ; cur, gone = filepath.Dir(cur), filepath.Join(filepath.Base(cur), gone) {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(resolved, gone), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if _, err := lstat(cur); err == nil {
			return "", fmt.Errorf("link %q leads nowhere", cur)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
}
