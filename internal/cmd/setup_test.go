package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"xs/internal/ask"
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
	wantSummary := "3 sessions are searchable now.\nThe timer is on.\nTry: xs -A WORDS\n"
	if !strings.Contains(tail1, wantSummary) {
		t.Errorf("first run missing summary %q:\n%s", wantSummary, tail1)
	}
	for _, line := range strings.Split(tail1, "\n") {
		if strings.HasPrefix(line, "SESSION ") {
			t.Errorf("first run printed raw SESSION line: %q", line)
		}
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
	if !strings.Contains(tail2, wantSummary) {
		t.Errorf("second run missing summary %q:\n%s", wantSummary, tail2)
	}
	for _, line := range strings.Split(tail2, "\n") {
		if strings.HasPrefix(line, "SESSION ") {
			t.Errorf("second run printed raw SESSION line: %q", line)
		}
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
		t.Setenv("PATH", t.TempDir())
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
		for _, args := range [][]string{{"extra"}, {"--yes"}} {
			var out, errBuf bytes.Buffer
			if code := Setup(ctx, IO{Out: &out, Err: &errBuf}, args); code != ExitUsage {
				t.Errorf("Setup(%v) = %d, want %d", args, code, ExitUsage)
			}
			if out.Len() != 0 || !strings.Contains(errBuf.String(), "Usage:") {
				t.Errorf("Setup(%v) out=%q err=%q", args, out.String(), errBuf.String())
			}
		}
		var out, errBuf bytes.Buffer
		if code := Setup(ctx, IO{Out: &out, Err: &errBuf}, []string{"-h"}); code != ExitOK {
			t.Errorf("Setup([-h]) = %d, want %d", code, ExitOK)
		}
		if out.Len() == 0 || errBuf.Len() != 0 {
			t.Errorf("Setup([-h]) out=%q err=%q, want non-empty stdout and empty stderr", out.String(), errBuf.String())
		}
	})
}

type errTimer struct {
	err error
}

func (e errTimer) Install(context.Context) error { return e.err }

