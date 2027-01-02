package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/search"
	"xs/internal/testkit"
	"xs/internal/timer"
	tmfake "xs/internal/timer/fake"
)

func createIndexWithVersion(t *testing.T, dataDir, version string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(dataDir, index.FileName)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove index: %v", err)
	}
	db, err := index.Open(ctx, path)
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	if version != "" {
		if _, err := db.SQL().ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = 'schema_version'`, version); err != nil {
			_ = db.Close()
			t.Fatalf("update schema_version: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close index: %v", err)
	}
}

func TestOpenIndex(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}

	// No index file.
	if _, _, _, _, err := openIndex(ctx, search.Filter{AllRooms: true}); err == nil || !strings.Contains(err.Error(), `nothing collected yet; run "xs setup"`) {
		t.Fatalf("missing index err = %v", err)
	}

	// Older index.
	createIndexWithVersion(t, dataDir, "0")
	if _, _, _, _, err := openIndex(ctx, search.Filter{AllRooms: true}); err == nil || !strings.Contains(err.Error(), `run "xs rebuild"`) {
		t.Fatalf("old index err = %v", err)
	}

	// Newer index.
	createIndexWithVersion(t, dataDir, "99")
	if _, _, _, _, err := openIndex(ctx, search.Filter{AllRooms: true}); err == nil || !strings.Contains(err.Error(), "newer xs") {
		t.Fatalf("newer index err = %v", err)
	}

	// Valid index for remaining cases.
	createIndexWithVersion(t, dataDir, "1")
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	base := t.TempDir()
	roomDir := filepath.Join(base, "alpha")
	hiddenRoom := filepath.Join(base, "hidden")
	markedDir := filepath.Join(base, "marked")
	for _, d := range []string{roomDir, hiddenRoom, markedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			_ = held.Release()
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
		_ = held.Release()
		_ = db.Close()
		t.Fatal(err)
	}
	for _, s := range []core.Session{
		{
			ID:      core.SessionID{Source: "claude", Native: "s1"},
			Engine:  "claude",
			Room:    roomDir,
			Cwd:     roomDir,
			Cwds:    []string{roomDir},
			Kind:    core.KindConversation,
			Started: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "h1"},
			Engine:  "claude",
			Room:    hiddenRoom,
			Cwd:     hiddenRoom,
			Cwds:    []string{hiddenRoom},
			Kind:    core.KindConversation,
			Started: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "h1.sub"},
			Engine:  "claude",
			Parent:  "claude:h1",
			Room:    markedDir,
			Cwd:     markedDir,
			Cwds:    []string{markedDir},
			Kind:    core.KindSubagent,
			Started: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
		},
	} {
		if err := db.WriteSession(ctx, held, s); err != nil {
			_ = held.Release()
			_ = db.Close()
			t.Fatal(err)
		}
	}
	_ = held.Release()
	_ = db.Close()

	// Unknown room returns error and nil db.
	gotDB, _, _, _, err := openIndex(ctx, search.Filter{Room: "no-such-room"})
	if err == nil || gotDB != nil {
		if gotDB != nil {
			_ = gotDB.Close()
		}
		t.Fatalf("unknown room = (%v, %v), want (nil, error)", gotDB, err)
	}

	// Room whose only session has a subagent in a marked folder looks nonexistent.
	gotDB, _, _, _, err = openIndex(ctx, search.Filter{Room: "hidden"})
	if gotDB != nil {
		_ = gotDB.Close()
		t.Fatal("expected nil db for room hidden via subagent")
	}
	if err == nil || err.Error() != `no folder called "hidden"` {
		t.Fatalf("hidden room err = %v, want %q", err, `no folder called "hidden"`)
	}

	// Valid call resolves room and returns open db + dataDir + markers.
	gotDB, gotData, resolved, markers, err := openIndex(ctx, search.Filter{Room: "alpha"})
	if err != nil {
		t.Fatalf("openIndex valid error = %v", err)
	}
	defer func() { _ = gotDB.Close() }()
	if gotData != dataDir || resolved.Room != roomDir {
		t.Errorf("got (data=%q, room=%q), want (%q, %q)", gotData, resolved.Room, dataDir, roomDir)
	}
	if len(markers) != 1 || markers[0] != ".xs-leave-out" {
		t.Errorf("markers = %v, want [.xs-leave-out]", markers)
	}

	// Damaged left-out list containing a relative folder name must not leak it.
	listPath := filepath.Join(dataDir, "left-out.json")
	if err := os.WriteFile(listPath, []byte(`["secret-rel-dir/vault"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, err = openIndex(ctx, search.Filter{AllRooms: true})
	const wantDamaged = "the leave-out list can't be read, so nothing is shown"
	if err == nil || err.Error() != wantDamaged {
		t.Fatalf("damaged list err = %v, want %q", err, wantDamaged)
	}
	if strings.Contains(err.Error(), "secret-rel-dir") || strings.Contains(err.Error(), "vault") {
		t.Fatalf("damaged list leaked folder name: %v", err)
	}
}

func TestOfferSetupNotAskedOnErrors(t *testing.T) {
	ctx := context.Background()

	runBoth := func(t *testing.T, fn func(IO) int) (code int, out, errOut string) {
		t.Helper()
		slave, readOut := ptyOut(t)
		var errBuf bytes.Buffer
		code = fn(IO{In: testkit.Terminal(t, "\n"), Out: slave, Err: &errBuf})
		return code, readOut(), errBuf.String()
	}

	checkNoOffer := func(t *testing.T, label, dataDir string, wantErr string) {
		t.Helper()
		for _, tc := range []struct {
			name string
			fn   func(IO) int
		}{
			{"search", func(io IO) int { return Search(ctx, io, []string{"word"}) }},
			{"recent", func(io IO) int { return Recent(ctx, io, nil) }},
			{"show", func(io IO) int { return Show(ctx, io, []string{"claude:s1"}) }},
		} {
			code, out, errOut := runBoth(t, tc.fn)
			if code != ExitFail {
				t.Errorf("%s/%s: code=%d, want %d (out=%q err=%q)", label, tc.name, code, ExitFail, out, errOut)
			}
			if strings.Contains(out+errOut, "isn't set up yet") {
				t.Errorf("%s/%s: unexpectedly offered setup: out=%q err=%q", label, tc.name, out, errOut)
			}
			if wantErr != "" && !strings.Contains(errOut, wantErr) {
				t.Errorf("%s/%s: err=%q, want %q", label, tc.name, errOut, wantErr)
			}
		}
		slave, readOut := ptyOut(t)
		var errBuf bytes.Buffer
		proceed := OfferSetup(ctx, IO{In: testkit.Terminal(t, "\n"), Out: slave, Err: &errBuf})
		out := readOut()
		if !proceed || strings.Contains(out+errBuf.String(), "isn't set up yet") {
			t.Errorf("%s/OfferSetup: proceed=%v out=%q err=%q, want true and no prompt", label, proceed, out, errBuf.String())
		}
		_ = dataDir
	}

	t.Run("old_index", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		createIndexWithVersion(t, dataDir, "0")
		checkNoOffer(t, "old_index", dataDir, `run "xs rebuild"`)
	})

	t.Run("newer_index", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		createIndexWithVersion(t, dataDir, "99")
		checkNoOffer(t, "newer_index", dataDir, "this index was made by a newer xs")
	})

	t.Run("broken_index", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dataDir, index.FileName), []byte("not a sqlite database"), 0o600); err != nil {
			t.Fatal(err)
		}
		checkNoOffer(t, "broken_index", dataDir, "")
	})

	t.Run("unreadable_leave_out_list", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dataDir, "left-out.json"), []byte(`["secret-rel/dir"]`), 0o600); err != nil {
			t.Fatal(err)
		}
		checkNoOffer(t, "unreadable_leave_out_list", dataDir, "the leave-out list can't be read, so nothing is shown")
	})

	t.Run("wrong_flag_before_offer", func(t *testing.T) {
		testkit.Env(t)
		for _, tc := range []struct {
			name string
			fn   func(IO) int
		}{
			{"search", func(io IO) int { return Search(ctx, io, []string{"--nosuchflag", "word"}) }},
			{"recent", func(io IO) int { return Recent(ctx, io, []string{"--nosuchflag"}) }},
			{"show", func(io IO) int { return Show(ctx, io, []string{"--nosuchflag", "claude:s1"}) }},
		} {
			code, out, errOut := runBoth(t, tc.fn)
			if code != ExitUsage {
				t.Errorf("wrong_flag/%s: code=%d, want %d (out=%q err=%q)", tc.name, code, ExitUsage, out, errOut)
			}
			if strings.Contains(out+errOut, "isn't set up yet") {
				t.Errorf("wrong_flag/%s: unexpectedly offered setup: out=%q err=%q", tc.name, out, errOut)
			}
		}
	})
}

