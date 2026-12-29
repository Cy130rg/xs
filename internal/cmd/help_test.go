package cmd

import (
	"bytes"
	"context"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/rooms"
	"xs/internal/search"
	"xs/internal/testkit"
)

func hasFlagToken(text, tok string) bool {
	for start := 0; start < len(text); {
		i := strings.Index(text[start:], tok)
		if i < 0 {
			return false
		}
		idx := start + i
		end := idx + len(tok)
		prevOK := idx == 0 || strings.ContainsRune(" \t\n\r[,(=", rune(text[idx-1]))
		nextOK := end == len(text) || strings.ContainsRune(" \t\n\r,:;=])", rune(text[end]))
		if prevOK && nextOK {
			return true
		}
		start = idx + 1
	}
	return false
}

func collectASTFlags(t *testing.T, dir string) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	funcs := make(map[string]*ast.FuncDecl)
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
				funcs[fn.Name.Name] = fn
			}
		}
	}

	var walk func(fnName string, seen map[string]bool) []string
	walk = func(fnName string, seen map[string]bool) []string {
		if seen[fnName] {
			return nil
		}
		seen[fnName] = true
		fn := funcs[fnName]
		if fn == nil {
			return nil
		}
		var flags []string
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				var argIdx int
				switch fun.Sel.Name {
				case "Bool", "Int", "Int64", "Uint", "Uint64", "Float64", "String", "Duration", "Func":
					argIdx = 0
				case "BoolVar", "IntVar", "Int64Var", "UintVar", "Uint64Var", "Float64Var", "StringVar", "DurationVar", "TextVar":
					argIdx = 1
				default:
					return true
				}
				if len(call.Args) > argIdx {
					if lit, ok := call.Args[argIdx].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil {
							flags = append(flags, s)
						}
					}
				}
			case *ast.Ident:
				switch fun.Name {
				case "bindFolder", "bindWhen":
					if len(call.Args) > 0 {
						if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if s, err := strconv.Unquote(lit.Value); err == nil {
								flags = append(flags, s)
							}
						}
					}
				default:
					if _, isHelper := funcs[fun.Name]; isHelper {
						switch fun.Name {
						case "BindFilterFlags", "bindKindFlag", "bindSearchFilterFlags", "sourceList", "sourceAdd", "setupWithTimer":
							flags = append(flags, walk(fun.Name, seen)...)
						}
					}
				}
			}
			return true
		})
		return flags
	}

	cmdFuncs := map[string]string{
		"search":    "Search",
		"recent":    "Recent",
		"show":      "Show",
		"collect":   "Collect",
		"rebuild":   "Rebuild",
		"forget":    "Forget",
		"leave-out": "LeaveOut",
		"scrub":     "Scrub",
		"check":     "Check",
		"source":    "Source",
		"where":     "Where",
		"version":   "Version",
		"setup":     "Setup",
	}
	out := make(map[string][]string, len(cmdFuncs))
	for cmdName, fnName := range cmdFuncs {
		raw := walk(fnName, make(map[string]bool))
		slices.Sort(raw)
		out[cmdName] = slices.Compact(raw)
	}
	return out
}

