package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/config"
	"xs/internal/testkit"
)

func buildXSBinary(t *testing.T) string {
	t.Helper()
	return buildXS(t)
}

func newXSEnv(t *testing.T) (home, settingsDir, dataDir string, env []string) {
	t.Helper()
	home = testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	settingsDir = filepath.Join(configHome, "xs")
	dataDir = filepath.Join(dataHome, "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings dir: %v", err)
	}
	env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=/usr/bin:/bin",
	}
	return home, settingsDir, dataDir, env
}

func runXSWithInput(t *testing.T, bin string, env []string, dir, stdin string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Dir = dir
	if stdin != "" {
		cmd.Stdin = testkit.Terminal(t, stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run xs %v: %v", args, err)
		}
		exitCode = exitErr.ExitCode()
	}
	return outBuf.String(), errBuf.String(), exitCode
}

func writeClaudeTurn(t *testing.T, claudeDir, projectKey, id, cwd, ts, text string) {
	t.Helper()
	dir := filepath.Join(claudeDir, projectKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	line := map[string]any{
		"type":      "user",
		"sessionId": id,
		"timestamp": ts,
		"cwd":       cwd,
		"message":   map[string]any{"role": "user", "content": text},
	}
	b, err := json.Marshal(line)
	if err != nil {
		t.Fatalf("marshal claude turn: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), append(b, '\n'), 0o600); err != nil {
		t.Fatalf("write claude session %s: %v", id, err)
	}
}

func writeSettingsDoc(t *testing.T, settingsDir string, doc map[string]any) {
	t.Helper()
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), b, 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
}

func assertNoLegacyWord(t *testing.T, label, stdout, stderr string) {
	t.Helper()
	if strings.Contains(strings.ToLower(stdout), "room") || strings.Contains(strings.ToLower(stderr), "room") {
		t.Errorf("%s leaked legacy word:\nstdout:\n%s\nstderr:\n%s", label, stdout, stderr)
	}
}

func assertJSONHasFolderNoLegacyKey(t *testing.T, label, raw string) {
	t.Helper()
	var check func(any)
	foundFolder := false
	check = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if _, has := x["room"]; has {
				t.Errorf("%s JSON has legacy key \"room\": %s", label, raw)
			}
			if _, has := x["folder"]; has {
				foundFolder = true
			}
			for _, child := range x {
				check(child)
			}
		case []any:
			for _, child := range x {
				check(child)
			}
		}
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("%s invalid JSON: %v\n%s", label, err, raw)
	}
	check(parsed)
	if !foundFolder {
		t.Errorf("%s JSON missing \"folder\" field: %s", label, raw)
	}
}

