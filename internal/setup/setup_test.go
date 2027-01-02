package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/source"
	srcfake "xs/internal/source/fake"
	"xs/internal/testkit"
	"xs/internal/timer"
	tmfake "xs/internal/timer/fake"
)

type failingSource struct {
	name  string
	items []source.Item
	err   error
}

func (f failingSource) Name() string                                { return f.name }
func (f failingSource) List(context.Context) ([]source.Item, error) { return f.items, f.err }
func (f failingSource) Open(context.Context, source.Item, source.File) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}
func (f failingSource) Cwds(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
	return nil, source.Unplaced, errors.New("unused")
}
func (f failingSource) Parse(context.Context, source.Item, source.Opener) ([]core.Session, error) {
	return nil, errors.New("unused")
}

type hookTimer struct {
	install func(context.Context) error
}

func (h hookTimer) Install(ctx context.Context) error { return h.install(ctx) }

type unsupportedTimer struct{ hookTimer }

func (unsupportedTimer) Supported() bool { return false }

func oneSessionSource(t *testing.T, name string, mod time.Time) *srcfake.Source {
	t.Helper()
	s := srcfake.New(name, false)
	err := s.AddSessions("sess-1", mod, core.Session{
		ID:      core.SessionID{Source: name, Native: "sess-1"},
		Engine:  "example",
		Cwd:     "/workspace/alpha",
		Started: mod,
		Ended:   mod,
		Turns:   []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		names = append(names, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestRunAnswersAndWritesNothingBeforeYes(t *testing.T) {
	ctx := context.Background()
	mod := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		in   io.Reader
		want bool
	}{
		{"yes_newline", strings.NewReader("yes\n"), true},
		{"yes_no_newline", strings.NewReader("yes"), true},
		{"y", strings.NewReader("y\n"), true},
		{"Y", strings.NewReader("Y\n"), true},
		{"Yes", strings.NewReader("Yes\n"), true},
		{"YES", strings.NewReader("YES\n"), true},
		{"leading_space", strings.NewReader(" yes\n"), false},
		{"trailing_space", strings.NewReader("yes \n"), false},
		{"space_then_letters", strings.NewReader(" a\n"), false},
		{"n", strings.NewReader("n\n"), false},
		{"q", strings.NewReader("q\n"), false},
		{"no", strings.NewReader("no\n"), false},
		{"empty_line", strings.NewReader("\n"), true},
		{"empty_input", strings.NewReader(""), false},
		{"nil_reader", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			before := dirNames(t, home)
			paths := config.Paths{
				Settings: filepath.Join(home, ".config", "xs"),
				Data:     filepath.Join(home, ".local", "share", "xs"),
			}
			cfg := config.Config{
				DataDir: paths.Data,
				Sources: []config.Source{{Name: "claude", Kind: "claude", Path: filepath.Join(home, "proj")}},
			}
			src := oneSessionSource(t, "claude", mod)
			tm := tmfake.New()
			called := false
			var out bytes.Buffer

			done, err := Run(ctx, cfg, paths, []source.Source{src}, tm, func(context.Context) bool {
				called = true
				return true
			}, tc.in, nil, &out)
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if done != tc.want || called != tc.want || tm.Installed() != tc.want {
				t.Fatalf("done=%v called=%v installed=%v, want %v", done, called, tm.Installed(), tc.want)
			}
			if !strings.Contains(out.String(), "Continue? [Y/n] ") || strings.Contains(out.String(), `Type "yes"`) {
				t.Errorf("output = %q, want Continue? [Y/n] prompt", out.String())
			}
			if !tc.want && !strings.Contains(out.String(), "Nothing was copied and no timer was installed.") {
				t.Errorf("output = %q, want nothing copied message", out.String())
			}
			if tc.name == "empty_input" || tc.name == "nil_reader" {
				if !strings.Contains(out.String(), "and answer there;") || strings.Contains(out.String(), `type "yes" there`) {
					t.Errorf("output = %q, want 'and answer there;'", out.String())
				}
			}
			after := dirNames(t, home)
			if !reflect.DeepEqual(before, after) {
				t.Errorf("home changed from %v to %v", before, after)
			}
		})
	}
}

func TestRunSecretFileWording(t *testing.T) {
	ctx := context.Background()
	mod := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name  string
		files []string
		want  string
	}{
		{
			name: "zero",
			want: "- scrub known key formats first (this still misses some secrets)\n",
		},
		{
			name:  "one",
			files: []string{"/fake/s1.env"},
			want:  "- scrub known key formats and 1 secret file first (this still misses some secrets)\n",
		},
		{
			name:  "three",
			files: []string{"/fake/s1.env", "/fake/s2.env", "/fake/s3.env"},
			want:  "- scrub known key formats and 3 secret files first (this still misses some secrets)\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			paths := config.Paths{
				Settings: filepath.Join(home, ".config", "xs"),
				Data:     filepath.Join(home, ".local", "share", "xs"),
			}
			cfg := config.Config{
				DataDir:     paths.Data,
				SecretFiles: tc.files,
				Sources:     []config.Source{{Name: "claude", Kind: "claude", Path: filepath.Join(home, "proj")}},
			}
			var out bytes.Buffer
			done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, tmfake.New(), func(context.Context) bool { return true }, strings.NewReader("n\n"), nil, &out)
			if err != nil || done {
				t.Fatalf("done=%v err=%v, want false/nil", done, err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output missing %q:\n%s", tc.want, out.String())
			}
		})
	}
}

