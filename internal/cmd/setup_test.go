package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/config"
	"xs/internal/testkit"
	"xs/internal/timer"
	tmfake "xs/internal/timer/fake"
)

func TestSetupEndToEndAndSecondRun(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	transcripts := testkit.Transcripts(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	writeSettings(t, home, config.Config{
		DataDir: dataDir,
		Sources: []config.Source{{Name: "claude", Kind: "claude", Path: transcripts}},
	})

	tm1 := tmfake.New()
	var out1, err1 bytes.Buffer
	code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out1, Err: &err1}, nil, tm1)
	if code != ExitOK || err1.Len() != 0 || !tm1.Installed() {
		t.Fatalf("first run: code=%d installed=%v err=%q out=%q", code, tm1.Installed(), err1.String(), out1.String())
	}
	if !strings.Contains(out1.String(), "copied") {
		t.Errorf("first run output missing copied count: %q", out1.String())
	}
	tail1 := out1.String()
	noticeIdx := strings.LastIndex(tail1, "xs: ")
	if noticeIdx < 0 || !strings.Contains(tail1[noticeIdx:], "sess-alpha-1") || !strings.Contains(tail1[noticeIdx:], "sess-beta-1") {
		t.Errorf("first run did not end with recent sessions: %q", tail1)
	}

	tm2 := tmfake.New()
	var out2, err2 bytes.Buffer
	code = setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out2, Err: &err2}, nil, tm2)
	if code != ExitOK || err2.Len() != 0 || !tm2.Installed() {
		t.Fatalf("second run: code=%d installed=%v err=%q out=%q", code, tm2.Installed(), err2.String(), out2.String())
	}
	if strings.Contains(out2.String(), "copied") {
		t.Errorf("second run should copy nothing, got: %q", out2.String())
	}
	tail2 := out2.String()
	noticeIdx2 := strings.LastIndex(tail2, "xs: ")
	if noticeIdx2 < 0 || !strings.Contains(tail2[noticeIdx2:], "sess-alpha-1") || !strings.Contains(tail2[noticeIdx2:], "sess-beta-1") {
		t.Errorf("second run did not end with recent sessions: %q", tail2)
	}
}

func TestSetupRefusalsAndArgs(t *testing.T) {
	ctx := context.Background()

	t.Run("no_answer", func(t *testing.T) {
		home := testkit.Env(t)
		transcripts := testkit.Transcripts(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: transcripts}},
		})
		tm := tmfake.New()
		var out, errBuf bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: strings.NewReader("no\n"), Out: &out, Err: &errBuf}, nil, tm); code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if !strings.Contains(out.String(), ".xs-leave-out") {
			t.Errorf("output missing .xs-leave-out: %q", out.String())
		}
		if strings.Contains(out.String(), ".noscan") {
			t.Errorf("output unexpectedly mentions .noscan: %q", out.String())
		}
		if tm.Installed() {
			t.Error("timer should not be installed")
		}
		if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dataDir stat err = %v, want ErrNotExist", err)
		}
	})

	t.Run("data_dir_in_git_checkout", func(t *testing.T) {
		home := testkit.Env(t)
		transcripts := testkit.Transcripts(t)
		repo := filepath.Join(home, "repo")
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		dataDir := filepath.Join(repo, "xsdata")
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: transcripts}},
		})
		tm := tmfake.New()
		var out, errBuf bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil, tm); code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 || tm.Installed() {
			t.Fatalf("out=%q installed=%v", out.String(), tm.Installed())
		}
		if !strings.Contains(errBuf.String(), "git checkout") || !strings.Contains(errBuf.String(), "settings.json") {
			t.Errorf("stderr = %q, want git checkout and settings file", errBuf.String())
		}
		if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dataDir should not exist, stat err = %v", err)
		}
	})

	t.Run("escape_in_data_dir", func(t *testing.T) {
		home := testkit.Env(t)
		transcripts := testkit.Transcripts(t)
		repo := filepath.Join(home, "repo-\x1b[31m")
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: filepath.Join(repo, "xsdata-\x1b[32m"),
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: transcripts}},
		})
		var out, errBuf bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil, tmfake.New()); code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if strings.Contains(out.String(), "\x1b") || strings.Contains(errBuf.String(), "\x1b") {
			t.Errorf("escape leaked: out=%q err=%q", out.String(), errBuf.String())
		}
	})

	t.Run("no_sessions", func(t *testing.T) {
		home := testkit.Env(t)
		emptySrc := filepath.Join(home, "empty-claude")
		if err := os.MkdirAll(emptySrc, 0o700); err != nil {
			t.Fatal(err)
		}
		dataDir := filepath.Join(home, ".local", "share", "xs")
		settingsFile := config.SettingsFile(filepath.Join(home, ".config", "xs"))
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: emptySrc}},
		})
		tm := tmfake.New()
		var out, errBuf bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil, tm); code != ExitFail {
			t.Fatalf("code = %d, want %d (out=%q err=%q)", code, ExitFail, out.String(), errBuf.String())
		}
		want := `No sessions found in the folders above. If you haven't used your AI tool on this computer yet, use it once, then run xs setup again. The folders are set in "` + settingsFile + `".` + "\n"
		if !strings.Contains(out.String(), want) {
			t.Errorf("output = %q, want %q", out.String(), want)
		}
		if tm.Installed() {
			t.Error("timer should not be installed")
		}
	})

	t.Run("args_rejected", func(t *testing.T) {
		testkit.Env(t)
		for _, args := range [][]string{{"extra"}, {"--yes"}, {"-h"}} {
			var out, errBuf bytes.Buffer
			if code := Setup(ctx, IO{Out: &out, Err: &errBuf}, args); code != ExitUsage {
				t.Errorf("Setup(%v) = %d, want %d", args, code, ExitUsage)
			}
			if out.Len() != 0 || !strings.Contains(errBuf.String(), "Usage:") {
				t.Errorf("Setup(%v) out=%q err=%q", args, out.String(), errBuf.String())
			}
		}
	})
}

