package cmd

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"xs/internal/core"
	"xs/internal/search"
)

type showRef struct {
	base, spec string
	start, end int
	isRange    bool
}

// Show displays a session, a single turn with context, or a turn range across
// rooms in text or --json.
func Show(ctx context.Context, io IO, args []string) int {
	fail := func(code int, format string, a ...any) int {
		_, _ = fmt.Fprintf(io.Err, "show: "+format+"\n", a...)
		return code
	}
	jsonOut := func(res search.ShowResult, code int) int {
		if err := WriteJSON(io.Out, res); err != nil {
			return fail(ExitFail, "%v", err)
		}
		return code
	}
	var f search.Filter
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	if err := BindFilterFlags(fs, &f); err != nil {
		return fail(ExitFail, "%v", err)
	}
	ctxTurns := fs.Int("C", 3, "`N` show N turns before and after the one you name, not 3")
	asJSON := fs.Bool("json", false, "for programs: JSON")

	words, err := parseArgs(fs, args)
	if err != nil {
		return flagResult(io, "show", fs, err)
	}
	if len(words) != 1 || words[0] == "" {
		return fail(ExitUsage, "expected one session id")
	}
	if *ctxTurns < 0 {
		return fail(ExitUsage, "-C must be at least 0")
	}
	raw := words[0]
	ref, hasRef, badRange := showParseRef(raw)
	if f.Room == "" {
		f.AllRooms = true
	}
	if f.Source == "" && !f.Workers {
		f.AllSources = true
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

	res, err := search.Show(ctx, db, dataDir, raw, f, markers)
	if err != nil {
		return fail(ExitFail, "%v", err)
	}
	usedID, useRef := raw, false
	if res.Session == nil && len(res.Candidates) == 0 {
		if badRange {
			return fail(ExitUsage, "invalid turn range in %q", raw)
		}
		if hasRef {
			if res, err = search.Show(ctx, db, dataDir, ref.base, f, markers); err != nil {
				return fail(ExitFail, "%v", err)
			}
			usedID, useRef = ref.base, true
		}
	}
	if res.Session == nil && len(res.Candidates) == 0 {
		if *asJSON {
			if err := WriteJSON(io.Out, res); err != nil {
				return fail(ExitFail, "%v", err)
			}
		}
		return fail(ExitFail, "no session %q", raw)
	}
	if len(res.Candidates) > 0 {
		if *asJSON {
			return jsonOut(res, ExitFail)
		}
		if err := WriteNotice(io.Out); err != nil {
			return fail(ExitFail, "%v", err)
		}
		_, _ = fmt.Fprintf(io.Out, "xs: %q fits more than one session\n", usedID)
		for _, c := range res.Candidates {
			if err := WriteSessionLine(io.Out, c); err != nil {
				return fail(ExitFail, "%v", err)
			}
		}
		return ExitFail
	}
	s := res.Session
	summary := core.SessionSummary{
		ID: s.ID, Engine: s.Engine, Room: s.Room, Cwd: s.Cwd, Title: s.Title,
		Parent: s.Parent, Kind: s.Kind, Worker: s.Worker, Finished: s.Finished,
		Started: s.Started, Ended: s.Ended, TurnCount: len(s.Turns),
		Untrusted: res.Untrusted || s.Worker,
	}
	if useRef {
		turns, found := showSliceTurns(s.Turns, ref, *ctxTurns)
		if !found {
			_, _ = fmt.Fprintf(io.Err, "xs: no turn %s in that session\n", ref.spec)
			return ExitFail
		}
		s.Turns = turns
	}
	if *asJSON {
		return jsonOut(res, ExitOK)
	}
	if err := WriteNotice(io.Out); err != nil {
		return fail(ExitFail, "%v", err)
	}
	if err := WriteSessionLine(io.Out, summary); err != nil {
		return fail(ExitFail, "%v", err)
	}
	for _, t := range s.Turns {
		if err := WriteTurn(io.Out, t, res.Untrusted); err != nil {
			return fail(ExitFail, "%v", err)
		}
	}
	return ExitOK
}

func showParseRef(raw string) (showRef, bool, bool) {
	parseUint := func(s string) (int, bool) {
		if s == "" {
			return 0, false
		}
		for i := range len(s) {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
		}
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
	i := strings.LastIndexByte(raw, ':')
	if i <= 0 || i+1 >= len(raw) {
		return showRef{}, false, false
	}
	suf := raw[i+1:]
	if n, ok := parseUint(suf); ok {
		return showRef{base: raw[:i], spec: suf, start: n, end: n}, true, false
	}
	if a, b, ok := strings.Cut(suf, "-"); ok {
		n, okA := parseUint(a)
		m, okB := parseUint(b)
		if okA && okB {
			if m < n {
				return showRef{}, false, true
			}
			return showRef{base: raw[:i], spec: suf, start: n, end: m, isRange: true}, true, false
		}
	}
	return showRef{}, false, false
}

func showSliceTurns(turns []core.Turn, ref showRef, ctxTurns int) ([]core.Turn, bool) {
	if !ref.isRange {
		for i, t := range turns {
			if t.Seq == ref.start {
				lo := 0
				if ctxTurns < i {
					lo = i - ctxTurns
				}
				hi := len(turns)
				if ctxTurns < len(turns)-1-i {
					hi = i + ctxTurns + 1
				}
				return turns[lo:hi], true
			}
		}
		return nil, false
	}
	var out []core.Turn
	for _, t := range turns {
		if t.Seq >= ref.start && t.Seq <= ref.end {
			out = append(out, t)
		}
	}
	return out, len(out) > 0
}
