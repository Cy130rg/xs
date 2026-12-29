package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"

	"xs/internal/config"
	"xs/internal/forget"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
)

var forgetLockWait = 10 * time.Second

// Forget erases sessions by full ID or by --folder from raw storage and the index.
func Forget(ctx context.Context, io IO, args []string) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintf(io.Err, "forget: %v\n", err)
		return ExitFail
	}
	fs := flag.NewFlagSet("forget", flag.ContinueOnError)
	quietFlags(fs)
	folder := fs.String("folder", "", "`DIR` erase all sessions of this folder and the folders below it")
	yes := fs.Bool("yes", false, "with --folder: don't ask")
	if err := fs.Parse(args); err != nil {
		return flagResult(io, "forget", fs, err)
	}
	folderSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "folder" {
			folderSet = true
		}
	})
	pos := fs.Args()
	if (folderSet && (len(pos) > 0 || *folder == "")) || (!folderSet && (len(pos) != 1 || pos[0] == "")) {
		_, _ = fmt.Fprintln(io.Err, "Usage: xs forget ID | --folder DIR [--yes]")
		return ExitUsage
	}
	var id, dir string
	var err error
	if folderSet {
		dir, err = filepath.Abs(*folder)
	} else {
		id = pos[0]
	}
	var cfg config.Config
	var paths config.Paths
	if err == nil {
		cfg, paths, err = config.Load(ctx)
	}
	if err != nil {
		return fail(err)
	}
	held, err := lock.Take(ctx, paths.Data, forgetLockWait)
	if errors.Is(err, lock.ErrBusy) {
		_, _ = fmt.Fprintln(io.Err, "forget: xs is busy; try again later")
		return ExitFail
	}
	if err != nil {
		return fail(err)
	}
	defer func() { _ = held.Release() }()
	db, err := index.Open(ctx, filepath.Join(paths.Data, index.FileName))
	if err != nil {
		return fail(err)
	}
	if err := errors.Join(forget.Command(ctx, held, paths.Data, db, id, dir, *yes, leaveout.Markers(cfg.LeaveOutMarkers), answers(io.In), io.Out), db.Close()); err != nil {
		return fail(err)
	}
	return ExitOK
}
