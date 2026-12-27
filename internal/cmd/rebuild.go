package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"xs/internal/config"
	"xs/internal/lock"
	"xs/internal/rebuild"
)

var rebuildLockWait = 10 * time.Second

// Rebuild builds a fresh search index beside the active one from raw copies.
func Rebuild(ctx context.Context, io IO, args []string) int {
	fs := flag.NewFlagSet("rebuild", flag.ContinueOnError)
	fs.SetOutput(io.Err)
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return ExitOK
	} else if err != nil || fs.NArg() != 0 {
		if err == nil {
			_, _ = fmt.Fprintln(io.Err, "Usage: xs rebuild")
		}
		return ExitUsage
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintf(io.Err, "rebuild: %v; old index unchanged\n", err)
		return ExitFail
	}
	cfg, paths, err := config.Load(ctx)
	if err != nil {
		return fail(err)
	}
	sources, err := BuildSources(cfg)
	if err != nil {
		return fail(err)
	}
	held, err := lock.Take(ctx, paths.Data, rebuildLockWait)
	if errors.Is(err, lock.ErrBusy) {
		_, _ = fmt.Fprintln(io.Err, "rebuild: xs is busy; try again later")
		return ExitFail
	}
	if err != nil {
		return fail(err)
	}
	defer func() { _ = held.Release() }()
	err = rebuild.Run(ctx, held, cfg, sources)
	var skipped *rebuild.SkippedError
	if err == nil || errors.As(err, &skipped) {
		_, _ = fmt.Fprintln(io.Out, "xs: the index is rebuilt")
		if skipped != nil {
			_, _ = fmt.Fprintf(io.Err, "rebuild: %v\n", skipped)
			return ExitFail
		}
		return ExitOK
	}
	return fail(err)
}
