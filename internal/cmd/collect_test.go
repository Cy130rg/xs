package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/lock"
	"xs/internal/source/agy"
	"xs/internal/testkit"
)

func writeSettings(t *testing.T, home string, cfg config.Config) {
	t.Helper()
	p := config.SettingsFile(filepath.Join(home, ".config", "xs"))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCollectDoneFailingSourceBusyAndArgs(t *testing.T) {
	ctx := context.Background()

	t.Run("done", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		projRoot := filepath.Join(home, "secret-proj-root")
		workDir := filepath.Join(home, "secret-work-dir")
		if err := os.MkdirAll(filepath.Join(projRoot, "-proj"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"c1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"hello"}}` + "\n"
		if err := os.WriteFile(filepath.Join(projRoot, "-proj", "c1.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
		})
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
			t.Fatalf("Collect() = %d, out=%q err=%q", code, out.String(), errBuf.String())
		}
		if !strings.Contains(out.String(), "claude: copied 1\n") || !strings.Contains(out.String(), "claude: indexed 1\n") || errBuf.String() != "" {
			t.Fatalf("stdout=%q stderr=%q", out.String(), errBuf.String())
		}
		for _, leak := range []string{projRoot, workDir, "c1.jsonl", dataDir} {
			if strings.Contains(out.String()+errBuf.String(), leak) {
				t.Errorf("output leaked %q: out=%q err=%q", leak, out.String(), errBuf.String())
			}
		}
	})

	t.Run("failing_source", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		goodRoot := filepath.Join(home, "good-proj")
		workDir := filepath.Join(home, "good-work")
		badFile := filepath.Join(home, "bad-source-file")
		if err := os.MkdirAll(filepath.Join(goodRoot, "-proj"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"g1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"hi"}}` + "\n"
		if err := os.WriteFile(filepath.Join(goodRoot, "-proj", "g1.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(badFile, []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{
				{Name: "good", Kind: "claude", Path: goodRoot},
				{Name: "bad", Kind: "claude", Path: badFile},
			},
		})
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect() = %d, want %d", code, ExitFail)
		}
		if !strings.Contains(out.String(), "good: copied 1\n") || !strings.Contains(out.String(), "good: indexed 1\n") {
			t.Fatalf("good source not collected: stdout=%q", out.String())
		}
		if !strings.Contains(errBuf.String(), "bad: source not read completely: 1\n") {
			t.Fatalf("stderr = %q, want bad source count", errBuf.String())
		}
		all := out.String() + errBuf.String()
		for _, leak := range []string{badFile, goodRoot, workDir, "g1.jsonl", dataDir} {
			if strings.Contains(all, leak) {
				t.Errorf("output leaked %q: %q", leak, all)
			}
		}
	})

	t.Run("busy_lock", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		held, err := lock.Take(ctx, dataDir, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Release() }()
		orig := collectLockWait
		collectLockWait = 50 * time.Millisecond
		t.Cleanup(func() { collectLockWait = orig })

		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect(busy) = %d, want %d", code, ExitFail)
		}
		if out.String() != "" || !strings.Contains(errBuf.String(), "busy") {
			t.Fatalf("stdout=%q stderr=%q, want busy message", out.String(), errBuf.String())
		}
	})

	t.Run("args", func(t *testing.T) {
		testkit.Env(t)
		for _, args := range [][]string{{"extra"}, {"--json"}} {
			var out, errBuf bytes.Buffer
			if got := Collect(ctx, IO{Out: &out, Err: &errBuf}, args); got != ExitUsage {
				t.Errorf("Collect(%v) = %d, want %d", args, got, ExitUsage)
			}
			if out.Len() != 0 || errBuf.String() != "Usage: xs collect\n" {
				t.Errorf("Collect(%v) out=%q err=%q, want empty stdout and Usage: xs collect", args, out.String(), errBuf.String())
			}
		}
		var out, errBuf bytes.Buffer
		if got := Collect(ctx, IO{Out: &out, Err: &errBuf}, []string{"-h"}); got != ExitOK {
			t.Errorf("Collect([-h]) = %d, want %d", got, ExitOK)
		}
		if out.Len() == 0 || errBuf.Len() != 0 {
			t.Errorf("Collect([-h]) out=%q err=%q, want non-empty stdout and empty stderr", out.String(), errBuf.String())
		}
	})
}