func TestFolderWordingNoLegacyWord(t *testing.T) {
	bin := buildXSBinary(t)
	home, settingsDir, _, env := newXSEnv(t)
	base := testkit.TempDir(t)
	claudeDir := filepath.Join(t.TempDir(), "claude-projects")
	alpha := filepath.Join(base, "alpha")
	empty := filepath.Join(base, "empty")
	dupA := filepath.Join(base, "one", "dup")
	dupB := filepath.Join(base, "two", "dup")
	for _, d := range []string{alpha, empty, dupA, dupB} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeClaudeTurn(t, claudeDir, "alpha", "s-alpha", alpha, "2026-12-20T10:00:00Z", "lantern signal alpha")
	writeClaudeTurn(t, claudeDir, "dup-a", "s-dupa", dupA, "2026-12-20T10:01:00Z", "lantern dup a")
	writeClaudeTurn(t, claudeDir, "dup-b", "s-dupb", dupB, "2026-12-20T10:02:00Z", "lantern dup b")
	writeSettingsDoc(t, settingsDir, map[string]any{
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
	})
	if out, stderr, code := runXSWithInput(t, bin, env, home, "", "collect"); code != 0 {
		t.Fatalf("collect failed: code=%d out=%q err=%q", code, out, stderr)
	}

	// General help and -h of every command.
	helpCases := [][]string{
		{},
		{"-h"},
		{"--help"},
		{"help"},
		{"search", "-h"},
		{"recent", "-h"},
		{"show", "-h"},
		{"collect", "-h"},
		{"rebuild", "-h"},
		{"forget", "-h"},
		{"leave-out", "-h"},
		{"scrub", "-h"},
		{"where", "-h"},
		{"version", "-h"},
		{"setup", "-h"},
	}
	for _, args := range helpCases {
		out, stderr, _ := runXSWithInput(t, bin, env, home, "", args...)
		assertNoLegacyWord(t, fmt.Sprintf("help %v", args), out, stderr)
	}

	// Search with hits (text and --json).
	out, stderr, code := runXSWithInput(t, bin, env, alpha, "", "lantern")
	if code != 0 || !strings.Contains(out, "folder="+alpha) {
		t.Fatalf("search hits text: code=%d out=%q err=%q", code, out, stderr)
	}
	assertNoLegacyWord(t, "search hits text", out, stderr)

	out, stderr, code = runXSWithInput(t, bin, env, alpha, "", "lantern", "--json")
	if code != 0 {
		t.Fatalf("search hits json: code=%d out=%q err=%q", code, out, stderr)
	}
	assertNoLegacyWord(t, "search hits json", out, stderr)
	assertJSONHasFolderNoLegacyKey(t, "search hits json", out)

	// Hits only elsewhere (default cwd and --folder, text and --json).
	for _, tc := range []struct {
		label string
		dir   string
		args  []string
		want  string
	}{
		{"elsewhere default text", empty, []string{"lantern"}, "in other folders; add -A"},
		{"elsewhere folder text", empty, []string{"--folder", "alpha", "dup"}, "in other folders; use -A instead of --folder"},
		{"elsewhere default json", empty, []string{"lantern", "--json"}, `"elsewhere": 3`},
		{"elsewhere folder json", empty, []string{"--folder", "dup-none", "lantern", "--json"}, ""},
	} {
		out, stderr, code := runXSWithInput(t, bin, env, tc.dir, "", tc.args...)
		if code == 0 {
			t.Errorf("%s expected non-zero exit", tc.label)
		}
		if tc.want != "" && !strings.Contains(out, tc.want) {
			t.Errorf("%s output %q missing %q", tc.label, out, tc.want)
		}
		assertNoLegacyWord(t, tc.label, out, stderr)
	}
	out, stderr, code = runXSWithInput(t, bin, env, alpha, "", "--folder", "alpha", "dup", "--json")
	if code == 0 || !strings.Contains(out, `"elsewhere": 2`) {
		t.Errorf("elsewhere folder dup json: code=%d out=%q err=%q", code, out, stderr)
	}
	assertNoLegacyWord(t, "elsewhere folder dup json", out, stderr)

	// Unknown folder (text and --json).
	for _, args := range [][]string{{"--folder", "nosuch", "lantern"}, {"--folder", "nosuch", "lantern", "--json"}} {
		out, stderr, code := runXSWithInput(t, bin, env, alpha, "", args...)
		if code == 0 || !strings.Contains(stderr, `no folder called "nosuch"`) {
			t.Errorf("unknown %v: code=%d out=%q err=%q", args, code, out, stderr)
		}
		assertNoLegacyWord(t, fmt.Sprintf("unknown %v", args), out, stderr)
	}

	// Ambiguous folder (text and --json).
	for _, args := range [][]string{{"--folder", "dup", "lantern"}, {"--folder", "dup", "lantern", "--json"}} {
		out, stderr, code := runXSWithInput(t, bin, env, alpha, "", args...)
		if code == 0 || !strings.Contains(stderr, `"dup" is not the name of one folder`) {
			t.Errorf("ambiguous %v: code=%d out=%q err=%q", args, code, out, stderr)
		}
		assertNoLegacyWord(t, fmt.Sprintf("ambiguous %v", args), out, stderr)
	}

	// recent (text and --json).
	out, stderr, code = runXSWithInput(t, bin, env, alpha, "", "recent")
	if code != 0 || !strings.Contains(out, "folder="+alpha) {
		t.Fatalf("recent text: code=%d out=%q err=%q", code, out, stderr)
	}
	assertNoLegacyWord(t, "recent text", out, stderr)

	out, stderr, code = runXSWithInput(t, bin, env, alpha, "", "recent", "--json")
	if code != 0 {
		t.Fatalf("recent json: code=%d out=%q err=%q", code, out, stderr)
	}
	assertNoLegacyWord(t, "recent json", out, stderr)
	assertJSONHasFolderNoLegacyKey(t, "recent json", out)

	// show (text and --json).
	out, stderr, code = runXSWithInput(t, bin, env, alpha, "", "show", "claude:s-alpha")
	if code != 0 || !strings.Contains(out, "folder="+alpha) {
		t.Fatalf("show text: code=%d out=%q err=%q", code, out, stderr)
	}
	assertNoLegacyWord(t, "show text", out, stderr)

	out, stderr, code = runXSWithInput(t, bin, env, alpha, "", "show", "claude:s-alpha", "--json")
	if code != 0 {
		t.Fatalf("show json: code=%d out=%q err=%q", code, out, stderr)
	}
	assertNoLegacyWord(t, "show json", out, stderr)
	assertJSONHasFolderNoLegacyKey(t, "show json", out)
}

