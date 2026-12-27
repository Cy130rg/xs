package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/testkit"
)

func TestMovedFolders(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "xs")
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/xs")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/xs failed: %v\n%s", err, out)
	}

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
	runXS := func(args ...string) (stdout, stderr string, exitCode int) {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Env = xsEnv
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

	// Chain a -> b -> c where only c (and other) exist.
	root := t.TempDir()
	a := filepath.Join(root, "alpha")
	b := filepath.Join(root, "beta")
	c := filepath.Join(root, "gamma")
	other := filepath.Join(root, "delta")
	for _, d := range []string{filepath.Join(c, ".git"), filepath.Join(other, ".git")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	claudeDir := filepath.Join(t.TempDir(), "projects")
	writeSession := func(proj, native, cwd, text string) {
		t.Helper()
		dir := filepath.Join(claudeDir, proj)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := map[string]any{
			"type":      "user",
			"sessionId": native,
			"timestamp": "2026-02-01T10:00:00Z",
			"cwd":       cwd,
			"message":   map[string]any{"role": "user", "content": text},
		}
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, native+".jsonl"), append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSession("-alpha", "sess-a", filepath.Join(a, "sub"), "movealpha moveshared")
	writeSession("-gamma", "sess-c", c, "movecharlie moveshared")
	writeSession("-delta", "sess-other", other, "moveother moveshared")

	writeSettings := func(moved []map[string]string) {
		t.Helper()
		doc := map[string]any{
			"sources": []map[string]any{
				{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
			},
		}
		if moved != nil {
			doc["moved"] = moved
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Collect first without moved.
	writeSettings(nil)
	if out, stderr, code := runXS("collect"); code != 0 {
		t.Fatalf("initial collect failed: code=%d stdout=%q stderr=%q", code, out, stderr)
	}

	// Add moved chain a -> b -> c and run one collect.
	writeSettings([]map[string]string{
		{"old": a, "new": b},
		{"old": b, "new": c},
	})
	if out, stderr, code := runXS("collect"); code != 0 {
		t.Fatalf("collect with moved failed: code=%d stdout=%q stderr=%q", code, out, stderr)
	}

	verify := func(phase string) {
		t.Helper()
		for _, roomArg := range []string{c, "gamma"} {
			out, stderr, code := runXS("moveshared", "--room", roomArg)
			if code != 0 {
				t.Fatalf("%s: xs moveshared --room %q failed: code=%d out=%q err=%q", phase, roomArg, code, out, stderr)
			}
			if !strings.Contains(out, "claude:sess-a") || !strings.Contains(out, "claude:sess-c") || strings.Contains(out, "claude:sess-other") {
				t.Errorf("%s: xs moveshared --room %q unexpected output:\n%s", phase, roomArg, out)
			}
			out, stderr, code = runXS("recent", "--room", roomArg)
			if code != 0 {
				t.Fatalf("%s: xs recent --room %q failed: code=%d out=%q err=%q", phase, roomArg, code, out, stderr)
			}
			if !strings.Contains(out, "claude:sess-a") || !strings.Contains(out, "claude:sess-c") || strings.Contains(out, "claude:sess-other") {
				t.Errorf("%s: xs recent --room %q unexpected output:\n%s", phase, roomArg, out)
			}
		}

		// 1) xs leave-out on c hides sess-a, undo brings it back.
		if out, stderr, code := runXS("leave-out", c); code != 0 {
			t.Fatalf("%s: leave-out c failed: code=%d out=%q err=%q", phase, code, out, stderr)
		}
		if out, _, code := runXS("movealpha", "-A"); code != 1 || strings.Contains(out, "claude:sess-a") {
			t.Errorf("%s: after leave-out c, movealpha = (code=%d, out=%q), want hidden", phase, code, out)
		}
		if out, _, code := runXS("moveshared", "--room", c); code != 1 {
			t.Errorf("%s: after leave-out c, moveshared --room c = (code=%d, out=%q), want exit 1", phase, code, out)
		}
		if out, stderr, code := runXS("leave-out", "--undo", c); code != 0 {
			t.Fatalf("%s: leave-out --undo c failed: code=%d out=%q err=%q", phase, code, out, stderr)
		}
		if out, stderr, code := runXS("movealpha", "-A"); code != 0 || !strings.Contains(out, "claude:sess-a") {
			t.Errorf("%s: after undo c, movealpha = (code=%d, out=%q, err=%q), want claude:sess-a", phase, code, out, stderr)
		}

		// 2) .xs-leave-out in c hides sess-a, removing it brings it back.
		marker := filepath.Join(c, ".xs-leave-out")
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, _, code := runXS("movealpha", "-A"); code != 1 || strings.Contains(out, "claude:sess-a") {
			t.Errorf("%s: with c/.xs-leave-out, movealpha = (code=%d, out=%q), want hidden", phase, code, out)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		if out, stderr, code := runXS("movealpha", "-A"); code != 0 || !strings.Contains(out, "claude:sess-a") {
			t.Errorf("%s: after removing c/.xs-leave-out, movealpha = (code=%d, out=%q, err=%q), want claude:sess-a", phase, code, out, stderr)
		}

		// 3) xs leave-out on b hides sess-a (but not sess-c), undo brings it back.
		if out, stderr, code := runXS("leave-out", b); code != 0 {
			t.Fatalf("%s: leave-out b failed: code=%d out=%q err=%q", phase, code, out, stderr)
		}
		if out, _, code := runXS("movealpha", "-A"); code != 1 || strings.Contains(out, "claude:sess-a") {
			t.Errorf("%s: after leave-out b, movealpha = (code=%d, out=%q), want hidden", phase, code, out)
		}
		if out, stderr, code := runXS("movecharlie", "-A"); code != 0 || !strings.Contains(out, "claude:sess-c") {
			t.Errorf("%s: after leave-out b, movecharlie = (code=%d, out=%q, err=%q), want claude:sess-c", phase, code, out, stderr)
		}
		if out, stderr, code := runXS("leave-out", "--undo", b); code != 0 {
			t.Fatalf("%s: leave-out --undo b failed: code=%d out=%q err=%q", phase, code, out, stderr)
		}
		if out, stderr, code := runXS("movealpha", "-A"); code != 0 || !strings.Contains(out, "claude:sess-a") {
			t.Errorf("%s: after undo b, movealpha = (code=%d, out=%q, err=%q), want claude:sess-a", phase, code, out, stderr)
		}
	}

	verify("after collect")

	if out, stderr, code := runXS("rebuild"); code != 0 {
		t.Fatalf("rebuild failed: code=%d out=%q err=%q", code, out, stderr)
	}
	verify("after rebuild")

	// xs forget --folder c erases sess-a (and sess-c), leaves sess-other.
	if out, stderr, code := runXS("forget", "--folder", c, "--yes"); code != 0 {
		t.Fatalf("forget --folder c failed: code=%d out=%q err=%q", code, out, stderr)
	}
	for _, phase := range []string{"after forget", "after collect", "after rebuild"} {
		if phase == "after collect" {
			if out, stderr, code := runXS("collect"); code != 0 {
				t.Fatalf("collect %s failed: code=%d out=%q err=%q", phase, code, out, stderr)
			}
		} else if phase == "after rebuild" {
			if out, stderr, code := runXS("rebuild"); code != 0 {
				t.Fatalf("rebuild %s failed: code=%d out=%q err=%q", phase, code, out, stderr)
			}
		}
		if out, _, code := runXS("movealpha", "-A"); code != 1 {
			t.Errorf("%s: movealpha = (code=%d, out=%q), want exit 1", phase, code, out)
		}
		if out, _, code := runXS("movecharlie", "-A"); code != 1 {
			t.Errorf("%s: movecharlie = (code=%d, out=%q), want exit 1", phase, code, out)
		}
		if out, stderr, code := runXS("moveother", "-A"); code != 0 || !strings.Contains(out, "claude:sess-other") {
			t.Errorf("%s: moveother = (code=%d, out=%q, err=%q), want claude:sess-other", phase, code, out, stderr)
		}
	}
}