func withFakeClock(t *testing.T, now time.Time) *time.Time {
	t.Helper()
	cur := now
	orig := clock
	clock = func() time.Time { return cur }
	t.Cleanup(func() { clock = orig })
	return &cur
}

func TestCollectMissingSecretStopsAndAgeShows(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	projRoot := filepath.Join(home, "proj")
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(filepath.Join(projRoot, "-proj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretVal := "madeup-secret-value-88776655"
	secretFile := filepath.Join(home, "tokens.env")
	if err := os.WriteFile(secretFile, []byte("TOKEN="+secretVal+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":"s1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"lanternword"}}` + "\n"
	if err := os.WriteFile(filepath.Join(projRoot, "-proj", "s1.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, home, config.Config{
		DataDir:     dataDir,
		SecretFiles: []string{secretFile},
		Sources:     []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
	})
	t.Chdir(workDir)

	t0 := time.Date(2026, 12, 24, 9, 10, 0, 0, time.UTC)
	now := withFakeClock(t, t0)

	var out, errBuf bytes.Buffer
	if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
		t.Fatalf("first Collect = %d, out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Move secret file away and advance clock two hours.
	movedSecret := filepath.Join(home, "tokens.env.moved")
	if err := os.Rename(secretFile, movedSecret); err != nil {
		t.Fatal(err)
	}
	*now = t0.Add(2 * time.Hour)

	out.Reset()
	errBuf.Reset()
	if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
		t.Fatalf("second Collect = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), secretFile) {
		t.Errorf("stderr = %q, want secret path %q", errBuf.String(), secretFile)
	}
	if strings.Contains(errBuf.String(), secretVal) {
		t.Errorf("stderr leaked secret value: %q", errBuf.String())
	}

	wantLine := "xs: last complete collect: " + t0.Local().Format("01-02 15:04") + " (2h ago); the newest one did not finish. Run xs collect to see why."
	_, sOut, sErr := searchRun(ctx, "lanternword")
	if !strings.Contains(sOut, wantLine) {
		t.Errorf("search stdout = %q (stderr=%q), want %q", sOut, sErr, wantLine)
	}
	_, rOut, rErr := runRecent(ctx)
	if !strings.Contains(rOut, wantLine) {
		t.Errorf("recent stdout = %q (stderr=%q), want %q", rOut, rErr, wantLine)
	}
}

func TestCollectUnfinishedMarker(t *testing.T) {
	ctx := context.Background()

	assertJSONUnfinished := func(t *testing.T, label, out, wantCollected string, wantUnfinished bool) {
		t.Helper()
		var raw map[string]any
		if err := json.Unmarshal([]byte(out), &raw); err != nil {
			t.Fatalf("%s invalid json: %v\n%s", label, err, out)
		}
		gotUnfinished, ok := raw["collect_unfinished"]
		if !ok {
			t.Fatalf("%s json missing collect_unfinished: %s", label, out)
		}
		if gotUnfinished != wantUnfinished {
			t.Errorf("%s json collect_unfinished = %v, want %v", label, gotUnfinished, wantUnfinished)
		}
		if gotCollected, ok := raw["collected"]; !ok || gotCollected != wantCollected {
			t.Errorf("%s json collected = (%v, %v), want (%q, true)", label, gotCollected, ok, wantCollected)
		}
	}

	assertUnfinishedAndRecovered := func(t *testing.T, name string, breakCollect func(t *testing.T, home, projRoot, secretFile string), fixCollect func(t *testing.T, home, projRoot, secretFile string)) {
		t.Run(name, func(t *testing.T) {
			home := testkit.Env(t)
			dataDir := filepath.Join(home, ".local", "share", "xs")
			projRoot := filepath.Join(home, "proj")
			workDir := filepath.Join(home, "work")
			if err := os.MkdirAll(filepath.Join(projRoot, "-proj"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(workDir, 0o700); err != nil {
				t.Fatal(err)
			}
			secretVal := "madeup-example-11223344"
			secretFile := filepath.Join(home, "tokens.env")
			if err := os.WriteFile(secretFile, []byte("TOKEN="+secretVal+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			line := `{"type":"user","sessionId":"s1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"harborword"}}` + "\n"
			if err := os.WriteFile(filepath.Join(projRoot, "-proj", "s1.jsonl"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			writeSettings(t, home, config.Config{
				DataDir:     dataDir,
				SecretFiles: []string{secretFile},
				Sources:     []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
			})
			t.Chdir(workDir)

			t0 := time.Date(2026, 12, 27, 12, 7, 0, 0, time.UTC)
			now := withFakeClock(t, t0)
			marker := filepath.Join(dataDir, collectUnfinishedFile)

			// Good collect.
			var out, errBuf bytes.Buffer
			if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
				t.Fatalf("good Collect = %d, out=%q err=%q", code, out.String(), errBuf.String())
			}
			if _, err := os.Lstat(marker); !os.IsNotExist(err) {
				t.Fatalf("marker exists after good collect: err=%v", err)
			}
			_, sjOut, _ := searchRun(ctx, "--json", "harborword")
			assertJSONUnfinished(t, "good search", sjOut, t0.Format(time.RFC3339), false)
			_, rjOut, _ := runRecent(ctx, "--json")
			assertJSONUnfinished(t, "good recent", rjOut, t0.Format(time.RFC3339), false)

			// Failing collect at the same timestamp (0m ago).
			breakCollect(t, home, projRoot, secretFile)
			out.Reset()
			errBuf.Reset()
			if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
				t.Fatalf("failing Collect = %d, want 1", code)
			}
			fi, err := os.Lstat(marker)
			if err != nil {
				t.Fatalf("marker missing after failed collect: %v", err)
			}
			if !fi.Mode().IsRegular() || fi.Size() != 0 || fi.Mode().Perm() != 0o600 {
				t.Errorf("marker mode=%v size=%d perm=%o, want regular 0 bytes 0600", fi.Mode(), fi.Size(), fi.Mode().Perm())
			}

			wantUnfinishedLine := "xs: last complete collect: " + t0.Local().Format("01-02 15:04") + " (0m ago); the newest one did not finish. Run xs collect to see why."
			_, sOut, sErr := searchRun(ctx, "harborword")
			if !strings.Contains(sOut, wantUnfinishedLine) {
				t.Errorf("search stdout = %q (stderr=%q), want %q", sOut, sErr, wantUnfinishedLine)
			}
			_, rOut, rErr := runRecent(ctx)
			if !strings.Contains(rOut, wantUnfinishedLine) {
				t.Errorf("recent stdout = %q (stderr=%q), want %q", rOut, rErr, wantUnfinishedLine)
			}
			_, sjOut, _ = searchRun(ctx, "--json", "harborword")
			assertJSONUnfinished(t, "failed search", sjOut, t0.Format(time.RFC3339), true)
			_, rjOut, _ = runRecent(ctx, "--json")
			assertJSONUnfinished(t, "failed recent", rjOut, t0.Format(time.RFC3339), true)

			// Restore and run a complete collect 5m later.
			fixCollect(t, home, projRoot, secretFile)
			t1 := t0.Add(5 * time.Minute)
			*now = t1
			out.Reset()
			errBuf.Reset()
			if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
				t.Fatalf("recovery Collect = %d, out=%q err=%q", code, out.String(), errBuf.String())
			}
			if _, err := os.Lstat(marker); !os.IsNotExist(err) {
				t.Fatalf("marker still exists after recovery collect: err=%v", err)
			}

			wantRecoveredLine := "xs: collected " + t1.Local().Format("15:04") + " (0m ago)"
			_, sOut, sErr = searchRun(ctx, "harborword")
			if !strings.Contains(sOut, wantRecoveredLine) || strings.Contains(sOut, "did not finish") {
				t.Errorf("recovered search stdout = %q (stderr=%q), want %q without unfinished notice", sOut, sErr, wantRecoveredLine)
			}
			_, rOut, rErr = runRecent(ctx)
			if !strings.Contains(rOut, wantRecoveredLine) || strings.Contains(rOut, "did not finish") {
				t.Errorf("recovered recent stdout = %q (stderr=%q), want %q without unfinished notice", rOut, rErr, wantRecoveredLine)
			}
			_, sjOut, _ = searchRun(ctx, "--json", "harborword")
			assertJSONUnfinished(t, "recovered search", sjOut, t1.Format(time.RFC3339), false)
			_, rjOut, _ = runRecent(ctx, "--json")
			assertJSONUnfinished(t, "recovered recent", rjOut, t1.Format(time.RFC3339), false)
		})
	}

	assertUnfinishedAndRecovered(t, "missing_secret",
		func(t *testing.T, home, _, secretFile string) {
			if err := os.Rename(secretFile, filepath.Join(home, "tokens.env.moved")); err != nil {
				t.Fatal(err)
			}
		},
		func(t *testing.T, home, _, secretFile string) {
			if err := os.Rename(filepath.Join(home, "tokens.env.moved"), secretFile); err != nil {
				t.Fatal(err)
			}
		},
	)

	assertUnfinishedAndRecovered(t, "gone_source_folder",
		func(t *testing.T, home, projRoot, _ string) {
			if err := os.Rename(projRoot, filepath.Join(home, "proj.moved")); err != nil {
				t.Fatal(err)
			}
		},
		func(t *testing.T, home, projRoot, _ string) {
			if err := os.Rename(filepath.Join(home, "proj.moved"), projRoot); err != nil {
				t.Fatal(err)
			}
		},
	)

	assertUnfinishedAndRecovered(t, "build_sources_error",
		func(t *testing.T, home, projRoot, secretFile string) {
			writeSettings(t, home, config.Config{
				DataDir:     filepath.Join(home, ".local", "share", "xs"),
				SecretFiles: []string{secretFile},
				Sources:     []config.Source{{Name: "claude", Kind: "unknown", Path: projRoot}},
			})
		},
		func(t *testing.T, home, projRoot, secretFile string) {
			writeSettings(t, home, config.Config{
				DataDir:     filepath.Join(home, ".local", "share", "xs"),
				SecretFiles: []string{secretFile},
				Sources:     []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
			})
		},
	)

	t.Run("busy_lock_does_not_write_file", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		projRoot := filepath.Join(home, "proj")
		workDir := filepath.Join(home, "work")
		if err := os.MkdirAll(filepath.Join(projRoot, "-proj"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"s1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"busyword"}}` + "\n"
		if err := os.WriteFile(filepath.Join(projRoot, "-proj", "s1.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
		})
		t.Chdir(workDir)

		t0 := time.Date(2026, 12, 27, 12, 7, 0, 0, time.UTC)
		withFakeClock(t, t0)

		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
			t.Fatalf("good Collect = %d, out=%q err=%q", code, out.String(), errBuf.String())
		}

		held, err := lock.Take(ctx, dataDir, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		orig := collectLockWait
		collectLockWait = 50 * time.Millisecond
		t.Cleanup(func() { collectLockWait = orig })

		out.Reset()
		errBuf.Reset()
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			_ = held.Release()
			t.Fatalf("busy Collect = %d, want 1", code)
		}
		if !strings.Contains(errBuf.String(), "busy") {
			_ = held.Release()
			t.Fatalf("busy stderr = %q, want busy message", errBuf.String())
		}
		_ = held.Release()

		marker := filepath.Join(dataDir, collectUnfinishedFile)
		if _, err := os.Lstat(marker); !os.IsNotExist(err) {
			t.Errorf("marker exists after busy collect: err=%v", err)
		}
		wantLine := "xs: collected " + t0.Local().Format("15:04") + " (0m ago)"
		_, sOut, _ := searchRun(ctx, "busyword")
		if !strings.Contains(sOut, wantLine) || strings.Contains(sOut, "did not finish") {
			t.Errorf("search stdout = %q, want %q", sOut, wantLine)
		}
		_, sjOut, _ := searchRun(ctx, "--json", "busyword")
		assertJSONUnfinished(t, "busy search", sjOut, t0.Format(time.RFC3339), false)
		_, rjOut, _ := runRecent(ctx, "--json")
		assertJSONUnfinished(t, "busy recent", rjOut, t0.Format(time.RFC3339), false)
	})

	t.Run("failed_before_any_complete_collect", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		root := filepath.Join(home, "locked-claude")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
		if err := os.Chmod(root, 0o000); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: root}},
		})
		t.Chdir(home)

		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect = %d, want 1", code)
		}
		if _, err := os.Lstat(filepath.Join(dataDir, collectUnfinishedFile)); err != nil {
			t.Fatalf("marker missing after failed first collect: %v", err)
		}
		if _, ok := loadCollected(dataDir); ok {
			t.Fatal("collected file should not exist")
		}

		wantLine := "xs: never collected completely. Run xs collect."
		_, sOut, sErr := searchRun(ctx, "-A", "anything")
		if !strings.Contains(sOut, wantLine) || strings.Contains(sOut, "did not finish") {
			t.Errorf("search stdout = %q (stderr=%q), want %q", sOut, sErr, wantLine)
		}
		_, rOut, rErr := runRecent(ctx, "-A")
		if !strings.Contains(rOut, wantLine) || strings.Contains(rOut, "did not finish") {
			t.Errorf("recent stdout = %q (stderr=%q), want %q", rOut, rErr, wantLine)
		}
	})
}

