package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"syscall"
	"time"

	"xs/internal/collect"
	"xs/internal/config"
	"xs/internal/lock"
)

var (
	collectLockWait = 10 * time.Second
	isTerminal      = func(w io.Writer) bool {
		f, ok := w.(*os.File)
		if !ok || f == nil {
			return false
		}
		fi, err := f.Stat()
		if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return false
		}
		if nullInfo, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, nullInfo) {
			return false
		}
		return true
	}
)

// answers returns in if a person can answer there. A pipe or a file gives nil:
// an AI that runs xs must not give the person's "yes".
func answers(in io.Reader) io.Reader {
	if f, ok := in.(*os.File); ok && !isTerminal(f) {
		return nil
	}
	return in
}

func isSymlink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// Collect copies, scrubs, indexes, and packs sessions across configured sources.
func Collect(ctx context.Context, io IO, args []string) int {
	if helpAsked(args) {
		return writeHelp(io.Out, "collect", nil)
	}
	if len(args) != 0 {
		_, _ = fmt.Fprintln(io.Err, "Usage: xs collect")
		return ExitUsage
	}
	fail := func(what string) int { _, _ = fmt.Fprintln(io.Err, SanitizeLine(what)); return ExitFail }
	cfg, paths, err := config.Load(ctx)
	if err != nil {
		return fail("collect: " + err.Error())
	}
	held, err := lock.Take(ctx, paths.Data, collectLockWait)
	switch {
	case errors.Is(err, lock.ErrBusy):
		return fail("collect: xs is busy; try again later")
	case err != nil && isSymlink(paths.Data):
		return fail("collect: can't take the lock: the data folder is a link")
	case err != nil && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS)):
		return fail("collect: can't take the lock: no write permission in the data folder")
	case err != nil:
		return fail("collect: can't take the lock: " + err.Error())
	}
	defer func() { _ = held.Release() }()
	complete := false
	defer func() {
		if !complete {
			_ = writeCollectUnfinished(held, paths.Data)
		}
	}()
	sources, err := BuildSources(cfg)
	if err != nil {
		return fail("collect: " + err.Error())
	}
	rep, err := collect.Run(ctx, held, cfg, sources, clock())
	for _, k := range slices.Sorted(maps.Keys(rep.Done)) {
		_, _ = fmt.Fprintf(io.Out, "%s %d\n", SanitizeLine(k), rep.Done[k])
	}
	if rep.MainGoneLeftOut == 1 {
		_, _ = fmt.Fprintln(io.Out, "1 session left out: its main conversation is gone and a folder is left out, so xs can't tell whether it belongs to it")
	} else if rep.MainGoneLeftOut > 1 {
		_, _ = fmt.Fprintf(io.Out, "%d sessions left out: their main conversation is gone and a folder is left out, so xs can't tell whether they belong to it\n", rep.MainGoneLeftOut)
	}
	for _, p := range rep.Gone {
		_, _ = fmt.Fprintln(io.Err, SanitizeLine("collect: the source folder "+p+" is gone"))
	}
	for _, k := range slices.Sorted(maps.Keys(rep.Failed)) {
		_, _ = fmt.Fprintf(io.Err, "%s: %d\n", SanitizeLine(k), rep.Failed[k])
	}
	if isTerminal(io.Err) {
		for _, d := range rep.Details {
			_, _ = fmt.Fprintf(io.Err, "  | %s\n", SanitizeLine(d))
		}
	}
	if err != nil {
		return fail(err.Error())
	}
	if rep.Complete {
		if err := saveCollected(held, paths.Data, clock()); err != nil {
			return fail("collect: can't save the collect time: " + err.Error())
		}
		if err := clearCollectUnfinished(held, paths.Data); err != nil {
			return fail("collect: can't remove " + collectUnfinishedFile + ": " + err.Error())
		}
		complete = true
	}
	return map[bool]int{true: ExitFail, false: ExitOK}[len(rep.Failed) > 0]
}
