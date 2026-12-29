package cmd

import (
	"context"
	"flag"
	"fmt"

	"xs/internal/source/worker"
)

const checkSearchHint = `To search for the word "check": xs search check ...`

// Check inspects one session-format file and reports line by line what xs
// cannot use in it. It needs no settings, opens no index, takes no lock,
// writes nothing, and prints no notice.
func Check(ctx context.Context, streams IO, args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	quietFlags(fs)
	if err := fs.Parse(args); err != nil {
		code := flagResult(streams, "check", fs, err)
		if code == ExitUsage {
			_, _ = fmt.Fprintln(streams.Err, checkSearchHint)
		}
		return code
	}
	if fs.NArg() != 1 || fs.Arg(0) == "" {
		_, _ = fmt.Fprintln(streams.Err, "Usage: xs check FILE")
		_, _ = fmt.Fprintln(streams.Err, checkSearchHint)
		return ExitUsage
	}

	res, err := worker.CheckFile(ctx, fs.Arg(0))
	if err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("check: "+err.Error()))
		_, _ = fmt.Fprintln(streams.Err, checkSearchHint)
		return ExitFail
	}

	if len(res.Findings) == 0 {
		if _, err := fmt.Fprintf(streams.Out, "Nothing wrong. Lines: %d, turns: %d.\n", res.Lines, res.Turns); err != nil {
			return ExitFail
		}
		return ExitOK
	}

	limit := len(res.Findings)
	if limit > worker.MaxCheckFindings {
		limit = worker.MaxCheckFindings
	}
	for i := 0; i < limit; i++ {
		if _, err := fmt.Fprintln(streams.Out, SanitizeLine(res.Findings[i].String())); err != nil {
			return ExitFail
		}
	}
	if len(res.Findings) > limit {
		if _, err := fmt.Fprintf(streams.Out, "and %d more.\n", len(res.Findings)-limit); err != nil {
			return ExitFail
		}
	}
	return ExitFail
}