func TestFolderAliasAndConflict(t *testing.T) {
	bin := buildXSBinary(t)
	home, settingsDir, _, env := newXSEnv(t)
	base := t.TempDir()
	claudeDir := filepath.Join(t.TempDir(), "claude-projects")
	alpha := filepath.Join(base, "alpha")
	beta := filepath.Join(base, "beta")
	for _, d := range []string{alpha, beta} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeClaudeTurn(t, claudeDir, "alpha", "s-alpha", alpha, "2026-12-20T10:00:00Z", "aliastoken alpha")
	writeClaudeTurn(t, claudeDir, "beta", "s-beta", beta, "2026-12-20T10:01:00Z", "aliastoken beta")
	writeSettingsDoc(t, settingsDir, map[string]any{
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
	})
	if out, stderr, code := runXSWithInput(t, bin, env, home, "", "collect"); code != 0 {
		t.Fatalf("collect failed: code=%d out=%q err=%q", code, out, stderr)
	}

	// Same output for --folder and --room.
	for _, sub := range [][]string{
		{"search", "aliastoken"},
		{"search", "aliastoken", "--json"},
		{"recent"},
		{"recent", "--json"},
		{"show", "claude:s-alpha"},
		{"show", "claude:s-alpha", "--json"},
	} {
		fArgs := append(append([]string{}, sub...), "--folder", "alpha")
		rArgs := append(append([]string{}, sub...), "--room", "alpha")
		sameArgs := append(append([]string{}, sub...), "--folder", "alpha", "--room", "alpha")
		fOut, fErr, fCode := runXSWithInput(t, bin, env, base, "", fArgs...)
		rOut, rErr, rCode := runXSWithInput(t, bin, env, base, "", rArgs...)
		sOut, sErr, sCode := runXSWithInput(t, bin, env, base, "", sameArgs...)
		if fCode != 0 || rCode != 0 || sCode != 0 {
			t.Errorf("%v codes: folder=%d room=%d both=%d (errs: %q / %q / %q)", sub, fCode, rCode, sCode, fErr, rErr, sErr)
		}
		if fOut != rOut || fOut != sOut || fErr != rErr || fErr != sErr {
			t.Errorf("%v outputs differ:\nfolder=%q\nroom=%q\nboth=%q", sub, fOut, rOut, sOut)
		}
	}

	// Both at once with different values exit 2.
	for _, args := range [][]string{
		{"search", "--folder", "alpha", "--room", "beta", "aliastoken"},
		{"search", "--room", "beta", "--folder", "alpha", "aliastoken"},
		{"recent", "--folder", "alpha", "--room", "beta"},
		{"show", "--folder", "alpha", "--room", "beta", "claude:s-alpha"},
	} {
		out, stderr, code := runXSWithInput(t, bin, env, base, "", args...)
		if code != 2 {
			t.Errorf("%v exit = %d, want 2 (out=%q err=%q)", args, code, out, stderr)
		}
	}
}

