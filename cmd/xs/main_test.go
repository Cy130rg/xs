package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"xs/internal/ask"
	"xs/internal/cmd"
	"xs/internal/core"
	"xs/internal/testkit"
)

func TestPickCommand(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantCmd   string
		wantRest  []string
		wantExact bool
	}{
		{
			name:      "exact_where",
			args:      []string{"where", "--json"},
			wantCmd:   "where",
			wantRest:  []string{"--json"},
			wantExact: true,
		},
		{
			name:      "bare_word_routes_to_search",
			args:      []string{"someword"},
			wantCmd:   "search",
			wantRest:  []string{"someword"},
			wantExact: false,
		},
		{
			name:      "flag_then_word_routes_to_search",
			args:      []string{"--room", "x", "word"},
			wantCmd:   "search",
			wantRest:  []string{"--room", "x", "word"},
			wantExact: false,
		},
		{
			name:      "explicit_search_command_word",
			args:      []string{"search", "show"},
			wantCmd:   "search",
			wantRest:  []string{"show"},
			wantExact: true,
		},
		{
			name:      "exact_scrub",
			args:      []string{"scrub"},
			wantCmd:   "scrub",
			wantRest:  []string{},
			wantExact: true,
		},
		{
			name:      "exact_check",
			args:      []string{"check", "session.jsonl"},
			wantCmd:   "check",
			wantRest:  []string{"session.jsonl"},
			wantExact: true,
		},
		{
			name:      "exact_source_list",
			args:      []string{"source", "list"},
			wantCmd:   "source",
			wantRest:  []string{"list"},
			wantExact: true,
		},
		{
			name:      "exact_source_add",
			args:      []string{"source", "add", "chat", "/example/chat"},
			wantCmd:   "source",
			wantRest:  []string{"add", "chat", "/example/chat"},
			wantExact: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCmd, gotRest, gotExact := pickCommand(tc.args)
			if gotCmd.name != tc.wantCmd {
				t.Errorf("command = %q, want %q", gotCmd.name, tc.wantCmd)
			}
			if !reflect.DeepEqual(gotRest, tc.wantRest) {
				t.Errorf("rest = %v, want %v", gotRest, tc.wantRest)
			}
			if gotExact != tc.wantExact {
				t.Errorf("exact = %v, want %v", gotExact, tc.wantExact)
			}
		})
	}
}