func TestRunGitCheckoutRefusal(t *testing.T) {
	ctx := context.Background()
	mod := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	makeGit := func(t *testing.T, root, kind string) {
		t.Helper()
		p := filepath.Join(root, ".git")
		switch kind {
		case "dir":
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		case "file":
			if err := os.WriteFile(p, []byte("gitdir: elsewhere\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		case "link":
			if err := os.Symlink(filepath.Join(root, "real-git"), p); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, kind := range []string{"dir", "file", "link"} {
		for _, place := range []string{"same", "two_above", "via_symlink", "nonexistent_in_checkout"} {
			t.Run(kind+"_"+place, func(t *testing.T) {
				home := testkit.Env(t)
				base := testkit.TempDir(t)
				repo := filepath.Join(base, "repo")
				if err := os.MkdirAll(repo, 0o700); err != nil {
					t.Fatal(err)
				}
				makeGit(t, repo, kind)

				var dataDir string
				switch place {
				case "same":
					dataDir = repo
				case "two_above":
					dataDir = filepath.Join(repo, "a", "b")
					if err := os.MkdirAll(dataDir, 0o700); err != nil {
						t.Fatal(err)
					}
				case "via_symlink":
					target := filepath.Join(repo, "sub")
					if err := os.MkdirAll(target, 0o700); err != nil {
						t.Fatal(err)
					}
					link := filepath.Join(base, "link")
					if err := os.Symlink(target, link); err != nil {
						t.Fatal(err)
					}
					dataDir = filepath.Join(link, "xsdata")
				case "nonexistent_in_checkout":
					dataDir = filepath.Join(repo, "new", "xsdata")
				}

				paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: dataDir}
				cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Path: "/src"}}}
				tm := tmfake.New()
				called := false
				var out bytes.Buffer

				done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, tm, func(context.Context) bool {
					called = true
					return true
				}, strings.NewReader("yes\n"), nil, &out)
				if err == nil {
					t.Fatalf("expected error for %s/%s", kind, place)
				}
				if done || called || tm.Installed() || out.Len() != 0 {
					t.Fatalf("done=%v called=%v installed=%v out=%q", done, called, tm.Installed(), out.String())
				}
				settingsFile := config.SettingsFile(paths.Settings)
				for _, want := range []string{fmt.Sprintf("%q", dataDir), fmt.Sprintf("%q", repo), "data_dir", fmt.Sprintf("%q", settingsFile)} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %q, want %s", err.Error(), want)
					}
				}
			})
		}
	}

	t.Run("relative_data_dir", func(t *testing.T) {
		var out bytes.Buffer
		done, err := Run(ctx, config.Config{DataDir: "relative/dir"}, config.Paths{Settings: "/s"}, nil, tmfake.New(), func(context.Context) bool { return true }, nil, nil, &out)
		if err == nil || done || out.Len() != 0 {
			t.Fatalf("done=%v err=%v out=%q", done, err, out.String())
		}
	})

	t.Run("dangling_symlink", func(t *testing.T) {
		base := t.TempDir()
		link := filepath.Join(base, "dangling")
		if err := os.Symlink(filepath.Join(base, "missing"), link); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		done, err := Run(ctx, config.Config{DataDir: link}, config.Paths{Settings: "/s"}, nil, tmfake.New(), func(context.Context) bool { return true }, nil, nil, &out)
		if err == nil || done || out.Len() != 0 {
			t.Fatalf("done=%v err=%v out=%q", done, err, out.String())
		}
	})

	t.Run("dotdot_via_symlink", func(t *testing.T) {
		home := testkit.Env(t)
		base := t.TempDir()
		repo := filepath.Join(base, "repo")
		sub := filepath.Join(repo, "sub")
		sub2 := filepath.Join(repo, "sub2")
		safe := filepath.Join(base, "safe")
		for _, d := range []string{sub, sub2, safe} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		makeGit(t, repo, "dir")
		link := filepath.Join(safe, "link")
		if err := os.Symlink(sub, link); err != nil {
			t.Fatal(err)
		}
		paths := config.Paths{Settings: filepath.Join(home, ".config", "xs")}
		settingsFile := config.SettingsFile(paths.Settings)

		for _, tc := range []struct {
			name    string
			dataDir string
		}{
			{"sibling", link + "/../sub2"},
			{"parent", link + "/.."},
			{"newdir", link + "/../newdir"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := config.Config{DataDir: tc.dataDir, Sources: []config.Source{{Name: "claude", Path: "/src"}}}
				tm := tmfake.New()
				called := false
				var out bytes.Buffer
				done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, tm, func(context.Context) bool {
					called = true
					return true
				}, strings.NewReader("yes\n"), nil, &out)
				if err == nil {
					t.Fatalf("expected error for %q", tc.dataDir)
				}
				if done || called || tm.Installed() || out.Len() != 0 {
					t.Fatalf("done=%v called=%v installed=%v out=%q", done, called, tm.Installed(), out.String())
				}
				for _, want := range []string{fmt.Sprintf("%q", tc.dataDir), "data_dir", fmt.Sprintf("%q", settingsFile)} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %q, want %s", err.Error(), want)
					}
				}
			})
		}
	})

	t.Run("git_above_symlink_to_outside", func(t *testing.T) {
		home := testkit.Env(t)
		base := t.TempDir()
		repo := filepath.Join(base, "repo")
		outside := filepath.Join(base, "outside")
		for _, d := range []string{repo, outside} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		makeGit(t, repo, "dir")
		link := filepath.Join(repo, "link")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		dataDir := filepath.Join(link, "xsdata")
		paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: dataDir}
		settingsFile := config.SettingsFile(paths.Settings)
		cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Path: "/src"}}}
		tm := tmfake.New()
		called := false
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, tm, func(context.Context) bool {
			called = true
			return true
		}, strings.NewReader("yes\n"), nil, &out)
		if err == nil {
			t.Fatal("expected error for symlink inside git checkout pointing outside")
		}
		if done || called || tm.Installed() || out.Len() != 0 {
			t.Fatalf("done=%v called=%v installed=%v out=%q", done, called, tm.Installed(), out.String())
		}
		for _, want := range []string{fmt.Sprintf("%q", dataDir), fmt.Sprintf("%q", repo), "data_dir", fmt.Sprintf("%q", settingsFile)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want %s", err.Error(), want)
			}
		}
	})

	t.Run("double_dot_in_name_allowed", func(t *testing.T) {
		for _, name := range []string{"..data", "a..b"} {
			t.Run(name, func(t *testing.T) {
				home := testkit.Env(t)
				dataDir := filepath.Join(home, name, "xsdata")
				paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: dataDir}
				cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Path: "/src"}}}
				tm := tmfake.New()
				var out bytes.Buffer
				done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, tm, func(context.Context) bool { return true }, strings.NewReader("yes\n"), nil, &out)
				if err != nil || !done || !tm.Installed() {
					t.Fatalf("name=%q: done=%v err=%v installed=%v", name, done, err, tm.Installed())
				}
			})
		}
	})

	t.Run("no_git_nonexistent_ok", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, "fresh", "xsdata")
		paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: dataDir}
		cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Path: "/src"}}}
		tm := tmfake.New()
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, tm, func(context.Context) bool { return true }, strings.NewReader("yes\n"), nil, &out)
		if err != nil || !done || !tm.Installed() {
			t.Fatalf("done=%v err=%v installed=%v", done, err, tm.Installed())
		}
	})
}