func TestOfferSetupYesVariants(t *testing.T) {
	ctx := context.Background()
	for _, ans := range []string{"\n", "y\n", "Y\n", "yes\n", "YES\n"} {
		t.Run(strings.TrimSpace(ans), func(t *testing.T) {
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
			writeSettings(t, home, config.Config{
				DataDir: filepath.Join(home, ".local", "share", "xs"),
				Sources: []config.Source{{Name: "claude", Kind: "claude", Path: proj}},
			})
			tm := tmfake.New()
			orig := setupTimer
			setupTimer = func() timer.Timer { return tm }
			t.Cleanup(func() { setupTimer = orig })

			slave, readOut := ptyOut(t)
			var errBuf bytes.Buffer
			proceed := OfferSetup(ctx, IO{In: testkit.TerminalAnswers(t, ans, "y\n", "n\n"), Out: slave, Err: &errBuf})
			out := readOut()
			if !proceed || !tm.Installed() {
				t.Fatalf("ans=%q: proceed=%v installed=%v out=%q err=%q", ans, proceed, tm.Installed(), out, errBuf.String())
			}
			if !strings.Contains(out, "xs isn't set up yet. Do it now? [Y/n] ") {
				t.Errorf("ans=%q: missing prompt:\n%s", ans, out)
			}
		})
	}
}

