package e2e

import (
	"bytes"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/testkit"
)

func TestGrokSetupAndLeaveOut(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "xs")
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/xs")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/xs failed: %v\n%s", err, out)
	}

	fakeBinDir := t.TempDir()
	fakeSystemctl := filepath.Join(fakeBinDir, "systemctl")
	if err := os.WriteFile(fakeSystemctl, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatalf("write fake systemctl: %v", err)
	}

	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	grokRoot := filepath.Join(home, ".grok", "sessions")
	plainDir := filepath.Join(home, "plain")
	secretDir := filepath.Join(home, "private")
	for _, d := range []string{plainDir, secretDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	writeGrok := func(cwd, id, word string) {
		t.Helper()
		dir := filepath.Join(grokRoot, url.PathEscape(cwd), id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		history := `{"type":"user","content":[{"type":"text","text":"<user_query>\n` + word + `\n</user_query>"}],"prompt_index":0}` + "\n"
		summary := `{"info":{"id":"` + id + `","cwd":"` + cwd + `"},"generated_title":"Grok test","created_at":"2026-03-07T16:13:20Z","updated_at":"2026-03-07T16:14:00Z"}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "chat_history.jsonl"), []byte(history), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "summary.json"), []byte(summary), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeGrok(plainDir, "grok-plain-1", "amberkettle")
	writeGrok(secretDir, "grok-secret-1", "crimsonvault")

	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"PATH=" + fakeBinDir,
	}
	runXS := func(stdin string, args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Env = xsEnv
		cmd.Dir = home
		if stdin != "" {
			cmd.Stdin = testkit.Terminal(t, stdin)
		}
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		code := 0
		if err != nil {
			exitErr, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatalf("run xs %v: %v", args, err)
			}
			code = exitErr.ExitCode()
		}
		return outBuf.String(), errBuf.String(), code
	}

	// No settings.json: defaults discover both claude (missing, ok) and grok.
	if out, errOut, code := runSetupInteractive(t, binPath, xsEnv, home, []string{"yes\n", "yes\n"}, "setup"); code != 0 {
		t.Fatalf("xs setup exit=%d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	} // The second yes let setup tell the AI about xs.
	if data, err := os.ReadFile(filepath.Join(home, ".grok", "AGENTS.md")); err != nil || !strings.Contains(string(data), "run `xs -A WORDS`") {
		t.Fatalf("the AI's instructions file: %q, %v", data, err)
	}

	if out, errOut, code := runXS("", "amberkettle", "-A"); code != 0 || !strings.Contains(out, "grok:grok-plain-1") {
		t.Fatalf("xs amberkettle -A: exit=%d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if out, errOut, code := runXS("", "crimsonvault", "-A"); code != 1 || strings.Contains(out, "grok:grok-secret-1") {
		t.Fatalf("xs crimsonvault -A: exit=%d, want 1 without secret session\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	testkit.NoSecretIn(t, dataDir, "crimsonvault")
}
