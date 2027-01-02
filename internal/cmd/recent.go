package cmd

import (
	"context"
	"flag"
	"fmt"

	"xs/internal/search"
)

type recentJSON struct {
	search.RecentResult
	Collected         string `json:"collected"`
	CollectUnfinished bool   `json:"collect_unfinished"`
}

// Recent lists recent sessions matching the given filters in text or --json.
func Recent(ctx context.Context, io IO, args []string) int {
	fail := func(code int, format string, a ...any) int {
		_, _ = fmt.Fprintf(io.Err, "recent: "+format+"\n", a...)
		return code
	}
	var f search.Filter
	fs := flag.NewFlagSet("recent", flag.ContinueOnError)
	if err := BindFilterFlags(fs, &f); err != nil {
		return fail(ExitFail, "%v", err)
	}
	if err := bindKindFlag(fs, &f); err != nil {
		return fail(ExitFail, "%v", err)
	}
	limit := fs.Int("limit", 20, "`N` show up to N sessions, not 20")
	asJSON := fs.Bool("json", false, "for programs: JSON")

	words, err := parseArgs(fs, args)
	if err != nil {
		return flagResult(io, "recent", fs, err)
	}
	if len(words) != 0 {
		_, _ = fmt.Fprintln(io.Err, "recent takes no words; to search for the word recent, type: xs -- recent WORDS")
		return ExitUsage
	}
	if *limit < 1 {
		return fail(ExitUsage, "limit must be at least 1")
	}
	if err := f.Validate(); err != nil {
		return fail(ExitUsage, "%v", err)
	}
	db, dataDir, f, markers, reported, err := openIndexOrSetup(ctx, io, f)
	if err != nil {
		if reported {
			return ExitFail
		}
		return fail(ExitFail, "%v", err)
	}
	defer func() { _ = db.Close() }()

	res, err := search.Recent(ctx, db, dataDir, f, *limit, markers)
	if err != nil {
		return fail(ExitFail, "%v", err)
	}
	if *asJSON {
		if err := WriteJSON(io.Out, recentJSON{RecentResult: res, Collected: collectedJSON(dataDir), CollectUnfinished: loadCollectUnfinished(dataDir)}); err != nil {
			return fail(ExitFail, "%v", err)
		}
		if len(res.Sessions) == 0 {
			return ExitFail
		}
		return ExitOK
	}
	if err := WriteNotice(io.Out); err != nil {
		return ExitFail
	}
	if err := writeCollectedLine(io.Out, dataDir, clock()); err != nil {
		return ExitFail
	}
	if len(res.Sessions) == 0 {
		if f.Source != "" && !f.HasSource(f.Source) {
			_, _ = fmt.Fprintf(io.Out, "xs: no sessions found%s\n", unknownSourceSuffix(f.Source, f.SourceNames()))
		} else {
			_, _ = fmt.Fprintln(io.Out, "xs: no sessions found")
		}
		return ExitFail
	}
	for _, s := range res.Sessions {
		if err := WriteSessionLine(io.Out, s); err != nil {
			return ExitFail
		}
	}
	return ExitOK
}