func TestOfferSetupNoVariants(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		ans  string
	}{
		{"n", "n\n"},
		{"x", "x\n"},
		{"space", " \n"},
		{"eof", "\x04"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			dataDir := filepath.Join(home, ".local", "share", "xs")
			writeSettings(t, home, config.Config{
				DataDir: dataDir,
				Sources: []config.Source{{Name: "claude", Kind: "claude", Path: proj}},
			})
			tm := tmfake.New()
			orig := setupTimer
			setupTimer = func() timer.Timer { return tm }
			t.Cleanup(func() { setupTimer = orig })

			slave, readOut := ptyOut(t)
			var errBuf bytes.Buffer
			proceed := OfferSetup(ctx, IO{In: testkit.TerminalAnswers(t, tc.ans), Out: slave, Err: &errBuf})
			out := readOut()
			if !proceed || tm.Installed() {
				t.Fatalf("ans=%q: proceed=%v installed=%v out=%q err=%q", tc.ans, proceed, tm.Installed(), out, errBuf.String())
			}
			if !strings.Contains(out, "xs isn't set up yet. Do it now? [Y/n] ") {
				t.Errorf("ans=%q: missing prompt:\n%s", tc.ans, out)
			}
			if strings.Contains(out, "Continue? [Y/n]") {
				t.Errorf("ans=%q: unexpectedly started setup:\n%s", tc.ans, out)
			}
			if _, err := os.Lstat(dataDir); !os.IsNotExist(err) {
				t.Errorf("ans=%q: dataDir should not exist, stat err=%v", tc.ans, err)
			}
		})
	}
}

func TestOfferAndRunSetupSharesBufferedReader(t *testing.T) {
	ctx := context.Background()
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
	writeSettings(t, home, config.Config{
		DataDir: filepath.Join(home, ".local", "share", "xs"),
		Sources: []config.Source{{Name: "claude", Kind: "claude", Path: proj}},
	})
	tm := tmfake.New()
	orig := setupTimer
	setupTimer = func() timer.Timer { return tm }
	t.Cleanup(func() { setupTimer = orig })

	var out, errBuf bytes.Buffer
	ran, hasIndex := offerAndRunSetup(ctx, IO{In: strings.NewReader("\n\n\n"), Out: &out, Err: &errBuf})
	if !ran || !hasIndex || !tm.Installed() {
		t.Fatalf("ran=%v hasIndex=%v installed=%v out=%q err=%q", ran, hasIndex, tm.Installed(), out.String(), errBuf.String())
	}
	claudeMD := filepath.Join(home, ".claude", "CLAUDE.md")
	if _, err := os.Stat(claudeMD); err != nil {
		t.Fatalf("CLAUDE.md missing (reader did not share buffered input): %v\nout:\n%s", err, out.String())
	}
}
