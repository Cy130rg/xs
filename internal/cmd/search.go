package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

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
	if err := BindFilterFlags(fs, &f); err != nil {
		return fail(ExitFail, "%v", err)
	}
	if err := bindSearchFilterFlags(fs, &f); err != nil {
		return fail(ExitFail, "%v", err)
	}
	limit := fs.Int("limit", 20, "`N` show up to N hits, not 20")
	asJSON := fs.Bool("json", false, "for programs: JSON")

	words, err := parseArgs(fs, args)
	if err != nil {
		return flagResult(io, "search", fs, err)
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

	db, dataDir, f, markers, reported, err := openIndexOrSetup(ctx, io, f)
	if err != nil {
		if reported {
			return ExitFail
		}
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
			_, _ = fmt.Fprintln(io.Out, `xs: nothing found; -W searches only sources with "unattended": true in the settings`)
		case f.Source != "" && !f.HasSource(f.Source):
			_, _ = fmt.Fprintf(io.Out, "xs: nothing found%s\n", unknownSourceSuffix(f.Source, f.SourceNames()))
		default:
			_, _ = fmt.Fprintln(io.Out, nothingFoundLine(words))
		}
		if len(res.Hidden) > 0 {
			_, _ = fmt.Fprintln(io.Out, formatHiddenLine(res.Hidden, res.Elsewhere > 0))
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
	if len(res.Hidden) > 0 {
		_, _ = fmt.Fprintln(io.Out, formatHiddenLine(res.Hidden, true))
	}
	return ExitOK
}

func formatHiddenLine(hidden []search.HiddenCount, hasOtherHits bool) string {
	total := 0
	parts := make([]string, len(hidden))
	for i, h := range hidden {
		total += h.Hits
		parts[i] = fmt.Sprintf("--source %s (%d)", SanitizeLine(h.Source), h.Hits)
	}
	more := ""
	if hasOtherHits {
		more = " more"
	}
	var list string
	switch len(parts) {
	case 1:
		list = parts[0]
	case 2:
		list = parts[0] + " or " + parts[1]
	default:
		list = strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
	}
	return fmt.Sprintf("xs: %d%s %s in hidden sources; add %s", total, more, searchHitWord(total), list)
}

func unknownSourceSuffix(name string, configured []string) string {
	safe := SanitizeLine(name)
	if len(configured) == 0 {
		return fmt.Sprintf("; the settings name no source %q", safe)
	}
	clean := make([]string, len(configured))
	for i, s := range configured {
		clean[i] = SanitizeLine(s)
	}
	return fmt.Sprintf("; the settings name no source %q (they name %s)", safe, strings.Join(clean, ", "))
}

func hasWordlessFilter(f search.Filter) bool {
	return f.Role != "" || f.Tool != "" || f.Session != "" || !f.Since.IsZero() || !f.Until.IsZero()
}

func nothingFoundLine(words []string) string {
	if len(words) == 0 {
		return "xs: nothing found"
	}
	const base = "xs: nothing found. Try fewer words, or the start of one with a star"
	if prefix := starExample(words); prefix != "" {
		return fmt.Sprintf("%s: xs -A '%s*'", base, prefix)
	}
	return base
}

func starExample(words []string) string {
	for _, w := range words {
		if w == "AND" || w == "OR" || w == "NOT" {
			continue
		}
		if !utf8.ValidString(w) {
			continue
		}
		runes := []rune(w)
		if len(runes) < 3 {
			continue
		}
		ok := true
		for _, r := range runes {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if len(runes) > 4 {
			runes = runes[:4]
		}
		return string(runes)
	}
	return ""
}

func searchHitWord(n int) string {
	if n == 1 {
		return "hit"
	}
	return "hits"
}
