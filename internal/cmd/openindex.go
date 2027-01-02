package cmd

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"

	"xs/internal/ask"
	"xs/internal/config"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/search"
	"xs/internal/source"
)

var errNoIndex = errors.New(`nothing collected yet; run "xs setup"`)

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
			return nil, "", zero, nil, errNoIndex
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

func bothTerminals(std IO) bool {
	in, ok := std.In.(*os.File)
	return ok && isTerminal(in) && isTerminal(std.Out)
}

func offerAndRunSetup(ctx context.Context, std IO) (ran, hasIndex bool) {
	var lines *bufio.Reader
	var term *os.File
	if std.In != nil {
		lines = bufio.NewReader(std.In)
		if f, ok := std.In.(*os.File); ok && isTerminal(f) {
			term = f
		}
	}
	yes, err := ask.YesNo(std.Out, "xs isn't set up yet. Do it now? [Y/n] ", lines, term)
	if err != nil || !yes {
		return false, false
	}
	setupWithInput(ctx, std, nil, setupTimer(), lines, term)
	_, paths, err := config.Load(ctx)
	if err != nil {
		return true, false
	}
	_, err = os.Stat(filepath.Join(paths.Data, index.FileName))
	return true, err == nil
}

// openIndexOrSetup opens the index for a read command. When there is no index
// yet and both stdin and stdout are terminals, it offers to run setup first and
// retries openIndex once setup creates an index. If setup ran and left no
// index, reported is true so the caller exits 1 with no second message.
func openIndexOrSetup(ctx context.Context, std IO, f search.Filter) (*index.DB, string, search.Filter, []string, bool, error) {
	db, dataDir, resolved, markers, err := openIndex(ctx, f)
	if !errors.Is(err, errNoIndex) {
		return db, dataDir, resolved, markers, false, err
	}
	if !bothTerminals(std) {
		return nil, "", search.Filter{}, nil, false, err
	}
	ran, hasIndex := offerAndRunSetup(ctx, std)
	if !ran {
		return nil, "", search.Filter{}, nil, false, err
	}
	if !hasIndex {
		return nil, "", search.Filter{}, nil, true, errNoIndex
	}
	db, dataDir, resolved, markers, err = openIndex(ctx, f)
	if errors.Is(err, errNoIndex) {
		return nil, "", search.Filter{}, nil, true, err
	}
	return db, dataDir, resolved, markers, false, err
}

// OfferSetup offers to run setup when there is no index yet and both stdin and
// stdout are terminals. It returns true when the caller should proceed with its
// command, and false when setup ran and left no index (setup already said why).
func OfferSetup(ctx context.Context, std IO) bool {
	if !bothTerminals(std) {
		return true
	}
	cfg, paths, err := config.Load(ctx)
	if err != nil {
		return true
	}
	markers := leaveout.Markers(cfg.LeaveOutMarkers)
	if _, err := leaveout.Judge(ctx, paths.Data, nil, source.Placed, markers); err != nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(paths.Data, index.FileName)); !errors.Is(err, os.ErrNotExist) {
		return true
	}
	ran, hasIndex := offerAndRunSetup(ctx, std)
	return !ran || hasIndex
}