func TestSetupTimerLastLine(t *testing.T) {
	ctx := context.Background()
	const timerLine = "The timer is on."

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
		wantTail := "3 sessions are searchable now.\nThe timer is on.\nTry: xs -A WORDS"
		if !strings.HasSuffix(before, wantTail) {
			t.Fatalf("expected suffix %q, got:\n%s", wantTail, out.String())
		}
		for _, line := range strings.Split(before, "\n") {
			if strings.HasPrefix(line, "SESSION ") {
				t.Fatalf("unexpected SESSION line:\n%s", out.String())
			}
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
		if !strings.Contains(out.String(), "3 sessions are searchable now.\nTry: xs -A WORDS\n") {
			t.Errorf("missing summary without timer:\nout=%q", out.String())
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
	run := func(t *testing.T, answers []string, tm timer.Timer, want int) (out, errOut string) {
		t.Helper()
		var o, e bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: testkit.TerminalAnswers(t, answers...), Out: &o, Err: &e}, nil, tm); code != want {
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
		if err := os.Chmod(claude, 0o644); err != nil {
			t.Fatal(err)
		}
		out, _ := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
		shown, _, asked := strings.Cut(out, "Add it? [Y/n] ")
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
		out, _ = run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
		if strings.Contains(out, lead) || !strings.Contains(out, "already name xs") || read(t, claude)+read(t, agy) != before {
			t.Errorf("the second run asked or wrote again:\n%s", out)
		}
	})

	t.Run("no", func(t *testing.T) {
		for _, answer := range []string{"no\n", "n\n", "q\n", " a\n", " yes\n", "\x04"} {
			claude, agy, _ := prep(t, true)
			out, _ := run(t, []string{"yes\n", answer}, tmfake.New(), ExitOK)
			if !strings.Contains(out, "Nothing was added.") {
				t.Errorf("answer %q:\n%s", answer, out)
			}
			missing(t, claude, agy)
		}
	})

	t.Run("setup_refused_asks_nothing", func(t *testing.T) {
		claude, agy, _ := prep(t, true)
		out, _ := run(t, []string{"no\n", "yes\n"}, tmfake.New(), ExitFail)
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
		out, _ := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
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
		run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
		if got := read(t, claude); got != short+"\n" {
			t.Errorf("CLAUDE.md = %q, want %q", got, short+"\n")
		}
	})

	t.Run("asked_also_after_a_timer_error", func(t *testing.T) {
		claude, _, _ := prep(t, true)
		_, errOut := run(t, []string{"yes\n", "yes\n"}, errTimer{err: errors.New("systemctl failed")}, ExitFail)
		if !strings.Contains(errOut, "systemctl failed") || read(t, claude) != tellYourAI+"\n" {
			t.Errorf("err = %q", errOut)
		}
	})

	t.Run("file_that_cannot_be_written", func(t *testing.T) {
		claude, _, _ := prep(t, true)
		if err := os.Mkdir(claude, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitFail); !strings.Contains(errOut, "CLAUDE.md") {
			t.Errorf("err = %q, want the file named", errOut)
		}
	})

	prepAll := func(t *testing.T) (claude, agy, grok string) {
		t.Helper()
		claude, agy, grok = prep(t, true)
		if err := os.MkdirAll(filepath.Join(filepath.Dir(grok), "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
		return claude, agy, grok
	}
	assertSymlink := func(t *testing.T, path string) {
		t.Helper()
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: symlink is gone: %v, %v", path, fi, err)
		}
	}

	t.Run("folder_in_each_position", func(t *testing.T) {
		for badIdx, name := range []string{"first", "second", "third"} {
			t.Run(name, func(t *testing.T) {
				claude, agy, grok := prepAll(t)
				files := []string{claude, agy, grok}
				if err := os.Mkdir(files[badIdx], 0o700); err != nil {
					t.Fatal(err)
				}
				out, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitFail)
				if !strings.Contains(errOut, files[badIdx]) {
					t.Errorf("err = %q, want bad file %q named", errOut, files[badIdx])
				}
				if !strings.Contains(strings.ToLower(errOut), "directory") {
					t.Errorf("err = %q, want directory reason", errOut)
				}
				prompt, _, asked := strings.Cut(out, "Add it? [Y/n] ")
				if !asked {
					t.Fatalf("did not ask to add to the other files:\n%s", out)
				}
				if strings.Contains(prompt, files[badIdx]) {
					t.Errorf("prompt offered unreadable file %q:\n%s", files[badIdx], prompt)
				}
				if !strings.Contains(out, "A new session knows about xs from now on") {
					t.Errorf("output missing final session line:\n%s", out)
				}
				for i, f := range files {
					if i == badIdx {
						continue
					}
					if got, want := read(t, f), tellYourAI+"\n"; got != want {
						t.Errorf("good file %s = %q, want %q", f, got, want)
					}
				}

				out2, errOut2 := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitFail)
				if !strings.Contains(errOut2, files[badIdx]) {
					t.Errorf("second run err = %q, want bad file %q named", errOut2, files[badIdx])
				}
				if strings.Contains(out2, lead) {
					t.Errorf("second run offered again:\n%s", out2)
				}
				for i, f := range files {
					if i == badIdx {
						continue
					}
					if got, want := read(t, f), tellYourAI+"\n"; got != want {
						t.Errorf("second run good file %s = %q, want %q", f, got, want)
					}
				}
			})
		}
	})

	t.Run("unwritable_file", func(t *testing.T) {
		t.Run("one_fails_others_get_text", func(t *testing.T) {
			claude, agy, grok := prepAll(t)
			if err := os.WriteFile(claude, []byte("Existing.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			orig := appendInstructionFile
			t.Cleanup(func() { appendInstructionFile = orig })
			appendInstructionFile = func(path, text string) error {
				if path == claude {
					return errors.New("permission denied\x1b[31m\nfake")
				}
				return orig(path, text)
			}
			out, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitFail)
			wantErr := fmt.Sprintf("Couldn't add to %q: permission denied fake. Put the text there yourself.", claude)
			if !strings.Contains(errOut, wantErr) {
				t.Errorf("err = %q, want %q", errOut, wantErr)
			}
			if strings.Contains(out, "\x1b") || strings.Contains(errOut, "\x1b") {
				t.Errorf("escape leaked: out=%q err=%q", out, errOut)
			}
			if got := read(t, claude); got != "Existing.\n" {
				t.Errorf("CLAUDE.md = %q, want %q", got, "Existing.\n")
			}
			for _, f := range []string{agy, grok} {
				if got, want := read(t, f), tellYourAI+"\n"; got != want {
					t.Errorf("%s = %q, want %q", f, got, want)
				}
			}
			if !strings.Contains(out, "A new session knows about xs from now on") {
				t.Errorf("output missing final session line:\n%s", out)
			}
		})

		t.Run("all_fail_no_last_line", func(t *testing.T) {
			claude, agy, grok := prepAll(t)
			orig := appendInstructionFile
			t.Cleanup(func() { appendInstructionFile = orig })
			appendInstructionFile = func(path, text string) error {
				return errors.New("read-only file system")
			}
			out, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitFail)
			for _, f := range []string{claude, agy, grok} {
				wantErr := fmt.Sprintf("Couldn't add to %q: read-only file system. Put the text there yourself.", f)
				if !strings.Contains(errOut, wantErr) {
					t.Errorf("err = %q, want %q", errOut, wantErr)
				}
			}
			if strings.Contains(out, "A new session knows about xs from now on") {
				t.Errorf("unexpected final session line when nothing was written:\n%s", out)
			}
		})
	})

	t.Run("linked_files_written_once", func(t *testing.T) {
		t.Run("gemini_link_to_claude_existing", func(t *testing.T) {
			claude, agy, _ := prep(t, true)
			if err := os.WriteFile(claude, []byte("Rules.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(claude, agy); err != nil {
				t.Fatal(err)
			}
			out, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
			if errOut != "" {
				t.Errorf("err = %q, want empty", errOut)
			}
			got := read(t, claude)
			if want := "Rules.\n\n" + tellYourAI + "\n"; got != want {
				t.Errorf("CLAUDE.md = %q, want %q", got, want)
			}
			if count := strings.Count(got, "xs -A"); count != 1 {
				t.Errorf("xs -A count = %d, want 1", count)
			}
			assertSymlink(t, agy)
			if want := fmt.Sprintf("Already in %q.", agy); !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		})

		t.Run("gemini_link_to_claude_missing", func(t *testing.T) {
			claude, agy, _ := prep(t, true)
			if err := os.Symlink(claude, agy); err != nil {
				t.Fatal(err)
			}
			out, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
			if errOut != "" {
				t.Errorf("err = %q, want empty", errOut)
			}
			if got, want := read(t, claude), tellYourAI+"\n"; got != want {
				t.Errorf("CLAUDE.md = %q, want %q", got, want)
			}
			assertSymlink(t, agy)
			if want := fmt.Sprintf("Already in %q.", agy); !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		})

		t.Run("both_links_to_existing_third", func(t *testing.T) {
			claude, agy, _ := prep(t, true)
			shared := filepath.Join(t.TempDir(), "shared.md")
			if err := os.WriteFile(shared, []byte("Shared.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(shared, claude); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(shared, agy); err != nil {
				t.Fatal(err)
			}
			out, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
			if errOut != "" {
				t.Errorf("err = %q, want empty", errOut)
			}
			if got, want := read(t, shared), "Shared.\n\n"+tellYourAI+"\n"; got != want {
				t.Errorf("shared.md = %q, want %q", got, want)
			}
			assertSymlink(t, claude)
			assertSymlink(t, agy)
			if want := fmt.Sprintf("Already in %q.", agy); !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		})

		t.Run("both_links_to_missing_third", func(t *testing.T) {
			claude, agy, _ := prep(t, true)
			shared := filepath.Join(t.TempDir(), "shared.md")
			if err := os.Symlink(shared, claude); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(shared, agy); err != nil {
				t.Fatal(err)
			}
			out, errOut := run(t, []string{"yes\n", "yes\n"}, tmfake.New(), ExitOK)
			if errOut != "" {
				t.Errorf("err = %q, want empty", errOut)
			}
			if got, want := read(t, shared), tellYourAI+"\n"; got != want {
				t.Errorf("shared.md = %q, want %q", got, want)
			}
			assertSymlink(t, claude)
			assertSymlink(t, agy)
			if want := fmt.Sprintf("Already in %q.", agy); !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		})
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

func TestSetupSaysBeforeTheYesForLaunchd(t *testing.T) {
	home := testkit.Env(t)
	writeSettings(t, home, config.Config{
		DataDir: filepath.Join(home, ".local", "share", "xs"),
		Sources: []config.Source{{Name: "claude", Kind: "claude", Path: testkit.Transcripts(t)}},
	})
	for _, tc := range []struct {
		name     string
		exitCode string
		want     string
	}{
		{
			name:     "supported",
			exitCode: "0",
			want:     "- install the launchd job xs-collect to collect every 15 minutes while you are logged in\n",
		},
		{
			name:     "not_supported",
			exitCode: "113",
			want:     "- not collect by itself: the timer needs a login on the Mac's own screen, so run xs setup again there, or run xs collect yourself\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			script := "#!/bin/sh\nexit " + tc.exitCode + "\n"
			if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir)

			var out, errBuf bytes.Buffer
			setupWithTimer(context.Background(), IO{In: strings.NewReader("no\n"), Out: &out, Err: &errBuf}, nil, timer.NewLaunchd())
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output missing %q:\n%s", tc.want, out.String())
			}
			if strings.Contains(out.String(), "systemd") {
				t.Errorf("unexpected systemd text for launchd:\n%s", out.String())
			}
		})
	}
}

func TestSetupWithSystemctlBusError(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	home := testkit.Env(t)
	writeSettings(t, home, config.Config{
		DataDir: filepath.Join(home, ".local", "share", "xs"),
		Sources: []config.Source{{Name: "claude", Kind: "claude", Path: testkit.Transcripts(t)}},
	})

	binDir := t.TempDir()
	fakeSystemctl := filepath.Join(binDir, "systemctl")
	script := "#!/bin/sh\necho \"Failed to connect to bus: No such file or directory\" >&2\nexit 1\n"
	if err := os.WriteFile(fakeSystemctl, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake systemctl: %v", err)
	}
	pathEnv := binDir
	if old := os.Getenv("PATH"); old != "" {
		pathEnv = binDir + string(os.PathListSeparator) + old
	}
	t.Setenv("PATH", pathEnv)
	if got, err := exec.LookPath("systemctl"); err != nil || got != fakeSystemctl {
		t.Fatalf("exec.LookPath(systemctl) = %q, %v; want %q", got, err, fakeSystemctl)
	}

	var out, errBuf bytes.Buffer
	code := Setup(context.Background(), IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil)
	if code != ExitOK || errBuf.Len() != 0 {
		t.Fatalf("code=%d err=%q out=%q", code, errBuf.String(), out.String())
	}

	beforeYes, afterYes, asked := strings.Cut(out.String(), "Continue? [Y/n] ")
	if !asked {
		t.Fatalf("setup output missing prompt:\n%s", out.String())
	}
	if !strings.Contains(beforeYes, "the timer needs systemd, which isn't running here") {
		t.Errorf("before yes missing running-here message:\n%s", beforeYes)
	}
	if !strings.Contains(beforeYes, "run xs collect every 15 minutes yourself") {
		t.Errorf("before yes missing manual collect message:\n%s", beforeYes)
	}
	if strings.Contains(beforeYes, "install the systemd user timer") {
		t.Errorf("before yes unexpectedly promised a timer:\n%s", beforeYes)
	}
	if strings.Contains(afterYes, "The timer is on.") {
		t.Errorf("after yes unexpectedly said timer is on:\n%s", afterYes)
	}

	unitDir := filepath.Join(home, ".config", "systemd", "user")
	for _, unit := range []string{"xs-collect.service", "xs-collect.timer"} {
		path := filepath.Join(unitDir, unit)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s not to exist, got err=%v", path, err)
		}
	}
}

