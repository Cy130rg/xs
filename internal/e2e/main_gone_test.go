package e2e

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/testkit"
)

func listRawFiles(t *testing.T, dataDir string) []string {
	t.Helper()
	rawRoot := filepath.Join(dataDir, "raw")
	var out []string
	err := filepath.WalkDir(rawRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			rel, rerr := filepath.Rel(rawRoot, path)
			if rerr != nil {
				return rerr
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", rawRoot, err)
	}
	slices.Sort(out)
	return out
}

func writeClaudeHelperOnly(t *testing.T, claudeDir, proj, native, cwd, text string, mtime time.Time) string {
	t.Helper()
	p := filepath.Join(claudeDir, proj, native, "subagents", "agent-a.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	line := map[string]any{
		"type":      "user",
		"sessionId": native,
		"timestamp": "2026-06-02T10:00:00Z",
		"cwd":       cwd,
		"message":   map[string]any{"role": "user", "content": text},
	}
	b, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

func setupMainGoneEnv(t *testing.T) (home, claudeDir, dataDir, helperDir, otherDir string, env []string) {
	t.Helper()
	home = testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	dataDir = filepath.Join(home, ".local", "share", "xs")
	claudeDir = filepath.Join(home, ".claude", "projects")
	helperDir = filepath.Join(home, "helper-proj")
	otherDir = filepath.Join(home, "other-proj")
	for _, d := range []string{settingsDir, claudeDir, helperDir, otherDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := map[string]any{
		"data_dir": dataDir,
		"sources":  []map[string]any{{"name": "claude", "kind": "claude", "path": claudeDir}},
	}
	b, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "XDG_DATA_HOME="+filepath.Join(home, ".local", "share"))
	return home, claudeDir, dataDir, helperDir, otherDir, env
}

func TestMainGoneHelpersLifecycle(t *testing.T) {
	binPath := buildXS(t)
	home, claudeDir, dataDir, helperDir, otherDir, env := setupMainGoneEnv(t)
	word := "maingonebeaconalpha"
	t0 := time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)
	writeClaudeHelperOnly(t, claudeDir, "-proj", "orphan1", helperDir, "hello "+word, t0)

	// 1. Nothing left out, only a helper's file: found after one collect.
	stdout, stderr, code := runXSIn(t, binPath, home, env, "collect")
	if code != 0 {
		t.Fatalf("collect 1 exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "left out") {
		t.Fatalf("collect 1 unexpectedly mentioned left out: stdout=%q stderr=%q", stdout, stderr)
	}
	stdout, stderr, code = runXSIn(t, binPath, home, env, "search", "-A", word)
	if code != 0 || !strings.Contains(stdout, "claude:orphan1.agent-a") {
		t.Fatalf("search 1 exit=%d stdout=%q stderr=%q, want claude:orphan1.agent-a", code, stdout, stderr)
	}

	// 2. Leave out an unrelated folder: not found at once, before any collect.
	rawBefore := listRawFiles(t, dataDir)
	stdout, stderr, code = runXSIn(t, binPath, home, env, "leave-out", otherDir)
	if code != 0 {
		t.Fatalf("leave-out exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = runXSIn(t, binPath, home, env, "search", "-A", word)
	if code != 1 || strings.Contains(stdout, "orphan1") {
		t.Fatalf("search after leave-out exit=%d stdout=%q stderr=%q, want not found", code, stdout, stderr)
	}

	// Collect after leave-out: still not found, nothing new under raw/, counts 1.
	wantOne := "1 session left out: its main conversation is gone and a folder is left out, so xs can't tell whether it belongs to it"
	stdout, stderr, code = runXSIn(t, binPath, home, env, "collect")
	if code != 0 || !strings.Contains(stdout, wantOne) {
		t.Fatalf("collect 2 exit=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, wantOne)
	}
	if gotRaw := listRawFiles(t, dataDir); !slices.Equal(gotRaw, rawBefore) {
		t.Fatalf("raw/ changed after collect 2: got %v, want %v", gotRaw, rawBefore)
	}
	stdout, stderr, code = runXSIn(t, binPath, home, env, "search", "-A", word)
	if code != 1 || strings.Contains(stdout, word) {
		t.Fatalf("search(%s) after collect 2 exit=%d stdout=%q stderr=%q, want not found", word, code, stdout, stderr)
	}

	// Rebuild while left out: still not found, next collect still counts 1 and adds nothing under raw/.
	stdout, stderr, code = runXSIn(t, binPath, home, env, "rebuild")
	if code != 0 {
		t.Fatalf("rebuild exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = runXSIn(t, binPath, home, env, "search", "-A", word)
	if code != 1 || strings.Contains(stdout, word) {
		t.Fatalf("search(%s) after rebuild exit=%d stdout=%q stderr=%q, want not found", word, code, stdout, stderr)
	}
	stdout, stderr, code = runXSIn(t, binPath, home, env, "collect")
	if code != 0 || !strings.Contains(stdout, wantOne) {
		t.Fatalf("collect 3 after rebuild exit=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, wantOne)
	}
	if gotRaw := listRawFiles(t, dataDir); !slices.Equal(gotRaw, rawBefore) {
		t.Fatalf("raw/ changed after collect 3: got %v, want %v", gotRaw, rawBefore)
	}

	// A brand-new helper-only session added while a folder is left out is never copied under raw/.
	word2 := "maingonebeaconbeta"
	writeClaudeHelperOnly(t, claudeDir, "-proj", "orphan2", helperDir, "hello "+word2, t0.Add(time.Minute))
	wantTwo := "2 sessions left out: their main conversation is gone and a folder is left out, so xs can't tell whether they belong to it"
	stdout, stderr, code = runXSIn(t, binPath, home, env, "collect")
	if code != 0 || !strings.Contains(stdout, wantTwo) {
		t.Fatalf("collect 4 with orphan2 exit=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, wantTwo)
	}
	if gotRaw := listRawFiles(t, dataDir); !slices.Equal(gotRaw, rawBefore) {
		t.Fatalf("orphan2 was copied under raw/ while a folder was left out: got %v, want %v", gotRaw, rawBefore)
	}
	stdout, stderr, code = runXSIn(t, binPath, home, env, "search", "-A", word2)
	if code != 1 || strings.Contains(stdout, word2) {
		t.Fatalf("search(%s) while left out exit=%d stdout=%q stderr=%q, want not found", word2, code, stdout, stderr)
	}

	// 4. Undo the left-out folder: found again after one collect, even though rebuild ran while left out.
	stdout, stderr, code = runXSIn(t, binPath, home, env, "leave-out", "--undo", otherDir)
	if code != 0 {
		t.Fatalf("leave-out --undo exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = runXSIn(t, binPath, home, env, "collect")
	if code != 0 || strings.Contains(stdout+stderr, "left out") {
		t.Fatalf("collect 5 after undo exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, tc := range []struct{ word, id string }{{word, "claude:orphan1.agent-a"}, {word2, "claude:orphan2.agent-a"}} {
		stdout, stderr, code = runXSIn(t, binPath, home, env, "search", "-A", tc.word)
		if code != 0 || !strings.Contains(stdout, tc.id) {
			t.Fatalf("search(%s) after undo exit=%d stdout=%q stderr=%q, want %s", tc.word, code, stdout, stderr, tc.id)
		}
	}
}

func TestMainGoneHelpersMarkerInSameCollect(t *testing.T) {
	binPath := buildXS(t)
	t0 := time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name        string
		helperTime  time.Time
		markedTime  time.Time
		expectNoRaw bool
	}{
		// List() returns newest first, so newer timestamp is read first.
		{name: "helper_before_marked", helperTime: t0.Add(time.Minute), markedTime: t0, expectNoRaw: false},
		{name: "marked_before_helper", helperTime: t0, markedTime: t0.Add(time.Minute), expectNoRaw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, claudeDir, dataDir, helperDir, markedDir, env := setupMainGoneEnv(t)
			if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			word := "samecollectbeacon"
			writeClaudeHelperOnly(t, claudeDir, "-proj", "orphan1", helperDir, "hello "+word, tc.helperTime)
			writeClaudeSession(t, claudeDir, "-proj", "marked1", markedDir, "secret marked text")
			mp := filepath.Join(claudeDir, "-proj", "marked1.jsonl")
			if err := os.Chtimes(mp, tc.markedTime, tc.markedTime); err != nil {
				t.Fatal(err)
			}

			wantOne := "1 session left out: its main conversation is gone and a folder is left out, so xs can't tell whether it belongs to it"
			stdout, stderr, code := runXSIn(t, binPath, home, env, "collect")
			if code != 0 || !strings.Contains(stdout, wantOne) {
				t.Fatalf("collect exit=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, wantOne)
			}
			if tc.expectNoRaw && hasRawEntry(t, dataDir, "orphan1") {
				t.Fatalf("orphan1 was copied under raw/ even though marked session was read first")
			}
			stdout, stderr, code = runXSIn(t, binPath, home, env, "search", "-A", word)
			if code != 1 || strings.Contains(stdout, "orphan1") {
				t.Fatalf("search exit=%d stdout=%q stderr=%q, want not found", code, stdout, stderr)
			}
		})
	}
}
