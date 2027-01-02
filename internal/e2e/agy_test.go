package e2e

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "xs/internal/index"
	"xs/internal/testkit"
)

func TestAgySetupAndLeaveOut(t *testing.T) {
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
	agyRoot := filepath.Join(home, ".gemini", "antigravity-cli")
	plainDir := filepath.Join(home, "plain")
	secretDir := filepath.Join(home, "private")
	for _, d := range []string{agyRoot, plainDir, secretDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	writeTranscript := func(id, word string) {
		t.Helper()
		dir := filepath.Join(agyRoot, "brain", id, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"<USER_REQUEST>\n` + word + `\n</USER_REQUEST>"}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "transcript_full.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTranscript("agy-plain-1", "saffronlantern")
	writeTranscript("agy-secret-1", "obsidiancipher")

	fileURI := func(p string) string {
		return (&url.URL{Scheme: "file", Path: filepath.ToSlash(p)}).String()
	}
	uris := func(paths ...string) string {
		b, err := json.Marshal(paths)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
	dbDSN := (&url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath)}).String()
	db, err := sql.Open("sqlite", dbDSN)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES ('agy-plain-1', 'Plain agy', ?)`, uris(fileURI(plainDir))); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES ('agy-secret-1', 'Mixed agy', ?)`, uris(fileURI(plainDir), fileURI(secretDir))); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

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

	// No settings.json: defaults discover claude (missing, ok), agy, and grok (missing, ok).
	if out, errOut, code := runSetupInteractive(t, binPath, xsEnv, home, []string{"yes\n", "yes\n"}, "setup"); code != 0 {
		t.Fatalf("xs setup exit=%d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	} // The second yes let setup tell the AI about xs.
	if data, err := os.ReadFile(filepath.Join(home, ".gemini", "GEMINI.md")); err != nil || !strings.Contains(string(data), "run `xs -A WORDS`") {
		t.Fatalf("the AI's instructions file: %q, %v", data, err)
	}

	if out, errOut, code := runXS("", "saffronlantern", "-A"); code != 0 || !strings.Contains(out, "agy:agy-plain-1") {
		t.Fatalf("xs saffronlantern -A: exit=%d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if out, errOut, code := runXS("", "obsidiancipher", "-A"); code != 1 || strings.Contains(out, "agy:agy-secret-1") {
		t.Fatalf("xs obsidiancipher -A: exit=%d, want 1 without secret session\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	testkit.NoSecretIn(t, dataDir, "obsidiancipher")
}
