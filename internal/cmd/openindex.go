package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"xs/internal/config"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/search"
	"xs/internal/source"
)

func openIndex(ctx context.Context, f search.Filter) (*index.DB, string, search.Filter, []string, error) {
	var zero search.Filter
	cfg, paths, err := config.Load(ctx)
	if err != nil {
		return nil, "", zero, nil, err
	}
	dataDir := paths.Data
	markers := leaveout.Markers(cfg.LeaveOutMarkers)
	if _, err := leaveout.Judge(ctx, dataDir, nil, source.Placed, markers); err != nil {
		if ctx.Err() != nil {
			return nil, "", zero, nil, ctx.Err()
		}
		return nil, "", zero, nil, errors.New("the leave-out list can't be read, so nothing is shown")
	}
	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, "", zero, nil, errors.New(`nothing collected yet; run "xs setup"`)
		case errors.Is(err, index.ErrOldIndex):
			return nil, "", zero, nil, errors.New(`run "xs rebuild"`)
		case errors.Is(err, index.ErrNewerIndex):
			return nil, "", zero, nil, errors.New("this index was made by a newer xs")
		default:
			return nil, "", zero, nil, err
		}
	}
	var cwd string
	if !f.AllRooms && (f.Room != "" || (!f.Workers && f.Source == "")) {
		if cwd, err = os.Getwd(); err != nil {
			_ = db.Close()
			return nil, "", zero, nil, err
		}
	}
	f = f.WithSources(cfg.Sources)
	resolved, err := f.WithRoom(ctx, db, dataDir, cwd, cfg.Rooms, markers)
	if err != nil {
		_ = db.Close()
		return nil, "", zero, nil, err
	}
	return db, dataDir, resolved, markers, nil
}