func TestCollectCompletionAndDetails(t *testing.T) {
	ctx := context.Background()

	t.Run("unreadable_session_saves_time_and_hides_details_off_tty", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		projRoot := filepath.Join(home, "proj")
		workDir := filepath.Join(home, "work")
		if err := os.MkdirAll(filepath.Join(projRoot, "-proj"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		goodFile := filepath.Join(projRoot, "-proj", "good.jsonl")
		badName := "secret-session-name.jsonl"
		badFile := filepath.Join(projRoot, "-proj", badName)
		line := `{"type":"user","sessionId":"good","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"ok"}}` + "\n"
		if err := os.WriteFile(goodFile, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(badFile, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(badFile, 0o600) })
		if err := os.Chmod(badFile, 0o000); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
		})

		t0 := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
		withFakeClock(t, t0)

		// Ordinary buffer as stderr: no file or session name printed, but time IS saved.
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect = %d, want 1", code)
		}
		if got, ok := loadCollected(dataDir); !ok || !got.Equal(t0) {
			t.Errorf("loadCollected = (%v, %v), want (%v, true)", got, ok, t0)
		}
		all := out.String() + errBuf.String()
		if strings.Contains(all, badName) || strings.Contains(all, "secret-session-name") {
			t.Errorf("non-tty output leaked session/file name: %q", all)
		}

		// With terminal check returning true: detail line IS printed behind "  | ".
		origTTY := isTerminal
		isTerminal = func(io.Writer) bool { return true }
		t.Cleanup(func() { isTerminal = origTTY })

		out.Reset()
		errBuf.Reset()
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect(tty) = %d, want 1", code)
		}
		if !strings.Contains(errBuf.String(), "  | ") || !strings.Contains(errBuf.String(), badName) {
			t.Errorf("tty stderr = %q, want '  | ' line naming %q", errBuf.String(), badName)
		}
	})

	t.Run("unreadable_root_does_not_save_time_claude_and_worker", func(t *testing.T) {
		for _, kind := range []string{"claude", "worker"} {
			t.Run(kind, func(t *testing.T) {
				home := testkit.Env(t)
				dataDir := filepath.Join(home, ".local", "share", "xs")
				root := filepath.Join(home, "locked-"+kind)
				if err := os.Mkdir(root, 0o700); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
				if err := os.Chmod(root, 0o000); err != nil {
					t.Fatal(err)
				}
				writeSettings(t, home, config.Config{
					DataDir: dataDir,
					Sources: []config.Source{{Name: kind, Kind: kind, Path: root}},
				})
				var out, errBuf bytes.Buffer
				if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
					t.Fatalf("Collect(%s) = %d, want 1", kind, code)
				}
				if _, ok := loadCollected(dataDir); ok {
					t.Errorf("%s: collected time was saved despite unreadable root", kind)
				}
			})
		}
	})

	t.Run("never_existed_saves_time_and_gone_after_collect_and_rebuild_fails", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		missing := filepath.Join(home, "never-there")
		live := filepath.Join(home, "live-claude")
		workDir := filepath.Join(home, "work")
		if err := os.MkdirAll(filepath.Join(live, "-proj"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"c1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"hello"}}` + "\n"
		if err := os.WriteFile(filepath.Join(live, "-proj", "c1.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{
				{Name: "future", Kind: "claude", Path: missing},
				{Name: "live", Kind: "claude", Path: live},
			},
		})
		t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		now := withFakeClock(t, t0)

		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
			t.Fatalf("first Collect = %d, out=%q err=%q", code, out.String(), errBuf.String())
		}
		if got, ok := loadCollected(dataDir); !ok || !got.Equal(t0) {
			t.Fatalf("collected after first run = (%v, %v), want (%v, true)", got, ok, t0)
		}

		// Move live away and advance clock.
		movedLive := filepath.Join(home, "live-claude-moved")
		if err := os.Rename(live, movedLive); err != nil {
			t.Fatal(err)
		}
		*now = t0.Add(30 * time.Minute)
		out.Reset()
		errBuf.Reset()
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect after move = %d, want 1", code)
		}
		wantGone := "collect: the source folder " + live + " is gone"
		if !strings.Contains(errBuf.String(), wantGone) {
			t.Errorf("stderr = %q, want %q", errBuf.String(), wantGone)
		}
		if got, ok := loadCollected(dataDir); !ok || !got.Equal(t0) {
			t.Errorf("collected updated despite gone folder: (%v, %v), want (%v, true)", got, ok, t0)
		}

		// Rebuild, then collect again: still fails and names the gone folder.
		out.Reset()
		errBuf.Reset()
		if code := Rebuild(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
			t.Fatalf("Rebuild = %d, out=%q err=%q", code, out.String(), errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect after Rebuild = %d, want 1", code)
		}
		if !strings.Contains(errBuf.String(), wantGone) {
			t.Errorf("stderr after Rebuild = %q, want %q", errBuf.String(), wantGone)
		}
		if got, ok := loadCollected(dataDir); !ok || !got.Equal(t0) {
			t.Errorf("collected updated after Rebuild: (%v, %v), want (%v, true)", got, ok, t0)
		}
	})

	t.Run("save_collected_failure_exits_1", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		if err := os.MkdirAll(filepath.Join(dataDir, collectedFile), 0o700); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "claude", Kind: "claude", Path: filepath.Join(home, "absent")}},
		})
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect(save fail) = %d, want 1", code)
		}
		if !strings.Contains(errBuf.String(), "collect time") {
			t.Errorf("stderr = %q, want message about saving collect time", errBuf.String())
		}
	})

	t.Run("sanitizes_escape_in_gone_path", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		live := filepath.Join(home, "live-\x1b[31mred")
		workDir := filepath.Join(home, "work")
		if err := os.MkdirAll(filepath.Join(live, "-proj"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"c1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"hello"}}` + "\n"
		if err := os.WriteFile(filepath.Join(live, "-proj", "c1.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir: dataDir,
			Sources: []config.Source{{Name: "live", Kind: "claude", Path: live}},
		})
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
			t.Fatalf("first Collect = %d, err=%q", code, errBuf.String())
		}
		if err := os.Rename(live, filepath.Join(home, "moved-away")); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errBuf.Reset()
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("second Collect = %d, want 1", code)
		}
		if strings.ContainsRune(errBuf.String(), 0x1b) {
			t.Errorf("stderr leaked ESC byte: %q", errBuf.String())
		}
	})
}

func TestCollectLockAndSettingsErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("unknown_settings_key", func(t *testing.T) {
		home := testkit.Env(t)
		settingsPath := config.SettingsFile(filepath.Join(home, ".config", "xs"))
		if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, []byte(`{"bogus_setting_key": true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect(unknown key) = %d, want 1", code)
		}
		if !strings.Contains(errBuf.String(), settingsPath) || !strings.Contains(errBuf.String(), "bogus_setting_key") {
			t.Errorf("stderr = %q, want settings path and bogus_setting_key", errBuf.String())
		}
	})

	t.Run("data_dir_is_symlink", func(t *testing.T) {
		home := testkit.Env(t)
		target := filepath.Join(home, "real-data")
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(home, "link-data")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{DataDir: link})
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect(symlink) = %d, want 1", code)
		}
		if !strings.Contains(errBuf.String(), "the data folder is a link") {
			t.Errorf("stderr = %q, want 'the data folder is a link'", errBuf.String())
		}
	})

	t.Run("no_write_permission_in_data_dir", func(t *testing.T) {
		home := testkit.Env(t)
		parent := filepath.Join(home, "readonly-parent")
		if err := os.Mkdir(parent, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
		if err := os.Chmod(parent, 0o500); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{DataDir: filepath.Join(parent, "data")})
		var out, errBuf bytes.Buffer
		if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Collect(readonly) = %d, want 1", code)
		}
		if !strings.Contains(errBuf.String(), "no write permission in the data folder") {
			t.Errorf("stderr = %q, want 'no write permission in the data folder'", errBuf.String())
		}
	})
}

func TestCollectDefaultsWithoutGrokDirCompletes(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	claudeRoot := filepath.Join(home, ".claude", "projects")
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(filepath.Join(claudeRoot, "-work"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":"c-nogrok","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"nogrokbeacon"}}` + "\n"
	if err := os.WriteFile(filepath.Join(claudeRoot, "-work", "c-nogrok.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	// No settings.json and no ~/.grok folder.
	t0 := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	withFakeClock(t, t0)

	var out, errBuf bytes.Buffer
	if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
		t.Fatalf("Collect() = %d, out=%q err=%q", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "claude: copied 1\n") || !strings.Contains(out.String(), "claude: indexed 1\n") {
		t.Errorf("stdout = %q, want claude copied and indexed", out.String())
	}
	if got, ok := loadCollected(dataDir); !ok || !got.Equal(t0) {
		t.Errorf("loadCollected = (%v, %v), want (%v, true)", got, ok, t0)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, collectUnfinishedFile)); !os.IsNotExist(err) {
		t.Errorf("unexpected unfinished marker: %v", err)
	}
}

func TestCollectAgyListErrorsMarkUnfinishedAndKeepHeld(t *testing.T) {
	ctx := context.Background()
	origTimeout := agy.BusyTimeout
	agy.BusyTimeout = 100 * time.Millisecond
	t.Cleanup(func() { agy.BusyTimeout = origTimeout })

	writeAgyDB := func(t *testing.T, dbPath string, workDir string) {
		t.Helper()
		dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath)}).String()
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(workDir)}).String()
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES ('held-1', 'Held', ?)`, `["`+uri+`"]`); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name    string
		breakFn func(t *testing.T, dbPath string) func()
	}{
		{
			name: "missing_list",
			breakFn: func(t *testing.T, dbPath string) func() {
				if err := os.Remove(dbPath); err != nil {
					t.Fatal(err)
				}
				return func() {}
			},
		},
		{
			name: "locked_list",
			breakFn: func(t *testing.T, dbPath string) func() {
				dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath)}).String()
				db, err := sql.Open("sqlite", dsn)
				if err != nil {
					t.Fatal(err)
				}
				db.SetMaxOpenConns(1)
				conn, err := db.Conn(ctx)
				if err != nil {
					_ = db.Close()
					t.Fatal(err)
				}
				if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
					_ = conn.Close()
					_ = db.Close()
					t.Fatal(err)
				}
				return func() {
					_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
					_ = conn.Close()
					_ = db.Close()
				}
			},
		},
		{
			name: "not_a_database",
			breakFn: func(t *testing.T, dbPath string) func() {
				if err := os.WriteFile(dbPath, []byte("not a sqlite db"), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() {}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			dataDir := filepath.Join(home, ".local", "share", "xs")
			agyRoot := filepath.Join(home, ".gemini", "antigravity-cli")
			workDir := filepath.Join(home, "work")
			logsDir := filepath.Join(agyRoot, "brain", "held-1", ".system_generated", "logs")
			for _, d := range []string{workDir, logsDir} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			line := `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"agyheldbeacon"}` + "\n"
			if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
			writeAgyDB(t, dbPath, workDir)
			writeSettings(t, home, config.Config{
				DataDir: dataDir,
				Sources: []config.Source{{Name: "agy", Kind: "agy", Path: agyRoot}},
			})
			t.Chdir(workDir)

			t0 := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
			withFakeClock(t, t0)

			var out, errBuf bytes.Buffer
			if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
				t.Fatalf("initial Collect = %d, out=%q err=%q", code, out.String(), errBuf.String())
			}

			cleanup := tc.breakFn(t, dbPath)
			defer cleanup()

			out.Reset()
			errBuf.Reset()
			if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
				t.Fatalf("broken Collect = %d, want %d (out=%q err=%q)", code, ExitFail, out.String(), errBuf.String())
			}

			code, sOut, sErr := searchRun(ctx, "agyheldbeacon")
			if code != ExitOK || !strings.Contains(sOut, "agy:held-1") {
				t.Fatalf("search text: code=%d out=%q err=%q", code, sOut, sErr)
			}
			if !strings.Contains(sOut, "the newest one did not finish") {
				t.Fatalf("search text missing unfinished notice: %q", sOut)
			}
			code, sjOut, sjErr := searchRun(ctx, "--json", "agyheldbeacon")
			if code != ExitOK {
				t.Fatalf("search json: code=%d out=%q err=%q", code, sjOut, sjErr)
			}
			var raw map[string]any
			if err := json.Unmarshal([]byte(sjOut), &raw); err != nil {
				t.Fatalf("invalid search json: %v\n%s", err, sjOut)
			}
			if raw["collect_unfinished"] != true {
				t.Fatalf("collect_unfinished = %v, want true", raw["collect_unfinished"])
			}
		})
	}
}

func TestCollectMainGoneOutput(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	projRoot := filepath.Join(home, "secret-proj-root")
	helperDir := filepath.Join(home, "helper-work")
	otherDir := filepath.Join(home, "left-out-other")
	for _, d := range []string{helperDir, otherDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeHelper := func(native string) {
		p := filepath.Join(projRoot, "-proj", native, "subagents", "agent-a.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"user","sessionId":"` + native + `","timestamp":"2026-04-01T10:00:00Z","cwd":"` + helperDir + `","message":{"role":"user","content":"helpermsg"}}` + "\n"
		if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeHelper("mg1")
	writeSettings(t, home, config.Config{
		DataDir: dataDir,
		Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
	})

	// 0 left out: no "left out" line.
	var out, errBuf bytes.Buffer
	if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
		t.Fatalf("Collect(0) = %d, out=%q err=%q", code, out.String(), errBuf.String())
	}
	if strings.Contains(out.String()+errBuf.String(), "left out") {
		t.Fatalf("Collect(0) unexpectedly printed left out line: out=%q err=%q", out.String(), errBuf.String())
	}

	// Leave out an unrelated folder -> 1 left out line, exit code 0, no leaked names.
	out.Reset()
	errBuf.Reset()
	if code := LeaveOut(ctx, IO{Out: &out, Err: &errBuf}, []string{otherDir}); code != ExitOK {
		t.Fatalf("LeaveOut = %d, out=%q err=%q", code, out.String(), errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
		t.Fatalf("Collect(1) = %d, want ExitOK, out=%q err=%q", code, out.String(), errBuf.String())
	}
	wantOne := "1 session left out: its main conversation is gone and a folder is left out, so xs can't tell whether it belongs to it\n"
	if !strings.Contains(out.String(), wantOne) || errBuf.String() != "" {
		t.Fatalf("Collect(1) stdout=%q stderr=%q, want %q", out.String(), errBuf.String(), wantOne)
	}
	for _, leak := range []string{"mg1", helperDir, otherDir, projRoot} {
		if strings.Contains(out.String()+errBuf.String(), leak) {
			t.Errorf("Collect(1) leaked %q: %q", leak, out.String())
		}
	}

	// Add second helper-only session -> plural line, exit code 0.
	writeHelper("mg2")
	out.Reset()
	errBuf.Reset()
	if code := Collect(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
		t.Fatalf("Collect(2) = %d, want ExitOK, out=%q err=%q", code, out.String(), errBuf.String())
	}
	wantTwo := "2 sessions left out: their main conversation is gone and a folder is left out, so xs can't tell whether they belong to it\n"
	if !strings.Contains(out.String(), wantTwo) || errBuf.String() != "" {
		t.Fatalf("Collect(2) stdout=%q stderr=%q, want %q", out.String(), errBuf.String(), wantTwo)
	}
}

func TestIsTerminalDevNull(t *testing.T) {
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()
	if isTerminal(devNull) {
		t.Errorf("isTerminal(%s) = true, want false", os.DevNull)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	if isTerminal(w) {
		t.Error("isTerminal(pipe) = true, want false")
	}

	var buf bytes.Buffer
	if isTerminal(&buf) {
		t.Error("isTerminal(bytes.Buffer) = true, want false")
	}

	term := testkit.Terminal(t, "")
	if !isTerminal(term) {
		t.Error("isTerminal(pty) = false, want true")
	}
}