type errTimer struct {
	err error
}

func (e errTimer) Install(context.Context) error { return e.err }

func TestSetupTimerLastLine(t *testing.T) {
	ctx := context.Background()
	const timerLine = "The timer is on. Try: xs WORDS -A"

	prep := func(t *testing.T) {
		t.Helper()
		home := testkit.Env(t)
		transcripts := testkit.Transcripts(t)
		writeSettings(t, home, config.Config{
			DataDir: filepath.Join(home, ".local", "share", "xs"),
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: transcripts}},
		})
	}

	t.Run("installed", func(t *testing.T) {
		prep(t)
		tm := tmfake.New()
		var out, errBuf bytes.Buffer
		code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil, tm)
		if code != ExitOK || errBuf.Len() != 0 || !tm.Installed() {
			t.Fatalf("code=%d installed=%v err=%q out=%q", code, tm.Installed(), errBuf.String(), out.String())
		}
		before, tell, _ := strings.Cut(out.String(), "\n\nOne step is left: ")
		if !strings.HasSuffix(tell, tellYourAIFiles+"\n\n"+strings.Replace(tellYourAI, yourAIPage, "", 1)+"\n") {
			t.Fatalf("expected the lines for the AI's instructions file at the end, got:\n%s", out.String())
		}
		lines := strings.Split(before, "\n")
		if len(lines) < 2 || lines[len(lines)-1] != timerLine || !strings.HasPrefix(lines[len(lines)-2], "SESSION ") {
			t.Fatalf("expected SESSION line then %q, got:\n%s", timerLine, out.String())
		}
	})

	t.Run("unsupported", func(t *testing.T) {
		prep(t)
		var out, errBuf bytes.Buffer
		code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil, errTimer{err: timer.ErrUnsupported})
		if code != ExitOK || errBuf.Len() != 0 {
			t.Fatalf("code=%d err=%q out=%q", code, errBuf.String(), out.String())
		}
		if strings.Contains(out.String()+errBuf.String(), timerLine) {
			t.Errorf("unexpected timer line when unsupported:\nout=%q\nerr=%q", out.String(), errBuf.String())
		}
	})

	t.Run("other_error", func(t *testing.T) {
		prep(t)
		var out, errBuf bytes.Buffer
		code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil, errTimer{err: errors.New("systemctl failed")})
		if code != ExitFail {
			t.Fatalf("code=%d, want %d (err=%q)", code, ExitFail, errBuf.String())
		}
		if strings.Contains(out.String()+errBuf.String(), timerLine) {
			t.Errorf("unexpected timer line on install error:\nout=%q\nerr=%q", out.String(), errBuf.String())
		}
	})
}

