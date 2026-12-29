package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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