func TestRunNoSessionsAndFailingList(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	settingsFile := config.SettingsFile(settingsDir)
	paths := config.Paths{Settings: settingsDir, Data: filepath.Join(home, ".local", "share", "xs")}

	t.Run("no_sessions", func(t *testing.T) {
		cfg := config.Config{
			DataDir: paths.Data,
			Sources: []config.Source{
				{Name: "alpha", Path: "/fake/alpha"},
				{Name: "beta", Path: "/fake/beta"},
			},
		}
		tm := tmfake.New()
		called := false
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, []source.Source{srcfake.New("alpha", false), srcfake.New("beta", false)}, tm, func(context.Context) bool {
			called = true
			return true
		}, strings.NewReader("yes\n"), nil, &out)
		if err != nil || done || called || tm.Installed() {
			t.Fatalf("done=%v err=%v called=%v installed=%v", done, err, called, tm.Installed())
		}
		wantMsg := fmt.Sprintf("No sessions found in the folders above. If you haven't used your AI tool on this computer yet, use it once, then run xs setup again. The folders are set in %q.\n", settingsFile)
		for _, want := range []string{`"/fake/alpha"`, `"/fake/beta"`, wantMsg} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("output = %q, want %s", out.String(), want)
			}
		}
	})

	t.Run("one_fails_one_has_sessions", func(t *testing.T) {
		mod := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
		secretErrPath := "/private/top-secret-folder/unreadable"
		cfg := config.Config{
			DataDir:     paths.Data,
			SecretFiles: []string{"/fake/s1.env", "/fake/s2.env"},
			Sources: []config.Source{
				{Name: "bad", Path: "/fake/bad"},
				{Name: "good", Path: "/fake/good"},
			},
		}
		bad := failingSource{name: "bad", err: errors.New("read " + secretErrPath + ": permission denied")}
		good := oneSessionSource(t, "good", mod)
		tm := tmfake.New()
		called := false
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, []source.Source{bad, good}, tm, func(context.Context) bool {
			called = true
			return true
		}, strings.NewReader("yes\n"), nil, &out)
		if err != nil || !done || !called || !tm.Installed() {
			t.Fatalf("done=%v err=%v called=%v installed=%v", done, err, called, tm.Installed())
		}
		s := out.String()
		if strings.Contains(s, secretErrPath) {
			t.Errorf("output leaked list error path: %q", s)
		}
		wantDate := mod.Local().Format("2006-01-02")
		for _, want := range []string{
			`bad: 0 sessions in "/fake/bad" (not everything could be read)`,
			fmt.Sprintf(`good: 1 session in "/fake/good", newest %s`, wantDate),
			fmt.Sprintf("%q", paths.Data),
			"2 secret file",
			"misses some",
			"xs-collect.timer",
			"15 minutes",
			"nothing over the network",
			".xs-leave-out",
			"xs leave-out DIR",
			fmt.Sprintf("%q", settingsFile),
		} {
			if !strings.Contains(s, want) {
				t.Errorf("output missing %q:\n%s", want, s)
			}
		}
		if strings.Contains(s, ".noscan") {
			t.Errorf("output unexpectedly mentions .noscan:\n%s", s)
		}
	})
}