func TestEveryFlagInHelpExceptHiddenAliases(t *testing.T) {
	ctx := context.Background()
	testkit.Env(t)

	hiddenAliases := map[string]bool{
		"W":      true,
		"worker": true,
		"room":   true,
	}
	forbiddenTokens := []string{"-W", "-worker", "--worker", "-room", "--room"}

	// Also inspect the bound FlagSets directly via VisitAll.
	var sf search.Filter
	sfs := flag.NewFlagSet("search", flag.ContinueOnError)
	sfs.SetOutput(io.Discard)
	if err := BindFilterFlags(sfs, &sf); err != nil {
		t.Fatal(err)
	}
	if err := bindSearchFilterFlags(sfs, &sf); err != nil {
		t.Fatal(err)
	}
	var visited []string
	sfs.VisitAll(func(fl *flag.Flag) {
		visited = append(visited, fl.Name)
	})
	for _, hidden := range []string{"W", "worker", "room"} {
		if !slices.Contains(visited, hidden) {
			t.Fatalf("expected hidden alias %q in search FlagSet, got %v", hidden, visited)
		}
	}

	discovered := collectASTFlags(t, ".")
	handlers := map[string]func(context.Context, IO, []string) int{
		"search":    Search,
		"recent":    Recent,
		"show":      Show,
		"collect":   Collect,
		"rebuild":   Rebuild,
		"forget":    Forget,
		"leave-out": LeaveOut,
		"scrub":     Scrub,
		"check":     Check,
		"source":    Source,
		"where":     Where,
		"version":   Version,
		"setup":     Setup,
	}

	// General help texts must never mention hidden aliases.
	top := TopHelp + "\n" + TopFlags
	for _, bad := range forbiddenTokens {
		if hasFlagToken(top, bad) {
			t.Errorf("top help unexpectedly mentions hidden alias %q:\n%s", bad, top)
		}
	}

	for name, fn := range handlers {
		t.Run("help_"+name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := fn(ctx, IO{Out: &out, Err: &errBuf}, []string{"--help"})
			if code != ExitOK || errBuf.Len() != 0 {
				t.Fatalf("%s --help: code=%d err=%q, want 0 and empty stderr", name, code, errBuf.String())
			}
			helpText := out.String()
			for _, bad := range forbiddenTokens {
				if hasFlagToken(helpText, bad) {
					t.Errorf("%s help unexpectedly mentions hidden alias %q:\n%s", name, bad, helpText)
				}
			}
			flags := discovered[name]
			if name == "search" {
				for _, fl := range visited {
					if !slices.Contains(flags, fl) {
						flags = append(flags, fl)
					}
				}
			}
			for _, fl := range flags {
				if hiddenAliases[fl] {
					continue
				}
				want := dashes(fl)
				if !hasFlagToken(helpText, want) {
					t.Errorf("%s help missing flag %s:\n%s", name, want, helpText)
				}
			}
		})
	}

	// Prove hidden aliases -W, --worker, and --room still work across search, recent, and show.
	t.Run("hidden_aliases_still_work", func(t *testing.T) {
		home := testkit.Env(t)
		base := t.TempDir()
		mkRoom := func(name string) string {
			p := filepath.Join(base, name)
			if err := os.MkdirAll(filepath.Join(p, ".git"), 0o700); err != nil {
				t.Fatal(err)
			}
			r, err := rooms.Resolve(p, nil)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		alpha := mkRoom("alpha")
		beta := mkRoom("beta")

		searchWriteSettings(t, home, []map[string]any{
			{"name": "claude", "kind": "claude", "path": filepath.Join(base, "claude-src")},
			{"name": "bot", "kind": "session-format", "path": filepath.Join(base, "bot-src")},
		})
		t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		searchWriteHome(t, home, []core.Session{
			{
				ID: core.SessionID{Source: "claude", Native: "att-1"}, Engine: "claude",
				Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation,
				Finished: true, Started: t0, Ended: t0.Add(time.Minute),
				Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "aliasprobe attended"}},
			},
			{
				ID: core.SessionID{Source: "bot", Native: "wrk-1"}, Engine: "bot",
				Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindJob, Worker: true,
				Finished: true, Started: t0, Ended: t0.Add(2 * time.Minute),
				Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "aliasprobe unattended"}},
			},
		})

		t.Chdir(beta)

		// --room alpha selects alpha and excludes beta.
		if code, out, errStr := runCmd(ctx, Search, "--room", "alpha", "aliasprobe"); code != ExitOK || !strings.Contains(out, "claude:att-1") || strings.Contains(out, "bot:wrk-1") {
			t.Errorf("search --room alpha = (%d, %q, %q)", code, out, errStr)
		}
		if code, out, errStr := runCmd(ctx, Recent, "--room", "alpha"); code != ExitOK || !strings.Contains(out, "claude:att-1") || strings.Contains(out, "bot:wrk-1") {
			t.Errorf("recent --room alpha = (%d, %q, %q)", code, out, errStr)
		}
		if code, out, errStr := runCmd(ctx, Show, "--room", "alpha", "claude:att-1"); code != ExitOK || !strings.Contains(out, "aliasprobe attended") {
			t.Errorf("show --room alpha claude:att-1 = (%d, %q, %q)", code, out, errStr)
		}
		if code, _, _ := runCmd(ctx, Show, "--room", "alpha", "bot:wrk-1"); code != ExitFail {
			t.Errorf("show --room alpha bot:wrk-1 code = %d, want 1", code)
		}

		// -W and --worker select only the unattended source session.
		for _, flagArg := range []string{"-W", "--worker"} {
			if code, out, errStr := runCmd(ctx, Search, flagArg, "aliasprobe"); code != ExitOK || !strings.Contains(out, "bot:wrk-1") || strings.Contains(out, "claude:att-1") {
				t.Errorf("search %s = (%d, %q, %q)", flagArg, code, out, errStr)
			}
			if code, out, errStr := runCmd(ctx, Recent, flagArg); code != ExitOK || !strings.Contains(out, "bot:wrk-1") || strings.Contains(out, "claude:att-1") {
				t.Errorf("recent %s = (%d, %q, %q)", flagArg, code, out, errStr)
			}
			if code, out, errStr := runCmd(ctx, Show, flagArg, "bot:wrk-1"); code != ExitOK || !strings.Contains(out, "aliasprobe unattended") {
				t.Errorf("show %s bot:wrk-1 = (%d, %q, %q)", flagArg, code, out, errStr)
			}
			if code, _, _ := runCmd(ctx, Show, flagArg, "claude:att-1"); code != ExitFail {
				t.Errorf("show %s claude:att-1 code = %d, want 1", flagArg, code)
			}
		}
	})
}