func TestSetupOffersToTellAI(t *testing.T) {
	ctx := context.Background()
	const lead = "One step is left: tell your AI about xs, or it won't know"
	short := strings.Replace(tellYourAI, yourAIPage, "", 1)
	if short == tellYourAI {
		t.Fatal("yourAIPage is not a part of tellYourAI")
	}
	// prep makes a home where Claude Code and agy have been used and Grok has not.
	prep := func(t *testing.T, installed bool) (claude, agy, grok string) {
		t.Helper()
		home := testkit.Env(t)
		projects := filepath.Join(home, ".claude", "projects")
		for _, dir := range []string{filepath.Dir(projects), filepath.Join(home, ".gemini", "antigravity-cli")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(testkit.Transcripts(t), projects); err != nil {
			t.Fatal(err)
		}
		if installed {
			docs := filepath.Join(home, ".local", "lib", "xs", "docs")
			if err := os.MkdirAll(docs, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(docs, "for-your-ai.md"), []byte("page"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(home, ".claude", "CLAUDE.md"), filepath.Join(home, ".gemini", "GEMINI.md"), filepath.Join(home, ".grok", "AGENTS.md")
	}
	run := func(t *testing.T, typed string, tm timer.Timer, want int) (out, errOut string) {
		t.Helper()
		var o, e bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: testkit.Terminal(t, typed), Out: &o, Err: &e}, nil, tm); code != want {
			t.Fatalf("code = %d, want %d\nout:\n%s\nerr:\n%s", code, want, o.String(), e.String())
		}
		return o.String(), e.String()
	}
	read := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	missing := func(t *testing.T, paths ...string) {
		t.Helper()
		for _, p := range paths {
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: stat err = %v, want it missing", p, err)
			}
		}
	}

	t.Run("yes_then_never_again", func(t *testing.T) {
		claude, agy, grok := prep(t, true)
		if err := os.WriteFile(claude, []byte("My rules."), 0o644); err != nil {
			t.Fatal(err)
		}
		out, _ := run(t, "yes\nyes\n", tmfake.New(), ExitOK)
		shown, _, asked := strings.Cut(out, "Type \"yes\" to add it: ")
		if !asked || !strings.Contains(shown, lead) || !strings.Contains(shown, tellYourAI) || !strings.Contains(shown, claude) || !strings.Contains(shown, agy) || strings.Contains(shown, grok) {
			t.Fatalf("the text and both files must be shown before the question:\n%s", out)
		}
		if got, want := read(t, claude), "My rules.\n\n"+tellYourAI+"\n"; got != want {
			t.Errorf("CLAUDE.md = %q, want %q", got, want)
		}
		if fi, err := os.Stat(claude); err != nil || fi.Mode().Perm() != 0o644 {
			t.Errorf("CLAUDE.md mode changed: %v, %v", fi, err)
		}
		if got := read(t, agy); got != tellYourAI+"\n" {
			t.Errorf("GEMINI.md = %q", got)
		}
		missing(t, grok, filepath.Dir(grok))
		before := read(t, claude) + read(t, agy)
		out, _ = run(t, "yes\nyes\n", tmfake.New(), ExitOK)
		if strings.Contains(out, lead) || !strings.Contains(out, "already name xs") || read(t, claude)+read(t, agy) != before {
			t.Errorf("the second run asked or wrote again:\n%s", out)
		}
	})

	t.Run("no", func(t *testing.T) {
		for _, answer := range []string{"no\n", "\n", " yes\n", "\x04"} {
			claude, agy, _ := prep(t, true)
			out, _ := run(t, "yes\n"+answer, tmfake.New(), ExitOK)
			if !strings.Contains(out, "Nothing was added.") {
				t.Errorf("answer %q:\n%s", answer, out)
			}
			missing(t, claude, agy)
		}
	})

	t.Run("setup_refused_asks_nothing", func(t *testing.T) {
		claude, agy, _ := prep(t, true)
		out, _ := run(t, "no\nyes\n", tmfake.New(), ExitFail)
		if strings.Contains(out, lead) {
			t.Errorf("asked after a no:\n%s", out)
		}
		missing(t, claude, agy)
	})

	t.Run("one_file_has_it_and_one_is_a_link", func(t *testing.T) {
		claude, agy, _ := prep(t, true)
		if err := os.WriteFile(claude, []byte("Use `xs -A WORDS`.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "dotfiles.md")
		if err := os.WriteFile(target, []byte("Mine.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, agy); err != nil {
			t.Fatal(err)
		}
		out, _ := run(t, "yes\nyes\n", tmfake.New(), ExitOK)
		if strings.Contains(out, claude) || read(t, claude) != "Use `xs -A WORDS`.\n" {
			t.Errorf("the file that names xs was offered or changed:\n%s", out)
		}
		if got, want := read(t, target), "Mine.\n\n"+tellYourAI+"\n"; got != want {
			t.Errorf("behind the link: %q, want %q", got, want)
		}
		if fi, err := os.Lstat(agy); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("the link is gone: %v, %v", fi, err)
		}
	})

	t.Run("own_build_has_no_page", func(t *testing.T) {
		claude, _, _ := prep(t, false)
		run(t, "yes\nyes\n", tmfake.New(), ExitOK)
		if got := read(t, claude); got != short+"\n" {
			t.Errorf("CLAUDE.md = %q, want %q", got, short+"\n")
		}
	})

	t.Run("asked_also_after_a_timer_error", func(t *testing.T) {
		claude, _, _ := prep(t, true)
		_, errOut := run(t, "yes\nyes\n", errTimer{err: errors.New("systemctl failed")}, ExitFail)
		if !strings.Contains(errOut, "systemctl failed") || read(t, claude) != tellYourAI+"\n" {
			t.Errorf("err = %q", errOut)
		}
	})

	t.Run("file_that_cannot_be_written", func(t *testing.T) {
		claude, _, _ := prep(t, true)
		if err := os.Mkdir(claude, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, errOut := run(t, "yes\nyes\n", tmfake.New(), ExitFail); !strings.Contains(errOut, "CLAUDE.md") {
			t.Errorf("err = %q, want the file named", errOut)
		}
	})
}

type noTimer struct{ errTimer }

func (noTimer) Supported() bool { return false }

func TestSetupSaysBeforeTheYesThatThereIsNoTimer(t *testing.T) {
	home := testkit.Env(t)
	writeSettings(t, home, config.Config{
		DataDir: filepath.Join(home, ".local", "share", "xs"),
		Sources: []config.Source{{Name: "claude", Kind: "claude", Path: testkit.Transcripts(t)}},
	})
	for _, tc := range []struct {
		tm   timer.Timer
		want bool
	}{{noTimer{errTimer{timer.ErrUnsupported}}, false}, {tmfake.New(), true}} {
		var out, errBuf bytes.Buffer
		setupWithTimer(context.Background(), IO{In: strings.NewReader("no\n"), Out: &out, Err: &errBuf}, nil, tc.tm)
		if got := strings.Contains(out.String(), "install the systemd user timer"); got != tc.want {
			t.Errorf("promises a timer: %v, want %v\n%s", got, tc.want, out.String())
		}
		if got := strings.Contains(out.String(), "run xs collect every 15 minutes yourself"); got == tc.want {
			t.Errorf("says to collect yourself: %v, want %v\n%s", got, !tc.want, out.String())
		}
	}
}

func TestPagesShowTheSetupLines(t *testing.T) {
	for _, page := range []string{"README.md", "docs/guide.md", "docs/for-your-ai.md", "docs/install.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", page))
		if err != nil {
			t.Fatal(err)
		}
		if text := string(data); !strings.Contains(text, tellYourAI) || !strings.Contains(text, tellYourAIFiles) {
			t.Errorf("%s doesn't show the same lines for the AI's instructions file as xs setup", page)
		}
	}
}