func TestRunCommands(t *testing.T) {
	_ = testkit.Env(t)
	ctx := context.Background()

	// No arguments exits 2 and writes usage to stderr.
	var out, errBuf bytes.Buffer
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, nil); code != cmd.ExitUsage {
		t.Errorf("no args code = %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), "Commands:") {
		t.Errorf("expected command list on stderr, got %q", errBuf.String())
	}

	// help exits 0 and writes usage to stdout.
	for _, arg := range []string{"help", "-h", "--help"} {
		out.Reset()
		errBuf.Reset()
		if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{arg}); code != cmd.ExitOK {
			t.Errorf("%s code = %d, want 0", arg, code)
		}
		if !strings.Contains(out.String(), "Commands:") || !strings.Contains(out.String(), "scrub") || !strings.Contains(out.String(), "Say what is wrong in a session-format file") || !strings.Contains(out.String(), "List or add the folders xs collects from") {
			t.Errorf("%s expected command list with scrub, check, and source on stdout, got %q", arg, out.String())
		}
	}

	// where --json exits 0 and returns JSON with notice and folders.
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"where", "--json"}); code != cmd.ExitOK {
		t.Fatalf("where --json code = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	var where map[string]string
	if err := json.Unmarshal(out.Bytes(), &where); err != nil {
		t.Fatalf("unmarshal where --json: %v", err)
	}
	if where["notice"] != core.Notice || where["data"] == "" || where["settings"] == "" {
		t.Errorf("unexpected where --json payload: %+v", where)
	}

	// version exits 0.
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"version"}); code != cmd.ExitOK {
		t.Errorf("version code = %d, want 0", code)
	}

	// unknown flag on where exits 2.
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"where", "--nosuchflag"}); code != cmd.ExitUsage {
		t.Errorf("where --nosuchflag code = %d, want 2", code)
	}

	// non-command first word routes to search (without an index exits 1 and suggests xs setup).
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"someword"}); code != cmd.ExitFail {
		t.Errorf("someword code = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "xs setup") {
		t.Errorf("someword stderr = %q, want xs setup", errBuf.String())
	}

	// scrub with no settings file exits 1 with empty stdout and non-empty stderr.
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{In: strings.NewReader("hello"), Out: &out, Err: &errBuf}, []string{"scrub"}); code != cmd.ExitFail {
		t.Errorf("scrub (no settings) code = %d, want 1", code)
	}
	if out.Len() != 0 || errBuf.Len() == 0 {
		t.Errorf("scrub (no settings) out=%q err=%q, want empty stdout and non-empty stderr", out.String(), errBuf.String())
	}

	// scrub with an argument exits 2 with empty stdout.
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{In: strings.NewReader("hello"), Out: &out, Err: &errBuf}, []string{"scrub", "arg"}); code != cmd.ExitUsage {
		t.Errorf("scrub arg code = %d, want 2", code)
	}
	if out.Len() != 0 {
		t.Errorf("scrub arg stdout = %q, want empty", out.String())
	}

	// check login cookie exits 2 with the search hint.
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"check", "login", "cookie"}); code != cmd.ExitUsage {
		t.Errorf("check login cookie code = %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), `To search for the word "check": xs search check ...`) {
		t.Errorf("check login cookie stderr = %q, want search hint", errBuf.String())
	}

	// source code exits 2 with the search hint.
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"source", "code"}); code != cmd.ExitUsage {
		t.Errorf("source code code = %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), `To search for the word "source": xs search source ...`) {
		t.Errorf("source code stderr = %q, want search hint", errBuf.String())
	}
}

func TestRunScrubWithSettings(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	knownKey := "sk-" + "ant-" + "api03-" + strings.Repeat("aB3_x", 5)
	var out, errBuf bytes.Buffer
	code := run(context.Background(), cmd.IO{
		In:  strings.NewReader("k=" + knownKey + "\n"),
		Out: &out,
		Err: &errBuf,
	}, []string{"scrub"})
	if code != cmd.ExitOK {
		t.Fatalf("scrub code = %d, want 0 (stderr=%q)", code, errBuf.String())
	}
	if out.String() != "k=[REDACTED:anthropic]\n" || errBuf.Len() != 0 {
		t.Errorf("scrub out=%q err=%q", out.String(), errBuf.String())
	}
	if strings.Contains(out.String(), core.Notice) {
		t.Errorf("scrub output contained notice: %q", out.String())
	}
}

