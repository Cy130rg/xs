package leaveout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"xs/internal/fsx"
	"xs/internal/lock"
)

const listFileName = "left-out.json"

func isValidAbs(dir string) bool {
	return dir != "" && !strings.ContainsRune(dir, 0) && filepath.IsAbs(dir)
}

func readList(dataDir string) ([]string, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("empty data directory")
	}
	f, err := fsx.OpenRegular(dataDir, listFileName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", listFileName, err)
	}
	defer func() { _ = f.Close() }()

	var dirs []string
	dec := json.NewDecoder(f)
	if err := dec.Decode(&dirs); err != nil {
		return nil, fmt.Errorf("parse %s: %w", listFileName, err)
	}
	if dirs == nil {
		return nil, fmt.Errorf("parse %s: expected JSON array", listFileName)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("parse %s: unexpected trailing data", listFileName)
	}
	for i, d := range dirs {
		if !isValidAbs(d) {
			return nil, fmt.Errorf("parse %s: entry %d must be an absolute path: %q", listFileName, i, d)
		}
		dirs[i] = filepath.Clean(d)
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), nil
}

func updateList(ctx context.Context, held *lock.Held, dataDir, dir, op string, change func([]string, string) ([]string, bool)) error {
	if held == nil {
		return fmt.Errorf("leaveout %s: nil lock", op)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("leaveout %s: %w", op, err)
	}
	if !isValidAbs(dir) {
		return fmt.Errorf("leaveout %s: path must be absolute: %q", op, dir)
	}
	list, err := readList(dataDir)
	if err != nil {
		return fmt.Errorf("leaveout %s: %w", op, err)
	}
	next, changed := change(list, filepath.Clean(dir))
	if !changed {
		return nil
	}
	if next == nil {
		next = []string{}
	}
	if err := fsx.MkdirPrivate(dataDir); err != nil {
		return fmt.Errorf("leaveout %s: %w", op, err)
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("leaveout %s: marshal %s: %w", op, listFileName, err)
	}
	data = append(data, '\n')
	if err := fsx.WriteAtomic(filepath.Join(dataDir, listFileName), func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}); err != nil {
		return fmt.Errorf("leaveout %s: %w", op, err)
	}
	return nil
}

// Add records dir (cleaned and absolute) as left out under the caller's held
// lock. Safe to call twice.
func Add(ctx context.Context, held *lock.Held, dataDir, dir string) error {
	return updateList(ctx, held, dataDir, dir, "add", func(list []string, clean string) ([]string, bool) {
		if slices.Contains(list, clean) {
			return list, false
		}
		list = append(list, clean)
		slices.Sort(list)
		return list, true
	})
}

// List returns the sorted folders recorded as left out. A missing file yields
// an empty slice; an unreadable or damaged file returns an error.
func List(ctx context.Context, dataDir string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("leaveout list: %w", err)
	}
	list, err := readList(dataDir)
	if err != nil {
		return nil, fmt.Errorf("leaveout list: %w", err)
	}
	return list, nil
}

// Undo removes exactly dir from the left-out list under the caller's held lock.
// Safe to call twice, and never touches any .xs-leave-out file.
func Undo(ctx context.Context, held *lock.Held, dataDir, dir string) error {
	return updateList(ctx, held, dataDir, dir, "undo", func(list []string, clean string) ([]string, bool) {
		idx := slices.Index(list, clean)
		if idx < 0 {
			return list, false
		}
		return slices.Delete(list, idx, idx+1), true
	})
}