func TestFolderMarkersAndLegacySettings(t *testing.T) {
	bin := buildXSBinary(t)
	home, settingsDir, _, env := newXSEnv(t)
	base := t.TempDir()
	claudeDir := filepath.Join(t.TempDir(), "claude-projects")
	proj := filepath.Join(base, "proj")
	sub := filepath.Join(proj, "nested")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "PROJECT.md"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeClaudeTurn(t, claudeDir, "proj", "s-proj", sub, "2026-12-20T10:00:00Z", "markertoken here")
	wantProj := proj
	if resolved, err := filepath.EvalSymlinks(proj); err == nil {
		wantProj = resolved
	}
	wantSub := sub
	if resolved, err := filepath.EvalSymlinks(sub); err == nil {
		wantSub = resolved
	}
	settingsPath := filepath.Join(settingsDir, "settings.json")
	defaults, _, err := config.Defaults()
	if err != nil {
		t.Fatalf("config.Defaults(): %v", err)
	}
	assertJSONKey := func(label string, raw []byte, wantKey, forbidKey string) {
		t.Helper()
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("%s invalid settings JSON: %v\n%s", label, err, raw)
		}
		if _, ok := obj[wantKey]; !ok {
			t.Errorf("%s settings JSON missing %q:\n%s", label, wantKey, raw)
		}
		if _, ok := obj[forbidKey]; ok {
			t.Errorf("%s settings JSON unexpectedly has %q:\n%s", label, forbidKey, raw)
		}
	}
	assertMarkerFolder := func(label, out string) {
		t.Helper()
		var fr jsonFindResult
		if err := json.Unmarshal([]byte(out), &fr); err != nil {
			t.Fatalf("%s invalid find JSON: %v\n%s", label, err, out)
		}
		if len(fr.Hits) != 1 || fr.Hits[0].Session.Room != wantProj || fr.Hits[0].Session.Room == wantSub {
			t.Errorf("%s resolved hits=%+v, want single hit with folder=%q (not %q)", label, fr.Hits, wantProj, wantSub)
		}
	}

	// Collect with legacy "rooms" key.
	writeSettingsDoc(t, settingsDir, map[string]any{
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
		"rooms": []map[string]any{
			{"root": base, "marker": "PROJECT.md"},
		},
	})
	if out, stderr, code := runXSWithInput(t, bin, env, home, "", "collect"); code != 0 {
		t.Fatalf("collect with legacy rooms failed: code=%d out=%q err=%q", code, out, stderr)
	}
	legacyOut, legacyErr, code := runXSWithInput(t, bin, env, sub, "", "markertoken", "--json")
	if code != 0 {
		t.Fatalf("search with legacy rooms failed: code=%d out=%q err=%q", code, legacyOut, legacyErr)
	}
	assertNoLegacyWord(t, "legacy rooms search", legacyOut, legacyErr)
	assertJSONHasFolderNoLegacyKey(t, "legacy rooms search", legacyOut)
	assertMarkerFolder("legacy rooms search", legacyOut)

	// Load and marshal legacy "rooms" settings: preserves "rooms" key.
	loadedLegacy, err := config.LoadFile(context.Background(), settingsPath, defaults)
	if err != nil {
		t.Fatalf("LoadFile(legacy rooms): %v", err)
	}
	legacyBytes, err := json.MarshalIndent(loadedLegacy, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(legacy rooms): %v", err)
	}
	assertJSONKey("legacy rooms round-trip", legacyBytes, "rooms", "folder_markers")
	if err := os.WriteFile(settingsPath, legacyBytes, 0o600); err != nil {
		t.Fatalf("write round-tripped legacy rooms settings: %v", err)
	}
	rtLegacyOut, rtLegacyErr, code := runXSWithInput(t, bin, env, sub, "", "markertoken", "--json")
	if code != 0 {
		t.Fatalf("search after legacy rooms round-trip failed: code=%d out=%q err=%q", code, rtLegacyOut, rtLegacyErr)
	}
	assertMarkerFolder("legacy rooms round-trip search", rtLegacyOut)

	// Switch to "folder_markers" without rebuilding: same folder resolved.
	writeSettingsDoc(t, settingsDir, map[string]any{
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
		"folder_markers": []map[string]any{
			{"root": base, "marker": "PROJECT.md"},
		},
	})
	newOut, newErr, code := runXSWithInput(t, bin, env, sub, "", "markertoken", "--json")
	if code != 0 {
		t.Fatalf("search with folder_markers failed: code=%d out=%q err=%q", code, newOut, newErr)
	}
	assertMarkerFolder("folder_markers search", newOut)
	if newOut != legacyOut {
		t.Errorf("folder_markers output differs from legacy rooms:\nfolder_markers:\n%s\nrooms:\n%s", newOut, legacyOut)
	}

	// Load and marshal "folder_markers" settings: preserves "folder_markers" key.
	loadedNew, err := config.LoadFile(context.Background(), settingsPath, defaults)
	if err != nil {
		t.Fatalf("LoadFile(folder_markers): %v", err)
	}
	newBytes, err := json.MarshalIndent(loadedNew, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(folder_markers): %v", err)
	}
	assertJSONKey("folder_markers round-trip", newBytes, "folder_markers", "rooms")
	if err := os.WriteFile(settingsPath, newBytes, 0o600); err != nil {
		t.Fatalf("write round-tripped folder_markers settings: %v", err)
	}
	rtNewOut, rtNewErr, code := runXSWithInput(t, bin, env, sub, "", "markertoken", "--json")
	if code != 0 {
		t.Fatalf("search after folder_markers round-trip failed: code=%d out=%q err=%q", code, rtNewOut, rtNewErr)
	}
	assertMarkerFolder("folder_markers round-trip search", rtNewOut)

	// Fresh default config writes "folder_markers" (no "rooms").
	defBytes, err := json.MarshalIndent(defaults, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(defaults): %v", err)
	}
	assertJSONKey("new default settings", defBytes, "folder_markers", "rooms")

	// Both keys in one file are refused with an error naming both.
	writeSettingsDoc(t, settingsDir, map[string]any{
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
		"rooms": []map[string]any{
			{"root": base, "marker": "PROJECT.md"},
		},
		"folder_markers": []map[string]any{
			{"root": base, "marker": "PROJECT.md"},
		},
	})
	_, stderr, code := runXSWithInput(t, bin, env, sub, "", "where")
	if code == 0 || !strings.Contains(stderr, "folder_markers") || !strings.Contains(stderr, "rooms") {
		t.Errorf("both keys: code=%d err=%q, want non-zero naming both folder_markers and rooms", code, stderr)
	}
}