func TestRunHelpSubcommand(t *testing.T) {
	_ = testkit.Env(t)
	ctx := context.Background()

	var noArgsOut, noArgsErr bytes.Buffer
	if code := run(ctx, cmd.IO{Out: &noArgsOut, Err: &noArgsErr}, nil); code != cmd.ExitUsage {
		t.Fatalf("no args code = %d, want 2", code)
	}
	if noArgsOut.Len() != 0 {
		t.Errorf("no args stdout = %q, want empty", noArgsOut.String())
	}
	want := noArgsErr.String()
	for _, wantPart := range []string{cmd.TopHelp, "Commands:", cmd.TopFlags} {
		if !strings.Contains(want, wantPart) {
			t.Errorf("general help missing %q:\n%s", wantPart, want)
		}
	}

	for _, arg := range []string{"help", "-h", "--help"} {
		var out, errBuf bytes.Buffer
		if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{arg}); code != cmd.ExitOK {
			t.Errorf("%s code = %d, want 0", arg, code)
		}
		if errBuf.Len() != 0 || out.String() != want {
			t.Errorf("%s mismatch: err=%q out=%q want=%q", arg, errBuf.String(), out.String(), want)
		}
	}

	// source help accepts subcommands such as list and add.
	var srcOut, srcErr bytes.Buffer
	if code := run(ctx, cmd.IO{Out: &srcOut, Err: &srcErr}, []string{"help", "source"}); code != cmd.ExitOK || srcErr.Len() != 0 {
		t.Fatalf("help source code=%d err=%q", code, srcErr.String())
	}
	for _, sub := range []string{"list", "add"} {
		var out, errBuf bytes.Buffer
		if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"help", "source", sub}); code != cmd.ExitOK {
			t.Errorf("help source %s code = %d, want 0", sub, code)
		}
		if errBuf.Len() != 0 || out.String() != srcOut.String() {
			t.Errorf("help source %s mismatch: err=%q out=%q", sub, errBuf.String(), out.String())
		}
	}

	// Extra arguments after non-source commands are refused so help never runs them.
	for _, tc := range []struct {
		args    []string
		wantErr string
	}{
		{[]string{"help", "forget", "claude:abc"}, "help: give only the command: xs help forget\n"},
		{[]string{"help", "search", "extra"}, "help: give only the command: xs help search\n"},
	} {
		var out, errBuf bytes.Buffer
		if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, tc.args); code != cmd.ExitUsage {
			t.Errorf("%v code = %d, want 2", tc.args, code)
		}
		if out.Len() != 0 || errBuf.String() != tc.wantErr {
			t.Errorf("%v out=%q err=%q, want empty stdout and %q", tc.args, out.String(), errBuf.String(), tc.wantErr)
		}
	}

	// Unknown command after help exits 2 with search hint.
	var out, errBuf bytes.Buffer
	if code := run(ctx, cmd.IO{Out: &out, Err: &errBuf}, []string{"help", "bogus"}); code != cmd.ExitUsage {
		t.Errorf("help bogus code = %d, want 2", code)
	}
	if out.Len() != 0 ||
		!strings.Contains(errBuf.String(), `help: no command "bogus"; xs help lists them all`) ||
		!strings.Contains(errBuf.String(), `To search for the word "help": xs search help ...`) {
		t.Errorf("help bogus out=%q err=%q", out.String(), errBuf.String())
	}
}