func setProgramExecutable(t *testing.T, fn func() (string, error)) {
	t.Helper()
	orig := programExecutable
	programExecutable = fn
	t.Cleanup(func() { programExecutable = orig })
}

func setArgs0(t *testing.T, arg0 string) {
	t.Helper()
	orig := append([]string(nil), os.Args...)
	os.Args = append([]string{arg0}, orig[1:]...)
	t.Cleanup(func() { os.Args = orig })
}

func TestSetupGuideLocation(t *testing.T) {
	ctx := context.Background()
	prep := func(t *testing.T, homeGuide, shareGuide bool) (claude, wantShareGuide string) {
		t.Helper()
		home := testkit.Env(t)
		projects := filepath.Join(home, ".claude", "projects")
		if err := os.MkdirAll(filepath.Dir(projects), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(testkit.Transcripts(t), projects); err != nil {
			t.Fatal(err)
		}
		prefix := filepath.Join(t.TempDir(), "usr")
		exe := filepath.Join(prefix, "bin", "xs")
		if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", t.TempDir())
		setArgs0(t, "xs")
		setProgramExecutable(t, func() (string, error) { return exe, nil })

		wantShareGuide = filepath.Join(prefix, "share", "xs", "docs", "for-your-ai.md")
		if shareGuide {
			if err := os.MkdirAll(filepath.Dir(wantShareGuide), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(wantShareGuide, []byte("share guide"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if homeGuide {
			homeGuidePath := filepath.Join(home, ".local", "lib", "xs", "docs", "for-your-ai.md")
			if err := os.MkdirAll(filepath.Dir(homeGuidePath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(homeGuidePath, []byte("home guide"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(home, ".claude", "CLAUDE.md"), wantShareGuide
	}

	run := func(t *testing.T) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: testkit.TerminalAnswers(t, "yes\n", "yes\n"), Out: &out, Err: &errBuf}, nil, tmfake.New()); code != ExitOK {
			t.Fatalf("code = %d, want %d\nout:\n%s\nerr:\n%s", code, ExitOK, out.String(), errBuf.String())
		}
		return out.String()
	}

	read := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	t.Run("share_only", func(t *testing.T) {
		claude, wantGuide := prep(t, false, true)
		out := run(t)
		wantText := fmt.Sprintf("%s How to use it well: `%s`.", tellYourAIBase, wantGuide)
		if !strings.Contains(out, wantText) {
			t.Errorf("stdout missing %q:\n%s", wantText, out)
		}
		if got := read(t, claude); got != wantText+"\n" {
			t.Errorf("CLAUDE.md = %q, want %q", got, wantText+"\n")
		}
		if strings.Contains(out, "~/.local/lib/xs/docs/for-your-ai.md") {
			t.Errorf("stdout unexpectedly named home guide:\n%s", out)
		}
	})

	t.Run("both_places", func(t *testing.T) {
		claude, shareGuide := prep(t, true, true)
		out := run(t)
		if !strings.Contains(out, tellYourAI) {
			t.Errorf("stdout missing %q:\n%s", tellYourAI, out)
		}
		if got := read(t, claude); got != tellYourAI+"\n" {
			t.Errorf("CLAUDE.md = %q, want %q", got, tellYourAI+"\n")
		}
		if strings.Contains(out, shareGuide) || strings.Contains(read(t, claude), shareGuide) {
			t.Errorf("unexpectedly named share guide %q:\n%s", shareGuide, out)
		}
	})

	t.Run("neither", func(t *testing.T) {
		claude, _ := prep(t, false, false)
		out := run(t)
		if got := read(t, claude); got != tellYourAIBase+"\n" {
			t.Errorf("CLAUDE.md = %q, want %q", got, tellYourAIBase+"\n")
		}
		if strings.Contains(out, "How to use it well:") || strings.Contains(read(t, claude), "How to use it well:") {
			t.Errorf("unexpected guide sentence:\n%s", out)
		}
	})
}

func TestSetupGuideBesideSymlink(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(t *testing.T, binDir, link string)
	}{
		{
			name: "via_path",
			setup: func(t *testing.T, binDir, link string) {
				t.Setenv("PATH", binDir)
				setArgs0(t, "xs")
			},
		},
		{
			name: "via_args0",
			setup: func(t *testing.T, binDir, link string) {
				t.Setenv("PATH", t.TempDir())
				setArgs0(t, link)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			projects := filepath.Join(home, ".claude", "projects")
			if err := os.MkdirAll(filepath.Dir(projects), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(testkit.Transcripts(t), projects); err != nil {
				t.Fatal(err)
			}

			prefix := t.TempDir()
			realExe := filepath.Join(prefix, "Cellar", "xs", "0.4.0", "bin", "xs")
			realShare := filepath.Join(prefix, "Cellar", "xs", "0.4.0", "share", "xs")
			realGuide := filepath.Join(realShare, "docs", "for-your-ai.md")
			for _, d := range []string{filepath.Dir(realExe), filepath.Dir(realGuide)} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(realExe, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(realGuide, []byte("guide"), 0o600); err != nil {
				t.Fatal(err)
			}

			binDir := filepath.Join(prefix, "bin")
			shareDir := filepath.Join(prefix, "share")
			for _, d := range []string{binDir, shareDir} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(binDir, "xs")
			if err := os.Symlink(realExe, link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(realShare, filepath.Join(shareDir, "xs")); err != nil {
				t.Fatal(err)
			}

			tc.setup(t, binDir, link)
			setProgramExecutable(t, func() (string, error) { return realExe, nil })

			var out, errBuf bytes.Buffer
			if code := setupWithTimer(ctx, IO{In: testkit.TerminalAnswers(t, "yes\n", "yes\n"), Out: &out, Err: &errBuf}, nil, tmfake.New()); code != ExitOK {
				t.Fatalf("code = %d, want %d\nout:\n%s\nerr:\n%s", code, ExitOK, out.String(), errBuf.String())
			}

			wantGuide := filepath.Join(prefix, "share", "xs", "docs", "for-your-ai.md")
			wantText := fmt.Sprintf("%s How to use it well: `%s`.", tellYourAIBase, wantGuide)
			claude := filepath.Join(home, ".claude", "CLAUDE.md")
			data, err := os.ReadFile(claude)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			if got != wantText+"\n" {
				t.Errorf("CLAUDE.md = %q, want %q", got, wantText+"\n")
			}
			if !strings.Contains(out.String(), wantText) {
				t.Errorf("stdout missing %q:\n%s", wantText, out.String())
			}
			for _, forbidden := range []string{"Cellar", "0.4.0"} {
				if strings.Contains(got, forbidden) || strings.Contains(out.String(), forbidden) {
					t.Errorf("output leaked versioned path fragment %q:\nCLAUDE.md=%s\nstdout=%s", forbidden, got, out.String())
				}
			}
		})
	}
}

func TestPagesShowTheSetupLines(t *testing.T) {
	for _, page := range []string{"docs/install.md", "docs/for-your-ai.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", page))
		if err != nil {
			t.Fatal(err)
		}
		if text := string(data); !strings.Contains(text, tellYourAI) || !strings.Contains(text, tellYourAIFiles) {
			t.Errorf("%s doesn't show the same lines for the AI's instructions file as xs setup", page)
		}
	}
}

func setBuildVersion(t *testing.T, v string) {
	t.Helper()
	orig := BuildVersion
	BuildVersion = v
	t.Cleanup(func() { BuildVersion = orig })
}

func TestSetupOtherXSInPATH(t *testing.T) {
	ctx := context.Background()

	prep := func(t *testing.T) (home, realExe, localLink string) {
		t.Helper()
		home = testkit.Env(t)
		writeSettings(t, home, config.Config{
			DataDir: filepath.Join(home, ".local", "share", "xs"),
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: testkit.Transcripts(t)}},
		})
		realExe = filepath.Join(home, ".local", "lib", "xs", "v0.1.3", "xs")
		localLink = filepath.Join(home, ".local", "bin", "xs")
		for _, d := range []string{filepath.Dir(realExe), filepath.Dir(localLink)} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(realExe, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realExe, localLink); err != nil {
			t.Fatal(err)
		}
		setBuildVersion(t, "v0.1.3")
		setProgramExecutable(t, func() (string, error) { return realExe, nil })
		setArgs0(t, "xs")
		return home, realExe, localLink
	}

	writeOther := func(t *testing.T, dir, marker string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "xs")
		script := "#!/bin/sh\necho ran > " + marker + "\n"
		if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	run := func(t *testing.T) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: strings.NewReader("yes\n"), Out: &out, Err: &errBuf}, nil, tmfake.New()); code != ExitOK {
			t.Fatalf("code = %d, want %d\nout:\n%s\nerr:\n%s", code, ExitOK, out.String(), errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Fatalf("unexpected stderr: %q", errBuf.String())
		}
		return out.String()
	}

	t.Run("other_after_running", func(t *testing.T) {
		_, realExe, localLink := prep(t)
		otherDir := filepath.Join(t.TempDir(), "usr", "bin")
		marker := filepath.Join(t.TempDir(), "ran")
		other := writeOther(t, otherDir, marker)
		t.Setenv("PATH", strings.Join([]string{filepath.Dir(realExe), otherDir}, string(os.PathListSeparator)))

		out := run(t)
		want := fmt.Sprintf("There is another xs: %q. This one is %q, version v0.1.3. Keep only one: docs/install.md says how to remove the other.\n", other, localLink)
		if !strings.HasPrefix(out, want) {
			t.Fatalf("output did not start with %q:\n%s", want, out)
		}
		if got := strings.Count(out, "There is another xs:"); got != 1 {
			t.Errorf("warning count = %d, want 1:\n%s", got, out)
		}
		if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("other xs was executed: stat err = %v", err)
		}
	})

	t.Run("other_before_running", func(t *testing.T) {
		_, realExe, localLink := prep(t)
		otherDir := filepath.Join(t.TempDir(), "usr", "bin")
		marker := filepath.Join(t.TempDir(), "ran")
		other := writeOther(t, otherDir, marker)
		setArgs0(t, realExe)
		t.Setenv("PATH", strings.Join([]string{otherDir, filepath.Dir(realExe)}, string(os.PathListSeparator)))

		out := run(t)
		want := fmt.Sprintf("There is another xs: %q. This one is %q, version v0.1.3. Keep only one: docs/install.md says how to remove the other.\n", other, localLink)
		if !strings.HasPrefix(out, want) {
			t.Fatalf("output did not start with %q:\n%s", want, out)
		}
		if got := strings.Count(out, "There is another xs:"); got != 1 {
			t.Errorf("warning count = %d, want 1:\n%s", got, out)
		}
		if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("other xs was executed: stat err = %v", err)
		}
	})

	t.Run("link_to_running_and_duplicate_other_and_non_exec", func(t *testing.T) {
		_, realExe, localLink := prep(t)
		tmp := t.TempDir()
		linkDir := filepath.Join(tmp, "linkdir")
		nonExecDir := filepath.Join(tmp, "nonexec")
		dirEntry := filepath.Join(tmp, "direntry")
		danglingDir := filepath.Join(tmp, "dangling")
		otherDir := filepath.Join(tmp, "usrbin")
		otherAlias := filepath.Join(tmp, "bin")
		for _, d := range []string{linkDir, nonExecDir, filepath.Join(dirEntry, "xs"), danglingDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(realExe, filepath.Join(linkDir, "xs")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nonExecDir, "xs"), []byte("not exec"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(tmp, "missing-target"), filepath.Join(danglingDir, "xs")); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(tmp, "ran")
		other := writeOther(t, otherDir, marker)
		if err := os.Symlink(otherDir, otherAlias); err != nil {
			t.Fatal(err)
		}
		pathEnv := strings.Join([]string{
			linkDir,
			nonExecDir,
			dirEntry,
			danglingDir,
			otherDir,
			otherAlias,
			filepath.Dir(realExe),
		}, string(os.PathListSeparator))
		t.Setenv("PATH", pathEnv)

		out := run(t)
		want := fmt.Sprintf("There is another xs: %q. This one is %q, version v0.1.3. Keep only one: docs/install.md says how to remove the other.\n", other, localLink)
		if !strings.HasPrefix(out, want) {
			t.Fatalf("output did not start with %q:\n%s", want, out)
		}
		if got := strings.Count(out, "There is another xs:"); got != 1 {
			t.Errorf("warning count = %d, want 1:\n%s", got, out)
		}
		for _, ignored := range []string{linkDir, nonExecDir, dirEntry, danglingDir, otherAlias} {
			if strings.Contains(out, ignored) {
				t.Errorf("output unexpectedly named %q:\n%s", ignored, out)
			}
		}
		if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("other xs was executed: stat err = %v", err)
		}
	})

	t.Run("two_other_binaries_in_path_order", func(t *testing.T) {
		_, realExe, localLink := prep(t)
		tmp := t.TempDir()
		firstDir := filepath.Join(tmp, "first")
		secondDir := filepath.Join(tmp, "second")
		marker := filepath.Join(tmp, "ran")
		first := writeOther(t, firstDir, marker)
		second := writeOther(t, secondDir, marker)
		t.Setenv("PATH", strings.Join([]string{firstDir, filepath.Dir(realExe), secondDir}, string(os.PathListSeparator)))

		out := run(t)
		want := fmt.Sprintf(
			"There is another xs: %q. This one is %q, version v0.1.3. Keep only one: docs/install.md says how to remove the other.\n"+
				"There is another xs: %q. This one is %q, version v0.1.3. Keep only one: docs/install.md says how to remove the other.\n",
			first, localLink, second, localLink,
		)
		if !strings.HasPrefix(out, want) {
			t.Fatalf("output did not start with %q:\n%s", want, out)
		}
		if got := strings.Count(out, "There is another xs:"); got != 2 {
			t.Errorf("warning count = %d, want 2:\n%s", got, out)
		}
		if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("other xs was executed: stat err = %v", err)
		}
	})

	t.Run("only_running_and_link_no_warning", func(t *testing.T) {
		_, realExe, localLink := prep(t)
		t.Setenv("PATH", strings.Join([]string{filepath.Dir(localLink), filepath.Dir(realExe)}, string(os.PathListSeparator)))

		out := run(t)
		if strings.Contains(out, "There is another xs:") {
			t.Errorf("unexpected warning:\n%s", out)
		}
	})
}