func runCmd(ctx context.Context, fn func(context.Context, IO, []string) int, args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	code := fn(ctx, IO{Out: &out, Err: &errBuf}, args)
	return code, out.String(), errBuf.String()
}

func TestFlagErrorMessages(t *testing.T) {
	ctx := context.Background()
	testkit.Env(t)

	cases := []struct {
		name      string
		fn        func(context.Context, IO, []string) int
		args      []string
		maxLines  int
		wantSub   []string
		forbidSub []string
		wantHint  string
	}{
		{
			name:      "search_unknown_long",
			fn:        Search,
			args:      []string{"--bogus"},
			maxLines:  3,
			wantSub:   []string{"--bogus", "For example:", "All flags: xs help search"},
			forbidSub: []string{" -bogus", "Flags:"},
		},
		{
			name:      "search_unknown_short",
			fn:        Search,
			args:      []string{"-Z"},
			maxLines:  3,
			wantSub:   []string{"there is no flag -Z", "For example:", "All flags: xs help search"},
			forbidSub: []string{"--Z", "Flags:"},
		},
		{
			name:      "search_missing_value",
			fn:        Search,
			args:      []string{"--since"},
			maxLines:  3,
			wantSub:   []string{"--since needs a value", "For example:", "All flags: xs help search"},
			forbidSub: []string{" -since", "Flags:"},
		},
		{
			name:      "search_since_yesterday",
			fn:        Search,
			args:      []string{"--since", "yesterday"},
			maxLines:  3,
			wantSub:   []string{`--since "yesterday"`, "For example:", "All flags: xs help search"},
			forbidSub: []string{" -since", "Flags:"},
		},
		{
			name:      "search_limit_non_number",
			fn:        Search,
			args:      []string{"--limit", "x"},
			maxLines:  3,
			wantSub:   []string{`--limit "x": needs a whole number`, "For example:", "All flags: xs help search"},
			forbidSub: []string{" -limit", "Flags:"},
		},
		{
			name:      "search_all_with_folder",
			fn:        Search,
			args:      []string{"-A", "--folder", "my-app", "login"},
			maxLines:  3,
			wantSub:   []string{"--folder and -A"},
			forbidSub: []string{" -folder", "Flags:"},
		},
		{
			name:      "recent_all_with_folder",
			fn:        Recent,
			args:      []string{"-A", "--folder", "my-app"},
			maxLines:  3,
			wantSub:   []string{"--folder and -A"},
			forbidSub: []string{" -folder", "Flags:"},
		},
		{
			name:      "check_unknown_flag",
			fn:        Check,
			args:      []string{"--bogus"},
			maxLines:  4,
			wantSub:   []string{"--bogus", "For example:", "All flags: xs help check"},
			forbidSub: []string{" -bogus", "Flags:"},
			wantHint:  checkSearchHint,
		},
		{
			name:      "source_list_unknown_flag",
			fn:        Source,
			args:      []string{"list", "--bogus"},
			maxLines:  4,
			wantSub:   []string{"--bogus", "For example:", "All flags: xs help source"},
			forbidSub: []string{" -bogus", "Flags:"},
			wantHint:  sourceSearchHint,
		},
		{
			name:      "source_add_unknown_flag",
			fn:        Source,
			args:      []string{"add", "--bogus", "chat", "/example/chat"},
			maxLines:  4,
			wantSub:   []string{"--bogus", "For example:", "All flags: xs help source"},
			forbidSub: []string{" -bogus", "Flags:"},
			wantHint:  sourceSearchHint,
		},
		{
			name:      "search_unknown_flag_control_chars",
			fn:        Search,
			args:      []string{"--\x1b[31mbad"},
			maxLines:  3,
			wantSub:   []string{"For example:", "All flags: xs help search"},
			forbidSub: []string{"\x1b", "Flags:"},
		},
		{
			name:      "search_bad_value_control_chars",
			fn:        Search,
			args:      []string{"--since", "\x1b[31myesterday"},
			maxLines:  3,
			wantSub:   []string{"--since", "For example:", "All flags: xs help search"},
			forbidSub: []string{"\x1b", " -since", "Flags:"},
		},
		{
			name:     "collect_unknown_flag_keeps_usage",
			fn:       Collect,
			args:     []string{"--bogus"},
			maxLines: 1,
			wantSub:  []string{"Usage: xs collect"},
		},
		{
			name:     "scrub_unknown_flag_keeps_usage",
			fn:       Scrub,
			args:     []string{"--bogus"},
			maxLines: 1,
			wantSub:  []string{"Usage: xs scrub"},
		},
		{
			name:     "setup_unknown_flag_keeps_usage",
			fn:       Setup,
			args:     []string{"--bogus"},
			maxLines: 1,
			wantSub:  []string{"Usage: xs setup"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errStr := runCmd(ctx, tc.fn, tc.args...)
			if code != ExitUsage {
				t.Fatalf("code = %d, want 2 (err=%q)", code, errStr)
			}
			if out != "" {
				t.Errorf("stdout = %q, want empty", out)
			}
			lines := strings.Split(strings.TrimSuffix(errStr, "\n"), "\n")
			if len(lines) > tc.maxLines || len(lines) == 0 {
				t.Errorf("stderr has %d lines, want 1..%d:\n%s", len(lines), tc.maxLines, errStr)
			}
			for _, want := range tc.wantSub {
				if !strings.Contains(errStr, want) {
					t.Errorf("stderr missing %q:\n%s", want, errStr)
				}
			}
			for _, bad := range tc.forbidSub {
				if strings.Contains(errStr, bad) {
					t.Errorf("stderr unexpectedly contains %q:\n%s", bad, errStr)
				}
			}
			if tc.wantHint != "" && lines[len(lines)-1] != tc.wantHint {
				t.Errorf("last line = %q, want %q", lines[len(lines)-1], tc.wantHint)
			}
		})
	}
}
