package raw

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"xs/internal/source"
)

// List returns all sessions recorded in dataDir/state/, newest first, including
// .prev-N files and regardless of whether the source still exists. An unreadable
// state file is reported alongside the readable sessions.
func List(ctx context.Context, dataDir string) ([]source.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("raw list: %w", err)
	}
	if dataDir == "" {
		return nil, fmt.Errorf("raw list: empty data dir")
	}
	stateDir := filepath.Join(dataDir, "state")
	fi, err := os.Lstat(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("raw list: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, fmt.Errorf("raw list: state path is not a directory")
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return nil, fmt.Errorf("raw list: %w", err)
	}
	var items []source.Item
	var errs []error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return items, fmt.Errorf("raw list: %w", err)
		}
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		st, err := readStateFile(dataDir, e.Name())
		if err != nil {
			errs = append(errs, fmt.Errorf("raw list %s: %w", e.Name(), err))
			continue
		}
		files := make([]source.File, len(st.Files))
		for i, fp := range st.Files {
			files[i] = source.File{Rel: fp.Rel, Size: fp.CopyLength}
		}
		items = append(items, source.Item{ID: st.ID, Files: files, Modified: st.Updated})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].Modified.Equal(items[j].Modified) {
			return items[i].Modified.After(items[j].Modified)
		}
		return items[i].ID.String() < items[j].ID.String()
	})
	return items, errors.Join(errs...)
}