func TestSetupAIGuidePathGone(t *testing.T) {
	ctx := context.Background()
	prep := func(t *testing.T, withAgy, homeGuide, shareGuide bool) (claude, agy, wantShareGuide string) {
		t.Helper()
		home := testkit.Env(t)
		projects := filepath.Join(home, ".claude", "projects")
		dirs := []string{filepath.Dir(projects)}
		if withAgy {
			dirs = append(dirs, filepath.Join(home, ".gemini", "antigravity-cli"))
		}
		for _, d := range dirs {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(testkit.Transcripts(t), projects); err != nil {
			t.Fatal(err)
		}
		prefix := filepath.Join(t.TempDir(), "usr")
		exe := filepath.Join(prefix, "bin", "xs")
		if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", t.TempDir())
		setArgs0(t, "xs")
		setProgramExecutable(t, func() (string, error) { return exe, nil })

		wantShareGuide = filepath.Join(prefix, "share", "xs", "docs", "for-your-ai.md")
		if shareGuide {
			if err := os.MkdirAll(filepath.Dir(wantShareGuide), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(wantShareGuide, []byte("share guide"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if homeGuide {
			homeGuideFile := filepath.Join(home, ".local", "lib", "xs", "docs", "for-your-ai.md")
			if err := os.MkdirAll(filepath.Dir(homeGuideFile), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(homeGuideFile, []byte("home guide"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(home, ".claude", "CLAUDE.md"), filepath.Join(home, ".gemini", "GEMINI.md"), wantShareGuide
	}

	writeFile := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	readFile := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	run := func(t *testing.T) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		if code := setupWithTimer(ctx, IO{In: testkit.TerminalAnswers(t, "yes\n", "yes\n"), Out: &out, Err: &errBuf}, nil, tmfake.New()); code != ExitOK {
			t.Fatalf("code = %d, want %d\nout:\n%s\nerr:\n%s", code, ExitOK, out.String(), errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Fatalf("unexpected stderr: %q", errBuf.String())
		}
		return out.String()
	}

	t.Run("dead_tilde_path", func(t *testing.T) {
		claude, _, shareGuide := prep(t, false, false, true)
		orig := tellYourAI + "\n"
		writeFile(t, claude, orig)

		out := run(t)
		want := fmt.Sprintf("\n%q names a page that is gone: `~/.local/lib/xs/docs/for-your-ai.md`. Change it to: `%s`\n", claude, shareGuide)
		if !strings.HasSuffix(out, want) {
			t.Fatalf("output did not end with %q:\n%s", want, out)
		}
		if strings.Contains(out, "already name xs") || strings.Contains(out, "One step is left:") {
			t.Errorf("unexpected extra AI instructions message:\n%s", out)
		}
		if got := readFile(t, claude); got != orig {
			t.Errorf("CLAUDE.md changed: got %q, want %q", got, orig)
		}
	})

	t.Run("dead_path_with_other_healthy_file", func(t *testing.T) {
		claude, agy, shareGuide := prep(t, true, false, true)
		deadPath := filepath.Join(t.TempDir(), "old", "for-your-ai.md")
		claudeOrig := fmt.Sprintf("%s How to use it well: `%s`.\n", tellYourAIBase, deadPath)
		agyOrig := fmt.Sprintf("%s How to use it well: `%s`.\n", tellYourAIBase, shareGuide)
		writeFile(t, claude, claudeOrig)
		writeFile(t, agy, agyOrig)

		out := run(t)
		want := fmt.Sprintf("\n%q names a page that is gone: `%s`. Change it to: `%s`\nThe other instructions files already name xs.\n", claude, deadPath, shareGuide)
		if !strings.HasSuffix(out, want) {
			t.Fatalf("output did not end with %q:\n%s", want, out)
		}
		if strings.Contains(out, agy) {
			t.Errorf("healthy file %q unexpectedly named:\n%s", agy, out)
		}
		if got := readFile(t, claude); got != claudeOrig {
			t.Errorf("CLAUDE.md changed: got %q, want %q", got, claudeOrig)
		}
		if got := readFile(t, agy); got != agyOrig {
			t.Errorf("GEMINI.md changed: got %q, want %q", got, agyOrig)
		}
	})

	t.Run("dead_path_with_other_missing_file", func(t *testing.T) {
		claude, agy, shareGuide := prep(t, true, false, true)
		claudeOrig := tellYourAI + "\n"
		writeFile(t, claude, claudeOrig)

		out := run(t)
		wantLine := fmt.Sprintf("\n%q names a page that is gone: `~/.local/lib/xs/docs/for-your-ai.md`. Change it to: `%s`\n", claude, shareGuide)
		if !strings.Contains(out, wantLine) {
			t.Fatalf("output missing %q:\n%s", wantLine, out)
		}
		if got := readFile(t, claude); got != claudeOrig {
			t.Errorf("CLAUDE.md changed: got %q, want %q", got, claudeOrig)
		}
		wantAgy := fmt.Sprintf("%s How to use it well: `%s`.\n", tellYourAIBase, shareGuide)
		if got := readFile(t, agy); got != wantAgy {
			t.Errorf("GEMINI.md = %q, want %q", got, wantAgy)
		}
	})

	t.Run("existing_tilde_path", func(t *testing.T) {
		claude, _, _ := prep(t, false, true, true)
		orig := tellYourAI + "\n"
		writeFile(t, claude, orig)

		out := run(t)
		if !strings.HasSuffix(out, "\nYour AI's instructions already name xs.\n") {
			t.Fatalf("unexpected output:\n%s", out)
		}
		if strings.Contains(out, "names a page that is gone") {
			t.Errorf("unexpected dead-path message:\n%s", out)
		}
		if got := readFile(t, claude); got != orig {
			t.Errorf("CLAUDE.md changed: got %q, want %q", got, orig)
		}
	})

	t.Run("existing_absolute_path", func(t *testing.T) {
		claude, _, shareGuide := prep(t, false, false, true)
		orig := fmt.Sprintf("%s How to use it well: `%s`.\n", tellYourAIBase, shareGuide)
		writeFile(t, claude, orig)

		out := run(t)
		if !strings.HasSuffix(out, "\nYour AI's instructions already name xs.\n") {
			t.Fatalf("unexpected output:\n%s", out)
		}
		if strings.Contains(out, "names a page that is gone") {
			t.Errorf("unexpected dead-path message:\n%s", out)
		}
		if got := readFile(t, claude); got != orig {
			t.Errorf("CLAUDE.md changed: got %q, want %q", got, orig)
		}
	})

	t.Run("no_path_in_text", func(t *testing.T) {
		claude, _, _ := prep(t, false, false, true)
		orig := tellYourAIBase + "\n"
		writeFile(t, claude, orig)

		out := run(t)
		if !strings.HasSuffix(out, "\nYour AI's instructions already name xs.\n") {
			t.Fatalf("unexpected output:\n%s", out)
		}
		if strings.Contains(out, "names a page that is gone") {
			t.Errorf("unexpected dead-path message:\n%s", out)
		}
		if got := readFile(t, claude); got != orig {
			t.Errorf("CLAUDE.md changed: got %q, want %q", got, orig)
		}
	})

	t.Run("dead_path_when_no_guide_exists", func(t *testing.T) {
		claude, _, _ := prep(t, false, false, false)
		orig := tellYourAI + "\n"
		writeFile(t, claude, orig)

		out := run(t)
		if !strings.HasSuffix(out, "\nYour AI's instructions already name xs.\n") {
			t.Fatalf("unexpected output:\n%s", out)
		}
		if strings.Contains(out, "names a page that is gone") {
			t.Errorf("unexpected dead-path message:\n%s", out)
		}
		if got := readFile(t, claude); got != orig {
			t.Errorf("CLAUDE.md changed: got %q, want %q", got, orig)
		}
	})
}

func TestSetupOutputAndAnswers(t *testing.T) {
	ctx := context.Background()

	writeOneSession := func(t *testing.T, home string) string {
		t.Helper()
		root := filepath.Join(home, ".claude", "projects")
		dir := filepath.Join(root, "-workspace-alpha")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"s1","timestamp":"2026-01-10T09:00:00Z","cwd":"/workspace/alpha","message":{"role":"user","content":"hello lanternword"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		return root
	}

	prep := func(t *testing.T, oneSession bool, secretCount int) (home, claudeMD string) {
		t.Helper()
		home = testkit.Env(t)
		var proj string
		if oneSession {
			proj = writeOneSession(t, home)
		} else {
			proj = filepath.Join(home, ".claude", "projects")
			if err := os.MkdirAll(filepath.Dir(proj), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(testkit.Transcripts(t), proj); err != nil {
				t.Fatal(err)
			}
		}
		var secrets []string
		for i := range secretCount {
			p := filepath.Join(home, fmt.Sprintf("secret-%d.env", i))
			if err := os.WriteFile(p, []byte("ALPHA=examplewordvalue\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			secrets = append(secrets, p)
		}
		writeSettings(t, home, config.Config{
			DataDir:     filepath.Join(home, ".local", "share", "xs"),
			SecretFiles: secrets,
			Sources:     []config.Source{{Name: "claude", Kind: "claude", Path: proj}},
		})
		return home, filepath.Join(home, ".claude", "CLAUDE.md")
	}

	for _, tc := range []struct {
		name        string
		oneSession  bool
		secretCount int
		withTimer   bool
		wantScrub   string
		wantCount   string
	}{
		{"0_secrets_1_session_timer", true, 0, true, "- scrub known key formats first (this still misses some secrets)\n", "1 session is searchable now.\nThe timer is on.\nTry: xs -A WORDS\n"},
		{"1_secret_1_session_no_timer", true, 1, false, "- scrub known key formats and 1 secret file first (this still misses some secrets)\n", "1 session is searchable now.\nTry: xs -A WORDS\n"},
		{"3_secrets_3_sessions_timer", false, 3, true, "- scrub known key formats and 3 secret files first (this still misses some secrets)\n", "3 sessions are searchable now.\nThe timer is on.\nTry: xs -A WORDS\n"},
		{"0_secrets_3_sessions_no_timer", false, 0, false, "- scrub known key formats first (this still misses some secrets)\n", "3 sessions are searchable now.\nTry: xs -A WORDS\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prep(t, tc.oneSession, tc.secretCount)
			var tm timer.Timer = errTimer{err: timer.ErrUnsupported}
			if tc.withTimer {
				tm = tmfake.New()
			}
			var out, errBuf bytes.Buffer
			code := setupWithTimer(ctx, IO{In: testkit.TerminalAnswers(t, "\n", "\n"), Out: &out, Err: &errBuf}, nil, tm)
			if code != ExitOK || errBuf.Len() != 0 {
				t.Fatalf("code=%d err=%q out=%q", code, errBuf.String(), out.String())
			}
			s := out.String()
			if !strings.Contains(s, tc.wantScrub) {
				t.Errorf("output missing scrub line %q:\n%s", tc.wantScrub, s)
			}
			if !strings.Contains(s, "Continue? [Y/n] ") {
				t.Errorf("output missing Continue? [Y/n] prompt:\n%s", s)
			}
			if !strings.Contains(s, tc.wantCount) {
				t.Errorf("output missing summary %q:\n%s", tc.wantCount, s)
			}
			if !tc.withTimer && strings.Contains(s, "The timer is on.") {
				t.Errorf("unexpected timer line:\n%s", s)
			}
			if !strings.Contains(s, "Add it? [Y/n] ") {
				t.Errorf("output missing Add it? [Y/n] prompt:\n%s", s)
			}
			for _, line := range strings.Split(s, "\n") {
				if strings.HasPrefix(line, "SESSION") {
					t.Errorf("unexpected SESSION line:\n%s", s)
				}
			}
			if strings.Contains(s, `Type "yes"`) || strings.Contains(s, "Try: xs WORDS -A") {
				t.Errorf("old wording remained:\n%s", s)
			}
		})
	}

	t.Run("answers_for_both_questions", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ans  string
			want bool
		}{
			{"enter", "\n", true},
			{"y", "y\n", true},
			{"Y", "Y\n", true},
			{"yes", "yes\n", true},
			{"YES", "YES\n", true},
			{"n", "n\n", false},
			{"x", "x\n", false},
			{"space", " \n", false},
			{"space_then_letters", " abc\n", false},
			{"eof", "\x04", false},
		} {
			t.Run("continue_"+tc.name, func(t *testing.T) {
				home, _ := prep(t, true, 0)
				tm := tmfake.New()
				var out, errBuf bytes.Buffer
				code := setupWithTimer(ctx, IO{In: testkit.TerminalAnswers(t, tc.ans, "n\n"), Out: &out, Err: &errBuf}, nil, tm)
				wantCode := ExitFail
				if tc.want {
					wantCode = ExitOK
				}
				if code != wantCode || tm.Installed() != tc.want {
					t.Fatalf("continue %q: code=%d (want %d) installed=%v (want %v)\nout:\n%s\nerr:\n%s", tc.ans, code, wantCode, tm.Installed(), tc.want, out.String(), errBuf.String())
				}
				_, err := os.Lstat(filepath.Join(home, ".local", "share", "xs"))
				if tc.want && err != nil {
					t.Errorf("expected data dir after yes, stat err=%v", err)
				}
				if !tc.want && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("expected no data dir after no, stat err=%v", err)
				}
			})

			t.Run("add_it_"+tc.name, func(t *testing.T) {
				_, claudeMD := prep(t, true, 0)
				var out, errBuf bytes.Buffer
				code := setupWithTimer(ctx, IO{In: testkit.TerminalAnswers(t, "\n", tc.ans), Out: &out, Err: &errBuf}, nil, tmfake.New())
				if code != ExitOK || errBuf.Len() != 0 {
					t.Fatalf("add_it %q: code=%d err=%q out=%q", tc.ans, code, errBuf.String(), out.String())
				}
				_, err := os.Lstat(claudeMD)
				if tc.want && err != nil {
					t.Errorf("expected CLAUDE.md after %q, stat err=%v", tc.ans, err)
				}
				if !tc.want && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("expected no CLAUDE.md after %q, stat err=%v", tc.ans, err)
				}
				if !tc.want && !strings.Contains(out.String(), "Nothing was added.") {
					t.Errorf("expected Nothing was added. after %q:\n%s", tc.ans, out.String())
				}
			})
		}
	})
}

type hookInstallTimer struct {
	onInstall func()
}

func (h hookInstallTimer) Install(context.Context) error {
	h.onInstall()
	return nil
}

func TestSetupKeysTypedDuringCollectDoNotAnswerAddIt(t *testing.T) {
	ctx := context.Background()
	prep := func(t *testing.T) string {
		t.Helper()
		home := testkit.Env(t)
		proj := filepath.Join(home, ".claude", "projects")
		dir := filepath.Join(proj, "-workspace-alpha")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"s1","timestamp":"2026-01-10T09:00:00Z","cwd":"/workspace/alpha","message":{"role":"user","content":"hello"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		claudeMD := filepath.Join(home, ".claude", "CLAUDE.md")
		if err := os.WriteFile(claudeMD, []byte("Keep me.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: filepath.Join(home, ".local", "share", "xs"),
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: proj}},
		})
		return claudeMD
	}

	read := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	for _, tc := range []struct {
		name      string
		afterAdd  string
		wantAdded bool
	}{
		{"no_enter_after_question", "\x04", false},
		{"enter_after_question", "\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claudeMD := prep(t)
			keys, term := testkit.OpenTerminal(t)
			origWait, origAfter := ask.Wait, ask.AfterClear
			ask.Wait = 0
			calls := 0
			ask.AfterClear = func() {
				calls++
				if calls == 1 {
					_, _ = keys.WriteString("\n")
					return
				}
				if got := read(t, claudeMD); got != "Keep me.\n" {
					t.Errorf("CLAUDE.md changed before answer to Add it?: %q", got)
				}
				_, _ = keys.WriteString(tc.afterAdd)
			}
			t.Cleanup(func() {
				ask.Wait = origWait
				ask.AfterClear = origAfter
			})

			tm := hookInstallTimer{onInstall: func() {
				if _, err := keys.WriteString("\n\nyes\n"); err != nil {
					t.Errorf("type during collect: %v", err)
				}
			}}
			var out, errBuf bytes.Buffer
			code := setupWithTimer(ctx, IO{In: term, Out: &out, Err: &errBuf}, nil, tm)
			if code != ExitOK || errBuf.Len() != 0 {
				t.Fatalf("code=%d err=%q out=%q", code, errBuf.String(), out.String())
			}
			if calls != 2 {
				t.Fatalf("AfterClear calls = %d, want 2", calls)
			}
			got := read(t, claudeMD)
			if tc.wantAdded {
				if !strings.Contains(got, tellYourAIBase) {
					t.Errorf("CLAUDE.md missing instructions after Enter:\n%s", got)
				}
			} else {
				if got != "Keep me.\n" {
					t.Errorf("CLAUDE.md changed by keys typed during collect: %q", got)
				}
				if !strings.Contains(out.String(), "Nothing was added.") {
					t.Errorf("output missing Nothing was added.:\n%s", out.String())
				}
			}
		})
	}
}