func TestRunOrderAndErrors(t *testing.T) {
	ctx := context.Background()
	mod := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	setup := func(t *testing.T) (config.Config, config.Paths, []source.Source) {
		t.Helper()
		home := testkit.Env(t)
		paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: filepath.Join(home, ".local", "share", "xs")}
		cfg := config.Config{DataDir: paths.Data, Sources: []config.Source{{Name: "claude", Path: "/src"}}}
		return cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}
	}

	t.Run("collect_before_install", func(t *testing.T) {
		cfg, paths, sources := setup(t)
		var order []string
		tm := hookTimer{install: func(context.Context) error {
			order = append(order, "install")
			return nil
		}}
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, sources, tm, func(context.Context) bool {
			order = append(order, "collect")
			return true
		}, strings.NewReader("yes\n"), nil, &out)
		if err != nil || !done {
			t.Fatalf("done=%v err=%v", done, err)
		}
		if !reflect.DeepEqual(order, []string{"collect", "install"}) {
			t.Errorf("order = %v, want [collect install]", order)
		}
	})

	t.Run("collect_false_still_installs", func(t *testing.T) {
		cfg, paths, sources := setup(t)
		tm := tmfake.New()
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, sources, tm, func(context.Context) bool { return false }, strings.NewReader("yes\n"), nil, &out)
		if !done || !tm.Installed() {
			t.Fatalf("done=%v installed=%v, want true/true", done, tm.Installed())
		}
		if err == nil || !strings.Contains(err.Error(), "not everything was collected") || !strings.Contains(err.Error(), "xs collect") {
			t.Errorf("err = %v, want incomplete collect message naming xs collect", err)
		}
	})

	t.Run("timer_unsupported", func(t *testing.T) {
		cfg, paths, sources := setup(t)
		tm := hookTimer{install: func(context.Context) error { return fmt.Errorf("wrap: %w", timer.ErrUnsupported) }}
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, sources, tm, func(context.Context) bool { return true }, strings.NewReader("yes\n"), nil, &out)
		if !done || err != nil {
			t.Fatalf("done=%v err=%v, want true/nil", done, err)
		}
		if !strings.Contains(out.String(), "xs collect") {
			t.Errorf("output = %q, want xs collect", out.String())
		}
	})

	t.Run("timer_other_error", func(t *testing.T) {
		cfg, paths, sources := setup(t)
		boom := errors.New("systemctl failed")
		tm := hookTimer{install: func(context.Context) error { return boom }}
		var out bytes.Buffer
		done, err := Run(ctx, cfg, paths, sources, tm, func(context.Context) bool { return true }, strings.NewReader("yes\n"), nil, &out)
		if !done || !errors.Is(err, boom) || !strings.Contains(err.Error(), "xs setup") {
			t.Fatalf("done=%v err=%v, want done=true wrapping boom with xs setup advice", done, err)
		}
	})
}

