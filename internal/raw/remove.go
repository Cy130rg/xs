package raw

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"xs/internal/core"
	"xs/internal/lock"
)

// Remove deletes every file listed in id's state (plain and .zst), removes
// folders left empty up to but excluding raw/SOURCE, and deletes the state
// file last through os.OpenRoot on dataDir under held.
func Remove(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("raw remove: %w", err)
	}
	if held == nil || dataDir == "" || !id.Valid() {
		return fmt.Errorf("raw remove: nil lock, empty data dir, or invalid session id %q", id.String())
	}
	stateName := stateFileName(id)
	st, err := readStateFile(dataDir, stateName)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("raw remove %q: %w", id.String(), err)
	}
	if st.ID != id {
		return fmt.Errorf("raw remove %q: state id mismatch %q", id.String(), st.ID.String())
	}
	rels := make([]string, len(st.Files))
	for i, fp := range st.Files {
		if rels[i], err = rawRel(id, fp.Rel); err != nil {
			return fmt.Errorf("raw remove %q: %w", id.String(), err)
		}
	}
	root, err := os.OpenRoot(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("raw remove %q: %w", id.String(), err)
	}
	defer func() { _ = root.Close() }()

	for _, rel := range rels {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("raw remove %q: %w", id.String(), err)
		}
		for _, p := range []string{rel, rel + ".zst"} {
			if err := root.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("raw remove %q: %w", id.String(), err)
			}
		}
	}
	stop := filepath.Join("raw", id.Source)
	for _, rel := range rels {
		for d := filepath.Dir(rel); d != stop && d != "." && d != "raw"; d = filepath.Dir(d) {
			if err := root.Remove(d); err != nil && !errors.Is(err, os.ErrNotExist) {
				break
			}
		}
	}
	if err := root.Remove(filepath.Join("state", stateName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("raw remove %q: %w", id.String(), err)
	}
	return nil
}