func prepOfferHome(t *testing.T) (home, dataDir, claudeMD string) {
	t.Helper()
	home = testkit.Env(t)
	dataDir = filepath.Join(home, ".local", "share", "xs")
	workDir := filepath.Join(home, "work")
	projDir := filepath.Join(home, ".claude", "projects", "-workspace-alpha")
	for _, d := range []string{workDir, projDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	line := `{"type":"user","sessionId":"sess-1","timestamp":"2026-01-10T09:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"Check the lanternword config."}}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "sess-1.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	for _, tool := range []string{"systemctl", "launchctl"} {
		p := filepath.Join(fakeBin, tool)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin)
	t.Chdir(workDir)
	return home, dataDir, filepath.Join(home, ".claude", "CLAUDE.md")
}

func offerCommandCases() []struct {
	name          string
	args          []string
	wantDecline   int
	wantDeclineIn string
	declineOnErr  bool
} {
	return []struct {
		name          string
		args          []string
		wantDecline   int
		wantDeclineIn string
		declineOnErr  bool
	}{
		{"bare_xs", nil, cmd.ExitUsage, "Commands:", true},
		{"search", []string{"lanternword"}, cmd.ExitFail, `nothing collected yet; run "xs setup"`, true},
		{"recent", []string{"recent"}, cmd.ExitFail, `nothing collected yet; run "xs setup"`, true},
		{"show", []string{"show", "claude:sess-1"}, cmd.ExitFail, `nothing collected yet; run "xs setup"`, true},
	}
}

func TestOfferSetupEndToEnd(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  []string
		wantErr  []string
	}{
		{
			name:     "bare_xs",
			args:     nil,
			wantCode: cmd.ExitUsage,
			wantErr:  []string{"Commands:"},
		},
		{
			name:     "search",
			args:     []string{"lanternword"},
			wantCode: cmd.ExitOK,
			wantOut:  []string{"SESSION claude:sess-1", "lanternword"},
		},
		{
			name:     "recent",
			args:     []string{"recent"},
			wantCode: cmd.ExitOK,
			wantOut:  []string{"SESSION claude:sess-1"},
		},
		{
			name:     "show",
			args:     []string{"show", "claude:sess-1"},
			wantCode: cmd.ExitOK,
			wantOut:  []string{"SESSION claude:sess-1", "TURN #0 user", "lanternword"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, dataDir, claudeMD := prepOfferHome(t)
			slave, readOut := ptyOut(t)
			var errBuf bytes.Buffer
			code := run(ctx, cmd.IO{In: testkit.TerminalAnswers(t, "\n", "\n", "\n"), Out: slave, Err: &errBuf}, tc.args)
			out := readOut()
			errStr := errBuf.String()
			if code != tc.wantCode {
				t.Fatalf("code=%d, want %d\nout:\n%s\nerr:\n%s", code, tc.wantCode, out, errStr)
			}
			for _, want := range []string{
				"xs isn't set up yet. Do it now? [Y/n] ",
				"Continue? [Y/n] ",
				"1 session is searchable now.\nThe timer is on.\nTry: xs -A WORDS\n",
				"Add it? [Y/n] ",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("stdout missing %q:\n%s", want, out)
				}
			}
			if _, err := os.Stat(filepath.Join(dataDir, "index.db")); err != nil {
				t.Errorf("index missing after setup: %v", err)
			}
			if _, err := os.Stat(claudeMD); err != nil {
				t.Errorf("CLAUDE.md missing (shared reader lost Enter?): %v", err)
			}
			for _, want := range tc.wantOut {
				if !strings.Contains(out, want) {
					t.Errorf("stdout missing command output %q:\n%s", want, out)
				}
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(errStr, want) {
					t.Errorf("stderr missing command output %q:\n%s", want, errStr)
				}
			}
		})
	}
}

func TestOfferSetupDeclinedAndSetupRefused(t *testing.T) {
	ctx := context.Background()
	for _, tc := range offerCommandCases() {
		for _, ans := range []struct {
			name  string
			typed string
		}{
			{"n", "n\n"},
			{"x", "x\n"},
			{"space", " \n"},
			{"eof", "\x04"},
		} {
			t.Run(tc.name+"/decline_"+ans.name, func(t *testing.T) {
				_, dataDir, _ := prepOfferHome(t)
				slave, readOut := ptyOut(t)
				var errBuf bytes.Buffer
				code := run(ctx, cmd.IO{In: testkit.TerminalAnswers(t, ans.typed), Out: slave, Err: &errBuf}, tc.args)
				out := readOut()
				errStr := errBuf.String()
				if code != tc.wantDecline {
					t.Fatalf("code=%d, want %d\nout:\n%s\nerr:\n%s", code, tc.wantDecline, out, errStr)
				}
				if !strings.Contains(out, "xs isn't set up yet. Do it now? [Y/n] ") {
					t.Errorf("missing offer prompt:\n%s", out)
				}
				target := errStr
				if !tc.declineOnErr {
					target = out
				}
				if !strings.Contains(target, tc.wantDeclineIn) {
					t.Errorf("missing %q in %q", tc.wantDeclineIn, target)
				}
				if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("dataDir should not exist, stat err=%v", err)
				}
			})
		}

		t.Run(tc.name+"/enter_then_n", func(t *testing.T) {
			_, dataDir, _ := prepOfferHome(t)
			slave, readOut := ptyOut(t)
			var errBuf bytes.Buffer
			code := run(ctx, cmd.IO{In: testkit.TerminalAnswers(t, "\n", "n\n"), Out: slave, Err: &errBuf}, tc.args)
			out := readOut()
			errStr := errBuf.String()
			if code != cmd.ExitFail {
				t.Fatalf("code=%d, want %d\nout:\n%s\nerr:\n%s", code, cmd.ExitFail, out, errStr)
			}
			all := out + errStr
			if got := strings.Count(all, "Nothing was copied"); got != 1 {
				t.Errorf("Nothing was copied count=%d, want 1\nout:\n%s\nerr:\n%s", got, out, errStr)
			}
			if strings.Contains(all, "nothing collected yet") {
				t.Errorf("unexpected second message:\nout:\n%s\nerr:\n%s", out, errStr)
			}
			if tc.name == "bare_xs" && strings.Contains(all, "Commands:") {
				t.Errorf("unexpected usage printed after refused setup:\nout:\n%s\nerr:\n%s", out, errStr)
			}
			if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dataDir should not exist, stat err=%v", err)
			}
		})
	}
}

func TestOfferSetupRequiresBothTerminals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range offerCommandCases() {
		t.Run(tc.name+"/only_stdin_tty", func(t *testing.T) {
			_, dataDir, _ := prepOfferHome(t)
			var out, errBuf bytes.Buffer
			code := run(ctx, cmd.IO{In: testkit.Terminal(t, "\n"), Out: &out, Err: &errBuf}, tc.args)
			if code != tc.wantDecline || strings.Contains(out.String()+errBuf.String(), "isn't set up yet") {
				t.Fatalf("code=%d (want %d) out=%q err=%q", code, tc.wantDecline, out.String(), errBuf.String())
			}
			if !strings.Contains(errBuf.String(), tc.wantDeclineIn) {
				t.Errorf("err=%q, want %q", errBuf.String(), tc.wantDeclineIn)
			}
			if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dataDir should not exist, stat err=%v", err)
			}
		})

		t.Run(tc.name+"/only_stdout_tty", func(t *testing.T) {
			_, dataDir, _ := prepOfferHome(t)
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.WriteString("\n")
			_ = w.Close()
			defer func() { _ = r.Close() }()
			slave, readOut := ptyOut(t)
			var errBuf bytes.Buffer
			code := run(ctx, cmd.IO{In: r, Out: slave, Err: &errBuf}, tc.args)
			out := readOut()
			if code != tc.wantDecline || strings.Contains(out+errBuf.String(), "isn't set up yet") {
				t.Fatalf("code=%d (want %d) out=%q err=%q", code, tc.wantDecline, out, errBuf.String())
			}
			if !strings.Contains(errBuf.String(), tc.wantDeclineIn) {
				t.Errorf("err=%q, want %q", errBuf.String(), tc.wantDeclineIn)
			}
			if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dataDir should not exist, stat err=%v", err)
			}
		})

		t.Run(tc.name+"/neither_tty", func(t *testing.T) {
			_, dataDir, _ := prepOfferHome(t)
			var out, errBuf bytes.Buffer
			code := run(ctx, cmd.IO{In: strings.NewReader("\n"), Out: &out, Err: &errBuf}, tc.args)
			if code != tc.wantDecline || strings.Contains(out.String()+errBuf.String(), "isn't set up yet") {
				t.Fatalf("code=%d (want %d) out=%q err=%q", code, tc.wantDecline, out.String(), errBuf.String())
			}
			if !strings.Contains(errBuf.String(), tc.wantDeclineIn) {
				t.Errorf("err=%q, want %q", errBuf.String(), tc.wantDeclineIn)
			}
			if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dataDir should not exist, stat err=%v", err)
			}
		})

		t.Run(tc.name+"/stdout_devnull", func(t *testing.T) {
			_, dataDir, _ := prepOfferHome(t)
			devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = devNull.Close() }()
			var errBuf bytes.Buffer
			code := run(ctx, cmd.IO{In: testkit.Terminal(t, "\n"), Out: devNull, Err: &errBuf}, tc.args)
			if code != tc.wantDecline || strings.Contains(errBuf.String(), "isn't set up yet") {
				t.Fatalf("code=%d (want %d) err=%q", code, tc.wantDecline, errBuf.String())
			}
			if !strings.Contains(errBuf.String(), tc.wantDeclineIn) {
				t.Errorf("err=%q, want %q", errBuf.String(), tc.wantDeclineIn)
			}
			if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dataDir should not exist, stat err=%v", err)
			}
		})
	}
}

func TestOfferSetupPreTypedEntersDoNotAnswer(t *testing.T) {
	ctx := context.Background()

	t.Run("three_enters_before_start", func(t *testing.T) {
		_, dataDir, claudeMD := prepOfferHome(t)
		keys, term := testkit.OpenTerminal(t)
		if _, err := keys.WriteString("\n\n\n"); err != nil {
			t.Fatalf("type ahead: %v", err)
		}
		origWait, origAfter := ask.Wait, ask.AfterClear
		ask.Wait = 0
		cleared := 0
		ask.AfterClear = func() {
			cleared++
			_, _ = keys.WriteString("\x04")
		}
		t.Cleanup(func() {
			ask.Wait = origWait
			ask.AfterClear = origAfter
		})

		slave, readOut := ptyOut(t)
		var errBuf bytes.Buffer
		code := run(ctx, cmd.IO{In: term, Out: slave, Err: &errBuf}, []string{"lanternword"})
		out := readOut()
		if cleared != 1 {
			t.Fatalf("AfterClear calls = %d, want 1", cleared)
		}
		if code != cmd.ExitFail {
			t.Fatalf("code = %d, want %d\nout:\n%s\nerr:\n%s", code, cmd.ExitFail, out, errBuf.String())
		}
		if !strings.Contains(out, "xs isn't set up yet. Do it now? [Y/n] ") {
			t.Errorf("missing offer prompt:\n%s", out)
		}
		if strings.Contains(out, "Continue? [Y/n]") || strings.Contains(out, "Add it? [Y/n]") {
			t.Errorf("pre-typed Enter answered a question:\n%s", out)
		}
		if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dataDir should not exist, stat err=%v", err)
		}
		if _, err := os.Lstat(claudeMD); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("CLAUDE.md should not exist, stat err=%v", err)
		}
	})

	t.Run("extra_enters_after_first_prompt_do_not_answer_second", func(t *testing.T) {
		_, dataDir, claudeMD := prepOfferHome(t)
		keys, term := testkit.OpenTerminal(t)
		origWait, origAfter := ask.Wait, ask.AfterClear
		ask.Wait = 0
		cleared := 0
		ask.AfterClear = func() {
			cleared++
			if cleared == 1 {
				_, _ = keys.WriteString("\n\n\n")
				return
			}
			_, _ = keys.WriteString("\x04")
		}
		t.Cleanup(func() {
			ask.Wait = origWait
			ask.AfterClear = origAfter
		})

		slave, readOut := ptyOut(t)
		var errBuf bytes.Buffer
		code := run(ctx, cmd.IO{In: term, Out: slave, Err: &errBuf}, []string{"lanternword"})
		out := readOut()
		if cleared != 2 {
			t.Fatalf("AfterClear calls = %d, want 2", cleared)
		}
		if code != cmd.ExitFail {
			t.Fatalf("code = %d, want %d\nout:\n%s\nerr:\n%s", code, cmd.ExitFail, out, errBuf.String())
		}
		if strings.Contains(out, "Add it? [Y/n]") {
			t.Errorf("buffered Enters answered Continue?:\n%s", out)
		}
		if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dataDir should not exist, stat err=%v", err)
		}
		if _, err := os.Lstat(claudeMD); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("CLAUDE.md should not exist, stat err=%v", err)
		}
	})
}