func TestFolderPathCoversSubfolders(t *testing.T) {
	bin := buildXSBinary(t)
	home, settingsDir, _, env := newXSEnv(t)
	base := t.TempDir()
	claudeDir := filepath.Join(t.TempDir(), "claude-projects")
	work := filepath.Join(base, "work")
	workA := filepath.Join(work, "a")
	workAB := filepath.Join(workA, "b")
	workshop := filepath.Join(base, "workshop")
	workX := filepath.Join(base, "work_x")
	for _, d := range []string{work, workA, workAB, workshop, workX} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeClaudeTurn(t, claudeDir, "work", "s-work", work, "2026-12-20T10:00:00Z", "subtok work")
	writeClaudeTurn(t, claudeDir, "work-a", "s-a", workA, "2026-12-20T10:01:00Z", "subtok work-a")
	writeClaudeTurn(t, claudeDir, "work-ab", "s-ab", workAB, "2026-12-20T10:02:00Z", "subtok work-ab")
	writeClaudeTurn(t, claudeDir, "workshop", "s-shop", workshop, "2026-12-20T10:03:00Z", "subtok workshop")
	writeClaudeTurn(t, claudeDir, "work-x", "s-x", workX, "2026-12-20T10:04:00Z", "subtok work-x")
	writeSettingsDoc(t, settingsDir, map[string]any{
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
	})
	if out, stderr, code := runXSWithInput(t, bin, env, home, "", "collect"); code != 0 {
		t.Fatalf("collect failed: code=%d out=%q err=%q", code, out, stderr)
	}

	// --folder with path of work finds work, work/a, work/a/b; elsewhere == 2.
	out, stderr, code := runXSWithInput(t, bin, env, base, "", "--folder", work, "subtok", "--json")
	if code != 0 {
		t.Fatalf("search --folder work path: code=%d out=%q err=%q", code, out, stderr)
	}
	var fr jsonFindResult
	if err := json.Unmarshal([]byte(out), &fr); err != nil {
		t.Fatalf("unmarshal find json: %v\n%s", err, out)
	}
	if fr.Total != 3 || fr.Elsewhere != 2 {
		t.Errorf("search --folder work path: Total=%d Elsewhere=%d, want 3 and 2", fr.Total, fr.Elsewhere)
	}

	// recent --folder with path of work finds the same 3 sessions.
	out, stderr, code = runXSWithInput(t, bin, env, base, "", "recent", "--folder", work, "--json")
	if code != 0 {
		t.Fatalf("recent --folder work path: code=%d out=%q err=%q", code, out, stderr)
	}
	var rr struct {
		Sessions []jsonSessionSummary `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(out), &rr); err != nil {
		t.Fatalf("unmarshal recent json: %v\n%s", err, out)
	}
	if len(rr.Sessions) != 3 {
		t.Errorf("recent --folder work path: len=%d, want 3", len(rr.Sessions))
	}

	// xs forget --folder with path of work names the same count (3 sessions).
	piped := exec.Command(bin, "forget", "--folder", work)
	piped.Env, piped.Dir, piped.Stdin = env, base, strings.NewReader("yes\n")
	if out, err := piped.CombinedOutput(); err == nil || !strings.Contains(string(out), "nothing was erased; a person has to run this in a terminal") {
		t.Fatalf("xs forget --folder (piped yes): err=%v output: %s", err, out)
	}
	fOut, fErr, _ := runXSWithInput(t, bin, env, base, "no\n", "forget", "--folder", work)
	if !strings.Contains(fOut, "This will erase 3 sessions ") {
		t.Errorf("forget --folder work prompt = %q (err=%q), want 3 sessions", fOut, fErr)
	}

	// Plain name --folder work finds only work (1 hit, elsewhere == 4).
	out, stderr, code = runXSWithInput(t, bin, env, base, "", "--folder", "work", "subtok", "--json")
	if code != 0 {
		t.Fatalf("search --folder work name: code=%d out=%q err=%q", code, out, stderr)
	}
	if err := json.Unmarshal([]byte(out), &fr); err != nil {
		t.Fatalf("unmarshal find json (name): %v", err)
	}
	if fr.Total != 1 || fr.Elsewhere != 4 || fr.Hits[0].Session.ID.Native != "s-work" {
		t.Errorf("search --folder work name: got Total=%d Elsewhere=%d hits=%+v, want 1/4/s-work", fr.Total, fr.Elsewhere, fr.Hits)
	}

	// Leave out work/a/b: neither in hits nor in counts.
	if out, stderr, code := runXSWithInput(t, bin, env, base, "", "leave-out", workAB); code != 0 {
		t.Fatalf("leave-out work/a/b failed: code=%d out=%q err=%q", code, out, stderr)
	}
	out, stderr, code = runXSWithInput(t, bin, env, base, "", "--folder", work, "subtok", "--json")
	if code != 0 {
		t.Fatalf("search --folder work path after leave-out work/a/b: code=%d out=%q err=%q", code, out, stderr)
	}
	if err := json.Unmarshal([]byte(out), &fr); err != nil {
		t.Fatalf("unmarshal find json (after leave-out work/a/b): %v", err)
	}
	if fr.Total != 2 || fr.Elsewhere != 2 {
		t.Errorf("after leave-out work/a/b: Total=%d Elsewhere=%d, want 2 and 2", fr.Total, fr.Elsewhere)
	}
	if strings.Contains(out, "s-ab") {
		t.Errorf("after leave-out work/a/b: output leaked s-ab:\n%s", out)
	}

	// Leave out work/a: neither work/a nor work/a/b appears in hits or counts.
	if out, stderr, code := runXSWithInput(t, bin, env, base, "", "leave-out", workA); code != 0 {
		t.Fatalf("leave-out work/a failed: code=%d out=%q err=%q", code, out, stderr)
	}
	out, stderr, code = runXSWithInput(t, bin, env, base, "", "--folder", work, "subtok", "--json")
	if code != 0 {
		t.Fatalf("search --folder work path after leave-out: code=%d out=%q err=%q", code, out, stderr)
	}
	if err := json.Unmarshal([]byte(out), &fr); err != nil {
		t.Fatalf("unmarshal find json (after leave-out): %v", err)
	}
	if fr.Total != 1 || fr.Elsewhere != 2 {
		t.Errorf("after leave-out work/a: Total=%d Elsewhere=%d, want 1 and 2", fr.Total, fr.Elsewhere)
	}
	if strings.Contains(out, "s-a") {
		t.Errorf("after leave-out work/a: output leaked s-a:\n%s", out)
	}
}

func TestOutsideProjectAndTildeFolder(t *testing.T) {
	bin := buildXSBinary(t)
	home, settingsDir, _, env := newXSEnv(t)
	claudeDir := filepath.Join(t.TempDir(), "claude-projects")

	repo := filepath.Join(home, "repo")
	repoSub := filepath.Join(repo, "sub")
	plain := filepath.Join(home, "plain")
	plainSub := filepath.Join(plain, "sub")
	markedRoot := filepath.Join(home, "spaces")
	marked := filepath.Join(markedRoot, "desk")
	markedSub := filepath.Join(marked, "sub")
	leftOut := filepath.Join(home, "secret")

	for _, d := range []string{filepath.Join(repo, ".git"), repoSub, plainSub, markedSub, leftOut} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(marked, "PROJECT.md"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeClaudeTurn(t, claudeDir, "repo", "s-repo", repoSub, "2026-12-20T10:00:00Z", "projectbeacon repo")
	writeClaudeTurn(t, claudeDir, "plain", "s-plain", plain, "2026-12-20T10:01:00Z", "projectbeacon plain")
	writeClaudeTurn(t, claudeDir, "plainsub", "s-plainsub", plainSub, "2026-12-20T10:02:00Z", "projectbeacon plainsub")
	writeClaudeTurn(t, claudeDir, "marked", "s-marked", markedSub, "2026-12-20T10:03:00Z", "projectbeacon marked")
	writeClaudeTurn(t, claudeDir, "secret", "s-secret", leftOut, "2026-12-20T10:04:00Z", "secretvaultword projectbeacon secret")

	writeSettingsDoc(t, settingsDir, map[string]any{
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
		"folder_markers": []map[string]any{
			{"root": markedRoot, "marker": "PROJECT.md"},
		},
	})
	if out, stderr, code := runXSWithInput(t, bin, env, home, "", "collect"); code != 0 {
		t.Fatalf("collect failed: code=%d out=%q err=%q", code, out, stderr)
	}
	if out, stderr, code := runXSWithInput(t, bin, env, home, "", "leave-out", leftOut); code != 0 {
		t.Fatalf("leave-out failed: code=%d out=%q err=%q", code, out, stderr)
	}

	decodeFind := func(label, raw string) jsonFindResult {
		t.Helper()
		var fr jsonFindResult
		if err := json.Unmarshal([]byte(raw), &fr); err != nil {
			t.Fatalf("%s invalid find JSON: %v\n%s", label, err, raw)
		}
		return fr
	}
	decodeRecentIDs := func(label, raw string) []string {
		t.Helper()
		var rr struct {
			Sessions []jsonSessionSummary `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(raw), &rr); err != nil {
			t.Fatalf("%s invalid recent JSON: %v\n%s", label, err, raw)
		}
		ids := make([]string, len(rr.Sessions))
		for i, s := range rr.Sessions {
			ids[i] = s.ID.Native
		}
		return ids
	}

	// Done when #2: outside a project (home and plain), search and recent match -A.
	for _, tc := range []struct {
		name string
		dir  string
	}{
		{"home", home},
		{"plain", plain},
	} {
		t.Run("outside_"+tc.name, func(t *testing.T) {
			for _, sub := range [][]string{
				{"projectbeacon"},
				{"projectbeacon", "--json"},
				{"recent"},
				{"recent", "--json"},
			} {
				defOut, defErr, defCode := runXSWithInput(t, bin, env, tc.dir, "", sub...)
				allOut, allErr, allCode := runXSWithInput(t, bin, env, tc.dir, "", append(append([]string{}, sub...), "-A")...)
				if defCode != 0 || defCode != allCode || defOut != allOut || defErr != allErr {
					t.Errorf("%v mismatch:\ndef=(%d, %q, %q)\nall=(%d, %q, %q)", sub, defCode, defOut, defErr, allCode, allOut, allErr)
				}
				if strings.Contains(defOut, "other folders") || strings.Contains(defOut, "s-secret") {
					t.Errorf("%v leaked other-folders hint or left-out session:\n%s", sub, defOut)
				}
			}
			out, _, _ := runXSWithInput(t, bin, env, tc.dir, "", "projectbeacon", "--json")
			if fr := decodeFind(tc.name+" search", out); fr.Total != 4 || fr.Elsewhere != 0 {
				t.Errorf("%s search Total=%d Elsewhere=%d, want 4 and 0", tc.name, fr.Total, fr.Elsewhere)
			}
			rOut, _, _ := runXSWithInput(t, bin, env, tc.dir, "", "recent", "--json")
			if ids := decodeRecentIDs(tc.name+" recent", rOut); len(ids) != 4 {
				t.Errorf("%s recent ids=%v, want 4 sessions", tc.name, ids)
			}
		})
	}

	// Done when #2: inside a repository subfolder and inside a marked folder subfolder,
	// search and recent cover only that project and count the rest as elsewhere.
	for _, tc := range []struct {
		name   string
		dir    string
		wantID string
	}{
		{"repo_sub", repoSub, "s-repo"},
		{"marked_sub", markedSub, "s-marked"},
	} {
		t.Run("inside_"+tc.name, func(t *testing.T) {
			out, stderr, code := runXSWithInput(t, bin, env, tc.dir, "", "projectbeacon")
			if code != 0 || !strings.Contains(out, tc.wantID) || !strings.Contains(out, "xs: 3 more hits in other folders; add -A") {
				t.Errorf("search text = (%d, %q, %q), want %s and 3 more hits elsewhere", code, out, stderr, tc.wantID)
			}
			jOut, jErr, jCode := runXSWithInput(t, bin, env, tc.dir, "", "projectbeacon", "--json")
			if jCode != 0 {
				t.Fatalf("search json = (%d, %q, %q)", jCode, jOut, jErr)
			}
			fr := decodeFind(tc.name+" search", jOut)
			if fr.Total != 1 || fr.Elsewhere != 3 || len(fr.Hits) != 1 || fr.Hits[0].Session.ID.Native != tc.wantID {
				t.Errorf("search json = Total:%d Elsewhere:%d Hits:%+v, want 1/3/%s", fr.Total, fr.Elsewhere, fr.Hits, tc.wantID)
			}
			rOut, rErr, rCode := runXSWithInput(t, bin, env, tc.dir, "", "recent")
			if rCode != 0 || !strings.Contains(rOut, tc.wantID) || strings.Contains(rOut, "s-plain") || strings.Contains(rOut, "s-secret") {
				t.Errorf("recent text = (%d, %q, %q), want only %s", rCode, rOut, rErr, tc.wantID)
			}
			rjOut, rjErr, rjCode := runXSWithInput(t, bin, env, tc.dir, "", "recent", "--json")
			if rjCode != 0 {
				t.Fatalf("recent json = (%d, %q, %q)", rjCode, rjOut, rjErr)
			}
			if ids := decodeRecentIDs(tc.name+" recent", rjOut); len(ids) != 1 || ids[0] != tc.wantID {
				t.Errorf("recent json ids=%v, want [%s]", ids, tc.wantID)
			}
		})
	}

	// Done when #3: from plain, --folder . gives plain and plain/sub and no others.
	t.Run("dot_folder_in_plain", func(t *testing.T) {
		out, stderr, code := runXSWithInput(t, bin, env, plain, "", "--folder", ".", "projectbeacon")
		if code != 0 || !strings.Contains(out, "s-plain") || !strings.Contains(out, "s-plainsub") || strings.Contains(out, "s-repo") || strings.Contains(out, "s-marked") || strings.Contains(out, "s-secret") {
			t.Errorf("search --folder . = (%d, %q, %q)", code, out, stderr)
		}
		jOut, jErr, jCode := runXSWithInput(t, bin, env, plain, "", "--folder", ".", "projectbeacon", "--json")
		if jCode != 0 {
			t.Fatalf("search --folder . json = (%d, %q, %q)", jCode, jOut, jErr)
		}
		fr := decodeFind("dot search", jOut)
		if fr.Total != 2 || fr.Elsewhere != 2 {
			t.Errorf("search --folder . json Total=%d Elsewhere=%d, want 2 and 2", fr.Total, fr.Elsewhere)
		}
		rOut, rErr, rCode := runXSWithInput(t, bin, env, plain, "", "recent", "--folder", ".", "--json")
		if rCode != 0 {
			t.Fatalf("recent --folder . json = (%d, %q, %q)", rCode, rOut, rErr)
		}
		ids := decodeRecentIDs("dot recent", rOut)
		if len(ids) != 2 || !strings.Contains(rOut, "s-plain") || !strings.Contains(rOut, "s-plainsub") {
			t.Errorf("recent --folder . json ids=%v, want [s-plainsub, s-plain]", ids)
		}
	})

	// Done when #4: a word only in a left-out folder matches a nonexistent word
	// from both home and the left-out folder itself.
	for _, tc := range []struct {
		name string
		dir  string
	}{
		{"from_home", home},
		{"from_leftout", leftOut},
	} {
		t.Run("leftout_"+tc.name, func(t *testing.T) {
			for _, extra := range [][]string{nil, {"--json"}} {
				sOut, sErr, sCode := runXSWithInput(t, bin, env, tc.dir, "", append([]string{"secretvaultword"}, extra...)...)
				nOut, nErr, nCode := runXSWithInput(t, bin, env, tc.dir, "", append([]string{"nowheretokenxyz"}, extra...)...)
				cmpS, cmpN := sOut, nOut
				if len(extra) == 0 {
					cmpS = strings.Replace(sOut, "xs -A 'secr*'", "xs -A 'WORD*'", 1)
					cmpN = strings.Replace(nOut, "xs -A 'nowh*'", "xs -A 'WORD*'", 1)
				}
				if sCode != 1 || sCode != nCode || cmpS != cmpN || sErr != nErr {
					t.Errorf("%v mismatch:\nsecret=(%d, %q, %q)\nnowhere=(%d, %q, %q)", extra, sCode, sOut, sErr, nCode, nOut, nErr)
				}
				if strings.Contains(sOut+sErr, "s-secret") || strings.Contains(sOut+sErr, "secretvaultword") {
					t.Errorf("%v leaked left-out data: out=%q err=%q", extra, sOut, sErr)
				}
			}
			// Common word from left-out folder still matches -A without leaking s-secret.
			pOut, pErr, pCode := runXSWithInput(t, bin, env, tc.dir, "", "projectbeacon")
			aOut, aErr, aCode := runXSWithInput(t, bin, env, tc.dir, "", "projectbeacon", "-A")
			if pCode != 0 || pCode != aCode || pOut != aOut || pErr != aErr || strings.Contains(pOut, "s-secret") {
				t.Errorf("common word mismatch or leak: got=(%d, %q, %q) all=(%d, %q, %q)", pCode, pOut, pErr, aCode, aOut, aErr)
			}
		})
	}

	// Done when #5: from inside the repository, --folder=~/plain matches --folder <plain>
	// in search, recent, and show; --folder=~/plain with --room <plain> succeeds.
	t.Run("tilde_folder_from_repo", func(t *testing.T) {
		commands := [][]string{
			{"projectbeacon"},
			{"projectbeacon", "--json"},
			{"recent"},
			{"recent", "--json"},
			{"show", "claude:s-plain"},
			{"show", "claude:s-plain", "--json"},
		}
		for _, sub := range commands {
			fullOut, fullErr, fullCode := runXSWithInput(t, bin, env, repo, "", append(append([]string{}, sub...), "--folder", plain)...)
			eqOut, eqErr, eqCode := runXSWithInput(t, bin, env, repo, "", append(append([]string{}, sub...), "--folder=~/plain")...)
			sepOut, sepErr, sepCode := runXSWithInput(t, bin, env, repo, "", append(append([]string{}, sub...), "--folder", "~/plain")...)
			bothOut, bothErr, bothCode := runXSWithInput(t, bin, env, repo, "", append(append([]string{}, sub...), "--folder=~/plain", "--room", plain)...)
			if fullCode != 0 || eqCode != 0 || sepCode != 0 || bothCode != 0 {
				t.Errorf("%v codes: full=%d eq=%d sep=%d both=%d (errs: %q / %q / %q / %q)",
					sub, fullCode, eqCode, sepCode, bothCode, fullErr, eqErr, sepErr, bothErr)
			}
			if fullOut != eqOut || fullOut != sepOut || fullOut != bothOut || fullErr != eqErr || fullErr != sepErr || fullErr != bothErr {
				t.Errorf("%v outputs differ:\nfull=%q\neq=%q\nsep=%q\nboth=%q", sub, fullOut, eqOut, sepOut, bothOut)
			}
		}
		// --folder=~ equals --folder <home>.
		hFullOut, hFullErr, hFullCode := runXSWithInput(t, bin, env, repo, "", "--folder", home, "projectbeacon", "--json")
		hTildeOut, hTildeErr, hTildeCode := runXSWithInput(t, bin, env, repo, "", "--folder=~", "projectbeacon", "--json")
		if hFullCode != 0 || hTildeCode != 0 || hFullOut != hTildeOut || hFullErr != hTildeErr {
			t.Errorf("--folder=~ mismatch: full=(%d,%q,%q) tilde=(%d,%q,%q)", hFullCode, hFullOut, hFullErr, hTildeCode, hTildeOut, hTildeErr)
		}
	})
}
