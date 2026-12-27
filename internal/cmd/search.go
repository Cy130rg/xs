package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"xs/internal/core"
	"xs/internal/query"
	"xs/internal/search"
)

type searchJSON struct {
	search.FindResult
	Collected         string `json:"collected"`
	CollectUnfinished bool   `json:"collect_unfinished"`
}

// Search runs full-text search over indexed sessions in text or --json.
// Without words, it lists the newest turns matching filters when at least one
// of --role, --tool, --session, --since, or --until is given.
func Search(ctx context.Context, io IO, args []string) int {
	fail := func(code int, format string, a ...any) int {
		_, _ = fmt.Fprintf(io.Err, "search: "+format+"\n", a...)
		return code
	}
	var f search.Filter
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(io.Err)
	if err := BindFilterFlags(fs, &f); err != nil {
		return fail(ExitFail, "%v", err)
	}
	if err := bindSearchFilterFlags(fs, &f); err != nil {
		return fail(ExitFail, "%v", err)
	}
	limit := fs.Int("limit", 20, "maximum hits to show")
	asJSON := fs.Bool("json", false, "output JSON")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(io.Err, "Usage: xs search [flags] [WORDS]")
		_, _ = fmt.Fprintln(io.Err, "Without words, at least one of --role, --tool, --session, --since, or --until is required.")
		printDefaults(fs)
	}

	words, err := parseArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	joined := strings.Join(words, " ")
	if len(words) == 0 {
		if !hasWordlessFilter(f) {
			return fail(ExitUsage, "words or one of --role, --tool, --session, --since, or --until are required")
		}
	} else if _, err := query.CompileWords(joined); err != nil {
		return fail(ExitUsage, "%v", err)
	}
	if *limit < 1 {
		return fail(ExitUsage, "limit must be at least 1")
	}
	if err := f.Validate(); err != nil {
		return fail(ExitUsage, "%v", err)
	}
	roomGiven := f.Room != ""

	db, dataDir, f, markers, err := openIndex(ctx, f)
	if err != nil {
		return fail(ExitFail, "%v", err)
	}
	defer func() { _ = db.Close() }()

	res, err := search.Find(ctx, db, dataDir, joined, f, *limit, markers)
	if err != nil {
		if errors.Is(err, query.ErrNoWords) {
			return fail(ExitUsage, "%v", err)
		}
		return fail(ExitFail, "%v", err)
	}
	if *asJSON {
		if err := WriteJSON(io.Out, searchJSON{FindResult: res, Collected: collectedJSON(dataDir), CollectUnfinished: loadCollectUnfinished(dataDir)}); err != nil {
			return fail(ExitFail, "%v", err)
		}
		if len(res.Hits) == 0 {
			return ExitFail
		}
		return ExitOK
	}
	if err := WriteNotice(io.Out); err != nil {
		return fail(ExitFail, "%v", err)
	}
	if err := writeCollectedLine(io.Out, dataDir, clock()); err != nil {
		return fail(ExitFail, "%v", err)
	}
	hint := "add -A"
	if roomGiven {
		hint = "use -A instead of --folder"
	}
	if len(res.Hits) == 0 {
		switch {
		case res.Elsewhere > 0:
			_, _ = fmt.Fprintf(io.Out, "xs: nothing here, %d %s in other folders; %s\n", res.Elsewhere, searchHitWord(res.Elsewhere), hint)
		case f.Workers:
			_, _ = fmt.Fprintln(io.Out, `xs: nothing found; -W searches only sources with "worker": true in the settings`)
		default:
			_, _ = fmt.Fprintln(io.Out, "xs: nothing found")
		}
		return ExitFail
	}
	last := ""
	for _, h := range res.Hits {
		if sid := h.Session.ID.String(); sid != last {
			if err := WriteSessionLine(io.Out, h.Session); err != nil {
				return fail(ExitFail, "%v", err)
			}
			last = sid
		}
		if err := WriteTurn(io.Out, core.Turn{Seq: h.Seq, Time: h.Time, Role: h.Role, Tool: h.Tool, Model: h.Model, Text: h.Snippet}, h.Untrusted); err != nil {
			return fail(ExitFail, "%v", err)
		}
	}
	if res.Total > len(res.Hits) {
		_, _ = fmt.Fprintf(io.Out, "xs: %d of %d hits shown; --limit shows more\n", len(res.Hits), res.Total)
	}
	if res.Elsewhere > 0 {
		_, _ = fmt.Fprintf(io.Out, "xs: %d more %s in other folders; %s\n", res.Elsewhere, searchHitWord(res.Elsewhere), hint)
	}
	return ExitOK
}

func hasWordlessFilter(f search.Filter) bool {
	return f.Role != "" || f.Tool != "" || f.Session != "" || !f.Since.IsZero() || !f.Until.IsZero()
}

func searchHitWord(n int) string {
	if n == 1 {
		return "hit"
	}
	return "hits"
}
