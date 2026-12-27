package forget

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

	"xs/internal/core"
	"xs/internal/fsx"
)

const listFileName = "forgotten.json"

// List returns the IDs in forgotten.json. No file yields an empty list; an
// unreadable or damaged file returns an error.
func List(ctx context.Context, dataDir string) ([]core.SessionID, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("forget list: %w", err)
	}
	if dataDir == "" {
		return nil, fmt.Errorf("forget list: empty data dir")
	}
	f, err := fsx.OpenRegular(dataDir, listFileName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("forget list: %w", err)
	}
	data, rerr := io.ReadAll(f)
	if cerr := f.Close(); rerr != nil || cerr != nil {
		return nil, fmt.Errorf("forget list: %w", errors.Join(rerr, cerr))
	}
	var rawIDs []string
	if err := json.Unmarshal(data, &rawIDs); err != nil {
		return nil, fmt.Errorf("forget list: parse %s: %w", listFileName, err)
	}
	if rawIDs == nil {
		return nil, fmt.Errorf("forget list: parse %s: expected JSON array", listFileName)
	}
	ids := make([]core.SessionID, len(rawIDs))
	for i, s := range rawIDs {
		if ids[i], err = core.ParseSessionID(s); err != nil {
			return nil, fmt.Errorf("forget list: %w", err)
		}
	}
	slices.SortFunc(ids, compareID)
	return slices.Compact(ids), nil
}

func add(ctx context.Context, dataDir string, id core.SessionID) error {
	ids, err := List(ctx, dataDir)
	if err != nil || slices.Contains(ids, id) {
		return err
	}
	ids = append(ids, id)
	slices.SortFunc(ids, compareID)
	rawIDs := make([]string, len(ids))
	for i, x := range ids {
		rawIDs[i] = x.String()
	}
	data, err := json.MarshalIndent(rawIDs, "", "  ")
	if err != nil {
		return fmt.Errorf("forget list: %w", err)
	}
	if err := fsx.MkdirPrivate(dataDir); err != nil {
		return fmt.Errorf("forget list: %w", err)
	}
	return fsx.WriteAtomic(filepath.Join(dataDir, listFileName), func(w io.Writer) error {
		_, err := w.Write(append(data, '\n'))
		return err
	})
}

func compareID(a, b core.SessionID) int { return strings.Compare(a.String(), b.String()) }