func TestRunEscapesControlCharsInDataDir(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	mod := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	weird := filepath.Join(home, "dir-\x1b[31mred")
	paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: weird}
	cfg := config.Config{DataDir: weird, Sources: []config.Source{{Name: "claude", Path: "/src"}}}

	var out bytes.Buffer
	_, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, tmfake.New(), func(context.Context) bool { return true }, strings.NewReader("no\n"), nil, &out)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("raw escape character leaked into output: %q", out.String())
	}

	repo := filepath.Join(home, "repo-\x1b[31m")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = filepath.Join(repo, "sub-\x1b[32m")
	out.Reset()
	_, err = Run(ctx, cfg, paths, nil, tmfake.New(), nil, nil, nil, &out)
	if err == nil {
		t.Fatal("expected git checkout error")
	}
	if strings.Contains(err.Error(), "\x1b") || strings.Contains(out.String(), "\x1b") {
		t.Errorf("raw escape leaked: err=%q out=%q", err.Error(), out.String())
	}
}

func TestRunLaunchdTimerDescription(t *testing.T) {
	ctx := context.Background()
	mod := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name     string
		exitCode string
		noScript bool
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
		{
			name:     "no_launchctl",
			noScript: true,
			want:     "- not collect by itself: the timer needs a login on the Mac's own screen, so run xs setup again there, or run xs collect yourself\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			binDir := t.TempDir()
			if !tc.noScript {
				script := "#!/bin/sh\nexit " + tc.exitCode + "\n"
				if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", binDir)

			paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: filepath.Join(home, ".local", "share", "xs")}
			cfg := config.Config{DataDir: paths.Data, Sources: []config.Source{{Name: "claude", Path: "/src"}}}
			var out bytes.Buffer
			done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, timer.NewLaunchd(), func(context.Context) bool { return true }, strings.NewReader("no\n"), nil, &out)
			if err != nil || done {
				t.Fatalf("done=%v err=%v, want done=false err=nil", done, err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output missing %q:\n%s", tc.want, out.String())
			}
		})
	}
}

func TestRunUnsupportedTimerDescription(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	mod := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	paths := config.Paths{Settings: filepath.Join(home, ".config", "xs"), Data: filepath.Join(home, ".local", "share", "xs")}
	cfg := config.Config{DataDir: paths.Data, Sources: []config.Source{{Name: "claude", Path: "/src"}}}

	var out bytes.Buffer
	done, err := Run(ctx, cfg, paths, []source.Source{oneSessionSource(t, "claude", mod)}, unsupportedTimer{}, func(context.Context) bool { return true }, strings.NewReader("no\n"), nil, &out)
	if err != nil || done {
		t.Fatalf("done=%v err=%v, want done=false err=nil", done, err)
	}
	want := "- not collect by itself: the timer needs systemd, which isn't running here, so run xs collect every 15 minutes yourself, for example with cron\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("output missing %q:\n%s", want, out.String())
	}
}
