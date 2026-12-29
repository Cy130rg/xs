package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"
	"xs/internal/config"
	"xs/internal/leaveout"
	"xs/internal/lock"
)

var leaveOutLockWait = 10 * time.Second

// LeaveOut leaves out a folder, lists left-out folders, or lets one back in.
func LeaveOut(ctx context.Context, io IO, args []string) int {
	fs := flag.NewFlagSet("leave-out", flag.ContinueOnError)
	quietFlags(fs)
	undo, list := fs.Bool("undo", false, "let a left-out folder back in"), fs.Bool("list", false, "list left-out folders")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return writeHelp(io.Out, "leave-out", fs)
	} else if err != nil {
		return flagResult(io, "leave-out", fs, err)
	} else if (*list && (*undo || fs.NArg() != 0)) || (!*list && (fs.NArg() != 1 || fs.Arg(0) == "")) {
		_, _ = fmt.Fprintln(io.Err, "Usage: xs leave-out DIR | --undo DIR | --list")
		return ExitUsage
	}
	if err := leaveOutExec(ctx, io, *list, *undo, fs.Arg(0)); err != nil {
		_, _ = fmt.Fprintf(io.Err, "leave-out: %v\n", err)
		return ExitFail
	}
	return ExitOK
}

func leaveOutExec(ctx context.Context, io IO, list, undo bool, arg string) error {
	if cfg, paths, err := config.Load(ctx); err != nil {
		return err
	} else if list {
		dirs, err := leaveout.List(ctx, paths.Data)
		if err == nil && len(dirs) == 0 {
			_, err = fmt.Fprintln(io.Out, "No folders are left out.")
		}
		for i := 0; err == nil && i < len(dirs); i++ {
			_, err = fmt.Fprintf(io.Out, "%q\n", dirs[i])
		}
		return err
	} else if dir, err := filepath.Abs(arg); err != nil {
		return err
	} else if held, err := lock.Take(ctx, paths.Data, leaveOutLockWait); errors.Is(err, lock.ErrBusy) {
		return errors.New("xs is busy; try again later")
	} else if err != nil {
		return err
	} else {
		defer func() { _ = held.Release() }()
		markers := leaveout.Markers(cfg.LeaveOutMarkers)
		if undo {
			return leaveout.Readmit(ctx, held, paths.Data, dir, markers, io.Out)
		}
		return leaveout.Exclude(ctx, held, paths.Data, dir, markers, io.Out)
	}
}
