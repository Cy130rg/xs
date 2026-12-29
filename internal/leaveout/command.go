package leaveout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"xs/internal/fsx"
	"xs/internal/lock"
	"xs/internal/rooms"
	"xs/internal/source"
)

// Exclude records dir (and its target when linked), places .xs-leave-out if none of
// the marker names is already present, and points to xs forget --folder.
func Exclude(ctx context.Context, held *lock.Held, dataDir, dir string, markers []string, out io.Writer) error {
	return exclude(ctx, held, dataDir, dir, markers, out, fsx.OpenPrivate, nil)
}

// Readmit deletes every marker name in dir itself, removes matching list entries
// (links before resolved), and verifies Judge.
func Readmit(ctx context.Context, held *lock.Held, dataDir, dir string, markers []string, out io.Writer) error {
	return readmit(ctx, held, dataDir, dir, markers, out, nil)
}

func exclude(ctx context.Context, held *lock.Held, dataDir, dir string, markers []string, out io.Writer, openMarker func(string) (*os.File, error), after func() error) error {
	clean, resolved, names, err := prepCmd(ctx, held, dataDir, dir, markers, out, "exclude")
	if err != nil {
		return err
	}
	fi, err := os.Stat(clean)
	exists := err == nil
	if errors.Is(err, os.ErrNotExist) {
		_, err = os.Lstat(clean)
	}
	if (exists && !fi.IsDir()) || (!exists && err == nil) {
		return fmt.Errorf("leaveout exclude: %q is not a folder", clean)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("leaveout exclude: stat %q: %w", clean, unwrapErr(err))
	}
	if err = runStep(after, Add(ctx, held, dataDir, resolved)); err == nil && clean != resolved {
		err = runStep(after, Add(ctx, held, dataDir, clean))
	}
	if err != nil {
		return err
	}
	if exists {
		alreadyMarked := false
		var merr error
		for _, name := range names {
			_, serr := os.Lstat(filepath.Join(resolved, name))
			if serr == nil {
				alreadyMarked = true
				merr = nil
				break
			}
			if !errors.Is(serr, os.ErrNotExist) && merr == nil {
				merr = serr
			}
		}
		if !alreadyMarked && merr == nil {
			var f *os.File
			if f, merr = openMarker(filepath.Join(resolved, MarkerName)); merr == nil {
				merr = f.Close()
			}
		}
		if merr != nil {
			_, _ = fmt.Fprintf(out, "Could not place %s in %q (%v); the left-out list alone keeps %q out.\n", MarkerName, resolved, unwrapErr(merr), clean)
		}
	} else {
		_, _ = fmt.Fprintf(out, "Folder %q does not exist (it may be a typing mistake); it stays on the left-out list.\n", clean)
	}
	if err = runStep(after, nil); err == nil {
		_, err = fmt.Fprintf(out, "Left out %q.\nSessions xs already holds from %q no longer show up. To erase them for good, run: xs forget --folder %q\n", clean, clean, clean)
	}
	return err
}

func readmit(ctx context.Context, held *lock.Held, dataDir, dir string, markers []string, out io.Writer, after func() error) error {
	clean, resolved, names, err := prepCmd(ctx, held, dataDir, dir, markers, out, "readmit")
	var list []string
	if err == nil {
		list, err = List(ctx, dataDir)
	}
	if err != nil {
		return err
	}
	var toRemove []string
	for _, name := range names {
		mp := filepath.Join(clean, name)
		fi, serr := os.Lstat(mp)
		if errors.Is(serr, os.ErrNotExist) {
			continue
		}
		if serr != nil {
			return fmt.Errorf("leaveout readmit: %q: %w", mp, unwrapErr(serr))
		}
		if !fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("leaveout readmit: %q is not an ordinary file or link", mp)
		}
		toRemove = append(toRemove, mp)
	}
	removed := false
	for _, mp := range toRemove {
		if err = runStep(after, os.Remove(mp)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("leaveout readmit: %q: %w", mp, unwrapErr(err))
		}
		removed = true
	}
	var first, last []string
	for _, e := range list {
		same, err := rooms.Same(e, resolved)
		if err != nil {
			return fmt.Errorf("leaveout readmit: %w", err)
		}
		if same {
			last = append(last, e)
			continue
		}
		same, err = rooms.Same(e, clean)
		if err != nil {
			return fmt.Errorf("leaveout readmit: %w", err)
		}
		if same {
			first = append(first, e)
			continue
		}
		same, err = rooms.Same(rooms.ResolveLinks(e), resolved)
		if err != nil {
			return fmt.Errorf("leaveout readmit: %w", err)
		}
		if same {
			first = append(first, e)
		}
	}
	for _, e := range append(first, last...) {
		if removed, err = true, runStep(after, Undo(ctx, held, dataDir, e)); err != nil {
			return err
		}
	}
	if stillOut, err := Judge(ctx, dataDir, []string{clean}, source.Placed, names); err != nil {
		return err
	} else if stillOut {
		if dirs, merr := Marked([]string{clean}, names); merr == nil && len(dirs) > 0 {
			return fmt.Errorf("leaveout readmit: %q is still left out (marked: %q; see xs leave-out --list)", clean, dirs)
		}
		return fmt.Errorf("leaveout readmit: %q is still left out (see xs leave-out --list)", clean)
	} else if !removed {
		return fmt.Errorf("leaveout readmit: %q is not left out", clean)
	}
	_, err = fmt.Fprintf(out, "Let %q in again: run xs collect to bring everything back; erased sessions stay erased. Any folder with an entry of its own, such as a git worktree, stays out: see xs leave-out --list.\n", clean)
	return err
}

func prepCmd(ctx context.Context, held *lock.Held, dataDir, dir string, markers []string, out io.Writer, op string) (string, string, []string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", nil, fmt.Errorf("leaveout %s: %w", op, err)
	} else if held == nil || dataDir == "" || out == nil || !isValidAbs(dir) {
		return "", "", nil, fmt.Errorf("leaveout %s: invalid lock, data dir, output, or path %q", op, dir)
	}
	names, err := validateMarkers(markers)
	if err != nil {
		return "", "", nil, fmt.Errorf("leaveout %s: %w", op, err)
	}
	return filepath.Clean(dir), rooms.ResolveLinks(dir), names, nil
}

func unwrapErr(err error) error {
	if pe, ok := errors.AsType[*os.PathError](err); ok {
		return pe.Err
	}
	return err
}

func runStep(after func() error, err error) error {
	if err != nil || after == nil {
		return err
	}
	return after()
}
