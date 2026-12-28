package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/testkit"
)

type jsonRecentResult struct {
	Notice   string               `json:"notice"`
	Sessions []jsonSessionSummary `json:"sessions"`
}

func buildXS(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "xs")
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/xs")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/xs failed: %v\n%s", err, out)
	}
	return binPath
}

func runXSIn(t *testing.T, binPath, home string, env []string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Env = env
	cmd.Dir = home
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

func writeClaudeSession(t *testing.T, claudeDir, proj, native, cwd, text string) {
	t.Helper()
	dir := filepath.Join(claudeDir, proj)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := map[string]any{
		"type":      "user",
		"sessionId": native,
		"timestamp": "2026-02-02T10:00:00Z",
		"cwd":       cwd,
		"message":   map[string]any{"role": "user", "content": text},
	}
	b, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, native+".jsonl"), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hasRawEntry(t *testing.T, dataDir, needle string) bool {
	t.Helper()
	rawRoot := filepath.Join(dataDir, "raw")
	found := false
	err := filepath.WalkDir(rawRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if strings.Contains(path, needle) {
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", rawRoot, err)
	}
	return found
}

func TestLeaveOutMarkers(t *testing.T) {
	binPath := buildXS(t)

	cases := []struct {
		name       string
		marker     string
		setMarkers bool
		markers    []string
	}{
		{name: "extra_noscan", marker: ".noscan", setMarkers: true, markers: []string{".noscan"}},
		{name: "extra_private", marker: ".private", setMarkers: true, markers: []string{".private"}},
		{name: "builtin_with_extra_setting", marker: ".xs-leave-out", setMarkers: true, markers: []string{".noscan"}},
		{name: "builtin_with_empty_setting", marker: ".xs-leave-out", setMarkers: true, markers: []string{}},
		{name: "builtin_without_key", marker: ".xs-leave-out", setMarkers: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			configHome := filepath.Join(home, ".config")
			dataHome := filepath.Join(home, ".local", "share")
			settingsDir := filepath.Join(configHome, "xs")
			dataDir := filepath.Join(dataHome, "xs")
			if err := os.MkdirAll(settingsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			xsEnv := []string{
				"HOME=" + home,
				"XDG_CONFIG_HOME=" + configHome,
				"XDG_DATA_HOME=" + dataHome,
				"PATH=",
			}
			runXS := func(args ...string) (string, string, int) {
				return runXSIn(t, binPath, home, xsEnv, args...)
			}

			root := testkit.TempDir(t)
			premarked := filepath.Join(root, "premarked")
			cobalt := filepath.Join(root, "cobalt")
			other := filepath.Join(root, "other")
			for _, d := range []string{premarked, cobalt, other} {
				if err := os.MkdirAll(filepath.Join(d, ".git"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(premarked, tc.marker), nil, 0o600); err != nil {
				t.Fatal(err)
			}

			claudeDir := filepath.Join(t.TempDir(), "projects")
			writeClaudeSession(t, claudeDir, "-pre", "sess-pre", premarked, "premarkedsecret sharedbeacon")
			writeClaudeSession(t, claudeDir, "-cobalt", "sess-cobalt", cobalt, "cobaltunique sharedbeacon")
			writeClaudeSession(t, claudeDir, "-other", "sess-other", other, "otherunique sharedbeacon")

			writeSettings := func(include bool, markers []string) {
				t.Helper()
				doc := map[string]any{
					"sources": []map[string]any{
						{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
					},
				}
				if include {
					doc["leave_out_markers"] = markers
				}
				b, err := json.MarshalIndent(doc, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writeSettings(tc.setMarkers, tc.markers)

			// First collect: premarked must not be copied; cobalt must be visible everywhere.
			if out, stderr, code := runXS("collect"); code != 0 {
				t.Fatalf("initial collect failed: code=%d out=%q err=%q", code, out, stderr)
			}
			if hasRawEntry(t, dataDir, "sess-pre") {
				t.Fatalf("premarked session was copied to raw storage")
			}
			if out, _, code := runXS("premarkedsecret", "-A"); code != 1 || strings.Contains(out, "sess-pre") {
				t.Fatalf("premarked session visible in search: code=%d out=%q", code, out)
			}
			if out, stderr, code := runXS("cobaltunique", "-A"); code != 0 || !strings.Contains(out, "claude:sess-cobalt") {
				t.Fatalf("cobalt should be visible before marker: code=%d out=%q err=%q", code, out, stderr)
			}
			if out, stderr, code := runXS("sharedbeacon", "--room", other, "--json"); code != 0 {
				t.Fatalf("search --room other before marker failed: code=%d out=%q err=%q", code, out, stderr)
			} else {
				var fr jsonFindResult
				if err := json.Unmarshal([]byte(out), &fr); err != nil {
					t.Fatalf("unmarshal find json: %v\n%s", err, out)
				}
				if fr.Elsewhere != 1 {
					t.Fatalf("Elsewhere before marker = %d, want 1", fr.Elsewhere)
				}
			}
			if _, stderr, code := runXS("sharedbeacon", "--room", "coba"); code == 0 || !strings.Contains(stderr, cobalt) {
				t.Fatalf("expected room suggestion containing %q before marker: code=%d err=%q", cobalt, code, stderr)
			}

			assertCobaltHidden := func(phase string) {
				t.Helper()
				// 1. Search (text and --json).
				if out, _, code := runXS("cobaltunique", "-A"); code != 1 || strings.Contains(out, "sess-cobalt") {
					t.Errorf("%s: search text revealed cobalt: code=%d out=%q", phase, code, out)
				}
				if out, _, code := runXS("cobaltunique", "-A", "--json"); code != 1 || strings.Contains(out, "sess-cobalt") {
					t.Errorf("%s: search json revealed cobalt: code=%d out=%q", phase, code, out)
				}
				// 2. Recent (--json).
				if out, stderr, code := runXS("recent", "-A", "--json"); code != 0 {
					t.Errorf("%s: recent failed: code=%d out=%q err=%q", phase, code, out, stderr)
				} else {
					var rr jsonRecentResult
					if err := json.Unmarshal([]byte(out), &rr); err != nil {
						t.Errorf("%s: unmarshal recent json: %v\n%s", phase, err, out)
					}
					for _, s := range rr.Sessions {
						if s.ID.String() == "claude:sess-cobalt" {
							t.Errorf("%s: recent revealed cobalt: %+v", phase, rr.Sessions)
						}
					}
				}
				// 3. Show.
				if out, _, code := runXS("show", "claude:sess-cobalt"); code == 0 || strings.Contains(out, "cobaltunique") {
					t.Errorf("%s: show revealed cobalt: code=%d out=%q", phase, code, out)
				}
				// 4. Elsewhere count from other room.
				if out, stderr, code := runXS("sharedbeacon", "--room", other, "--json"); code != 0 {
					t.Errorf("%s: search --room other failed: code=%d out=%q err=%q", phase, code, out, stderr)
				} else {
					var fr jsonFindResult
					if err := json.Unmarshal([]byte(out), &fr); err != nil {
						t.Errorf("%s: unmarshal find json: %v\n%s", phase, err, out)
					}
					if fr.Elsewhere != 0 {
						t.Errorf("%s: Elsewhere = %d, want 0", phase, fr.Elsewhere)
					}
				}
				// 5. Partial room suggestion.
				if _, stderr, code := runXS("sharedbeacon", "--room", "coba"); code == 0 || strings.Contains(stderr, "cobalt") {
					t.Errorf("%s: room suggestion leaked cobalt: code=%d err=%q", phase, code, stderr)
				}
			}

			// Place marker in cobalt (no collect yet).
			cobaltMarker := filepath.Join(cobalt, tc.marker)
			if err := os.WriteFile(cobaltMarker, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			assertCobaltHidden("before collect")

			// After collect.
			if out, stderr, code := runXS("collect"); code != 0 {
				t.Fatalf("collect after marker failed: code=%d out=%q err=%q", code, out, stderr)
			}
			assertCobaltHidden("after collect")

			// After rebuild.
			if out, stderr, code := runXS("rebuild"); code != 0 {
				t.Fatalf("rebuild after marker failed: code=%d out=%q err=%q", code, out, stderr)
			}
			assertCobaltHidden("after rebuild")

			// After marker deletion (still kept out by left-out list).
			if err := os.Remove(cobaltMarker); err != nil {
				t.Fatal(err)
			}
			assertCobaltHidden("after marker deleted")

			// Removing the extra marker name from settings must not let cobalt back in.
			if tc.marker != ".xs-leave-out" {
				writeSettings(false, nil)
				assertCobaltHidden("after setting removed")
			}
		})
	}
}

func TestLeaveOutUndoMultipleMarkers(t *testing.T) {
	binPath := buildXS(t)
	home := testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	settingsDir := filepath.Join(configHome, "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=",
	}
	runXS := func(args ...string) (string, string, int) {
		return runXSIn(t, binPath, home, xsEnv, args...)
	}

	root := t.TempDir()
	proj := filepath.Join(root, "both")
	unmarked := filepath.Join(root, "unmarked")
	dirMarked := filepath.Join(root, "dirmarker")
	for _, d := range []string{proj, unmarked, dirMarked} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	claudeDir := filepath.Join(t.TempDir(), "projects")
	writeClaudeSession(t, claudeDir, "-both", "sess-both", proj, "bothmarkerword")

	b, err := json.MarshalIndent(map[string]any{
		"leave_out_markers": []string{".noscan"},
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	// Collect once while proj is clean.
	if out, stderr, code := runXS("collect"); code != 0 {
		t.Fatalf("collect failed: code=%d out=%q err=%q", code, out, stderr)
	}

	// Place .noscan and run xs leave-out: must not create .xs-leave-out.
	noscanPath := filepath.Join(proj, ".noscan")
	builtinPath := filepath.Join(proj, ".xs-leave-out")
	if err := os.WriteFile(noscanPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, stderr, code := runXS("leave-out", proj); code != 0 {
		t.Fatalf("leave-out proj failed: code=%d out=%q err=%q", code, out, stderr)
	}
	if _, err := os.Lstat(builtinPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected .xs-leave-out not to be created when .noscan exists, err=%v", err)
	}

	// Folder without any marker gets .xs-leave-out (and not .noscan).
	if out, stderr, code := runXS("leave-out", unmarked); code != 0 {
		t.Fatalf("leave-out unmarked failed: code=%d out=%q err=%q", code, out, stderr)
	}
	if _, err := os.Lstat(filepath.Join(unmarked, ".xs-leave-out")); err != nil {
		t.Fatalf("expected .xs-leave-out in unmarked folder: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(unmarked, ".noscan")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no .noscan in unmarked folder, err=%v", err)
	}

	// Now place .xs-leave-out too, and run --undo: both must be removed and folder let back in.
	if err := os.WriteFile(builtinPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, stderr, code := runXS("leave-out", "--undo", proj); code != 0 {
		t.Fatalf("leave-out --undo proj failed: code=%d out=%q err=%q", code, out, stderr)
	}
	for _, m := range []string{noscanPath, builtinPath} {
		if _, err := os.Lstat(m); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists after --undo: err=%v", m, err)
		}
	}
	if out, stderr, code := runXS("collect"); code != 0 {
		t.Fatalf("collect after undo failed: code=%d out=%q err=%q", code, out, stderr)
	}
	if out, stderr, code := runXS("bothmarkerword", "-A"); code != 0 || !strings.Contains(out, "claude:sess-both") {
		t.Fatalf("session not visible after --undo + collect: code=%d out=%q err=%q", code, out, stderr)
	}

	// A folder named like a marker is refused, leaving both directory and .xs-leave-out untouched.
	dirNoscan := filepath.Join(dirMarked, ".noscan")
	dirBuiltin := filepath.Join(dirMarked, ".xs-leave-out")
	if err := os.MkdirAll(dirNoscan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dirBuiltin, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, stderr, code := runXS("leave-out", "--undo", dirMarked); code == 0 {
		t.Fatalf("leave-out --undo with dir .noscan succeeded unexpectedly: out=%q err=%q", out, stderr)
	}
	if _, err := os.Lstat(dirNoscan); err != nil {
		t.Errorf("directory .noscan removed: %v", err)
	}
	if _, err := os.Lstat(dirBuiltin); err != nil {
		t.Errorf(".xs-leave-out removed despite refused .noscan directory: %v", err)
	}
}

func TestNoscanWithoutSettingAndOnLeftOutList(t *testing.T) {
	binPath := buildXS(t)
	home := testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	settingsDir := filepath.Join(configHome, "xs")
	dataDir := filepath.Join(dataHome, "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=",
	}
	runXS := func(args ...string) (string, string, int) {
		return runXSIn(t, binPath, home, xsEnv, args...)
	}

	root := t.TempDir()
	listed := filepath.Join(root, "listed")
	unlisted := filepath.Join(root, "unlisted")
	for _, d := range []string{listed, unlisted} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, ".noscan"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	claudeDir := filepath.Join(t.TempDir(), "projects")
	writeClaudeSession(t, claudeDir, "-listed", "sess-listed", listed, "listednoscanword")
	writeClaudeSession(t, claudeDir, "-unlisted", "sess-unlisted", unlisted, "unlistednoscanword")

	writeSettings := func(markers []string) {
		t.Helper()
		doc := map[string]any{
			"sources": []map[string]any{
				{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
			},
		}
		if markers != nil {
			doc["leave_out_markers"] = markers
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Put listed on left-out.json while .noscan is configured, so no .xs-leave-out file is placed.
	writeSettings([]string{".noscan"})
	if out, stderr, code := runXS("leave-out", listed); code != 0 {
		t.Fatalf("leave-out listed failed: code=%d out=%q err=%q", code, out, stderr)
	}
	if _, err := os.Lstat(filepath.Join(listed, ".xs-leave-out")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no .xs-leave-out in listed folder, err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(listed, ".noscan")); err != nil {
		t.Fatalf("expected .noscan to remain in listed folder: %v", err)
	}

	// Remove leave_out_markers from settings and collect.
	writeSettings(nil)
	if out, stderr, code := runXS("collect"); code != 0 {
		t.Fatalf("collect failed: code=%d out=%q err=%q", code, out, stderr)
	}

	// Unlisted folder with only .noscan IS collected and visible.
	if !hasRawEntry(t, dataDir, "sess-unlisted") {
		t.Fatalf("unlisted session with only .noscan was not collected")
	}
	if out, stderr, code := runXS("unlistednoscanword", "-A"); code != 0 || !strings.Contains(out, "claude:sess-unlisted") {
		t.Fatalf("unlisted session missing from search: code=%d out=%q err=%q", code, out, stderr)
	}
	if out, stderr, code := runXS("recent", "-A", "--json"); code != 0 {
		t.Fatalf("recent failed: code=%d out=%q err=%q", code, out, stderr)
	} else {
		var rr jsonRecentResult
		if err := json.Unmarshal([]byte(out), &rr); err != nil {
			t.Fatalf("unmarshal recent json: %v\n%s", err, out)
		}
		foundUnlisted := false
		for _, s := range rr.Sessions {
			if s.ID.String() == "claude:sess-unlisted" {
				foundUnlisted = true
			}
			if s.ID.String() == "claude:sess-listed" {
				t.Errorf("listed session appeared in recent: %+v", rr.Sessions)
			}
		}
		if !foundUnlisted {
			t.Errorf("unlisted session missing from recent: %+v", rr.Sessions)
		}
	}
	if out, stderr, code := runXS("show", "claude:sess-unlisted"); code != 0 || !strings.Contains(out, "unlistednoscanword") {
		t.Fatalf("unlisted session missing from show: code=%d out=%q err=%q", code, out, stderr)
	}

	// Listed folder with .noscan stays out.
	if hasRawEntry(t, dataDir, "sess-listed") {
		t.Fatalf("listed session with .noscan was copied to raw storage")
	}
	if out, _, code := runXS("listednoscanword", "-A"); code != 1 || strings.Contains(out, "sess-listed") {
		t.Fatalf("listed session visible in search: code=%d out=%q", code, out)
	}
	if out, _, code := runXS("show", "claude:sess-listed"); code == 0 || strings.Contains(out, "listednoscanword") {
		t.Fatalf("listed session visible in show: code=%d out=%q", code, out)
	}
}

func TestSetupPrintsMarkerName(t *testing.T) {
	binPath := buildXS(t)
	home := testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	settingsDir := filepath.Join(configHome, "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(t.TempDir(), "projects")
	proj := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	writeClaudeSession(t, claudeDir, "-proj", "sess-setup", proj, "hellosetup")

	b, err := json.MarshalIndent(map[string]any{
		"data_dir": filepath.Join(dataHome, "xs"),
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(binPath, "setup")
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=",
	}
	cmd.Dir = home
	cmd.Stdin = strings.NewReader("no\n")
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	_ = cmd.Run()

	if !strings.Contains(outBuf.String(), ".xs-leave-out") {
		t.Errorf("xs setup output missing .xs-leave-out:\n%s", outBuf.String())
	}
	if strings.Contains(outBuf.String(), ".noscan") {
		t.Errorf("xs setup output unexpectedly mentions .noscan:\n%s", outBuf.String())
	}
}
