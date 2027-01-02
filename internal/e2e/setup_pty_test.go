package e2e

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"xs/internal/testkit"
)

type lockedBuf struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	updated chan struct{}
}

func newLockedBuf() *lockedBuf {
	return &lockedBuf{updated: make(chan struct{}, 1)}
}

func (b *lockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.buf.Write(p)
	b.mu.Unlock()
	select {
	case b.updated <- struct{}{}:
	default:
	}
	return n, err
}

func (b *lockedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuf) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func waitForPrompt(t *testing.T, buf *lockedBuf, readDone <-chan struct{}, start int, want string, timeout time.Duration) int {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		s := buf.String()
		if start <= len(s) {
			if idx := strings.Index(s[start:], want); idx >= 0 {
				return start + idx + len(want)
			}
		}
		select {
		case <-buf.updated:
		case <-readDone:
			s = buf.String()
			if start <= len(s) {
				if idx := strings.Index(s[start:], want); idx >= 0 {
					return start + idx + len(want)
				}
			}
			t.Fatalf("process output ended before %q appeared:\n%s", want, s)
		case <-timer.C:
			t.Fatalf("timed out waiting for %q in output:\n%s", want, buf.String())
		}
	}
}

func sendAnswerAfterPrompt(t *testing.T, keys *os.File, buf *lockedBuf, readDone <-chan struct{}, pos int, ans string, timeout time.Duration) {
	t.Helper()
	waitTimer := time.NewTimer(600 * time.Millisecond)
	select {
	case <-waitTimer.C:
	case <-readDone:
		waitTimer.Stop()
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for buf.Len() <= pos {
		if _, err := keys.WriteString(ans); err != nil {
			return
		}
		retry := time.NewTimer(150 * time.Millisecond)
		select {
		case <-buf.updated:
			retry.Stop()
		case <-readDone:
			retry.Stop()
			return
		case <-retry.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for program to react to %q:\n%s", ans, buf.String())
		}
	}
}

// runSetupInteractive runs xs setup with a real terminal for stdin and types
// each answer only after its "[Y/n] " prompt appears and the input wait passes.
func runSetupInteractive(t *testing.T, binPath string, env []string, dir string, answers []string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	keys, term := testkit.OpenTerminal(t)
	cmd := exec.Command(binPath, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdin = term
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %v: %v", args, err)
	}
	_ = term.Close()

	outBuf := newLockedBuf()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := outPipe.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
			}
			if rerr != nil {
				return
			}
		}
	}()

	lastPos := 0
	for _, ans := range answers {
		pos := waitForPrompt(t, outBuf, readDone, lastPos, "[Y/n] ", 15*time.Second)
		lastPos = pos
		sendAnswerAfterPrompt(t, keys, outBuf, readDone, pos, ans, 15*time.Second)
	}

	<-readDone
	err = cmd.Wait()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("wait %v: %v", args, err)
		}
		exitCode = exitErr.ExitCode()
	}
	return outBuf.String(), errBuf.String(), exitCode
}

func TestSetupIgnoresEarlyEntersOnRealPTY(t *testing.T) {
	binPath := buildXS(t)
	fakeBinDir := t.TempDir()
	systemctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	quotedLog := "'" + strings.ReplaceAll(systemctlLog, "'", `'\''`) + "'"
	for _, name := range []string{"systemctl", "launchctl"} {
		script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quotedLog + "\nexit 0\n"
		if err := os.WriteFile(filepath.Join(fakeBinDir, name), []byte(script), 0o700); err != nil {
			t.Fatalf("write fake %s: %v", name, err)
		}
	}

	home := testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	dataDir := filepath.Join(dataHome, "xs")
	proj := filepath.Join(home, ".claude", "projects", "-workspace-alpha")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionLine := `{"type":"user","sessionId":"s1","timestamp":"2026-01-10T09:00:00Z","cwd":"/workspace/alpha","message":{"role":"user","content":"earlyenterword"}}` + "\n"
	if err := os.WriteFile(filepath.Join(proj, "s1.jsonl"), []byte(sessionLine), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeMD := filepath.Join(home, ".claude", "CLAUDE.md")
	const origRules = "My rules.\n"
	if err := os.WriteFile(claudeMD, []byte(origRules), 0o600); err != nil {
		t.Fatal(err)
	}

	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=" + fakeBinDir,
	}

	keys, term := testkit.OpenTerminal(t)
	// First Enter is typed before xs setup starts.
	if _, err := keys.WriteString("\n"); err != nil {
		t.Fatalf("write first enter: %v", err)
	}

	cmd := exec.Command(binPath, "setup")
	cmd.Env = xsEnv
	cmd.Dir = home
	cmd.Stdin = term
	cmd.Stdout = term
	cmd.Stderr = term
	if err := cmd.Start(); err != nil {
		t.Fatalf("start xs setup: %v", err)
	}
	_ = term.Close()

	outBuf := newLockedBuf()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		tmp := make([]byte, 4096)
		for {
			n, err := keys.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	// Wait until Continue? [Y/n] is on screen, then send a second Enter 0.2s later.
	waitForPrompt(t, outBuf, readDone, 0, "Continue? [Y/n] ", 15*time.Second)
	time.Sleep(200 * time.Millisecond)
	if _, err := keys.WriteString("\n"); err != nil {
		t.Fatalf("write second enter: %v", err)
	}

	// Two seconds later the program must still be waiting with nothing written.
	select {
	case err := <-waitDone:
		<-readDone
		t.Fatalf("xs setup exited early (err=%v):\n%s", err, outBuf.String())
	case <-time.After(2 * time.Second):
	}

	if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("data folder exists while still waiting: err=%v", err)
	}
	unitDir := filepath.Join(configHome, "systemd", "user")
	for _, unit := range []string{"xs-collect.service", "xs-collect.timer"} {
		if _, err := os.Lstat(filepath.Join(unitDir, unit)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("timer unit %s exists while still waiting: err=%v", unit, err)
		}
	}
	if logBytes, err := os.ReadFile(systemctlLog); err == nil && strings.Contains(string(logBytes), "enable") {
		t.Errorf("timer was enabled while still waiting: %q", string(logBytes))
	}
	if got, err := os.ReadFile(claudeMD); err != nil || string(got) != origRules {
		t.Errorf("CLAUDE.md changed while still waiting: %q, %v", got, err)
	}

	// Now one more Enter: the session is copied.
	pos := outBuf.Len()
	if _, err := keys.WriteString("\n"); err != nil {
		t.Fatalf("write third enter: %v", err)
	}
	addPos := waitForPrompt(t, outBuf, readDone, pos, "Add it? [Y/n] ", 15*time.Second)
	if !strings.Contains(outBuf.String(), "1 session is searchable now.") {
		t.Errorf("expected session summary after third Enter:\n%s", outBuf.String())
	}
	if _, err := os.Stat(filepath.Join(dataDir, "index.db")); err != nil {
		t.Errorf("index.db missing after third Enter: %v", err)
	}

	// Decline Add it? so xs setup exits cleanly.
	sendAnswerAfterPrompt(t, keys, outBuf, readDone, addPos, "n\n", 15*time.Second)
	if err := <-waitDone; err != nil {
		<-readDone
		t.Fatalf("xs setup failed: %v\n%s", err, outBuf.String())
	}
	<-readDone

	if got, err := os.ReadFile(claudeMD); err != nil || string(got) != origRules {
		t.Errorf("CLAUDE.md changed after declining Add it?: %q, %v", got, err)
	}

	search := exec.Command(binPath, "earlyenterword", "-A")
	search.Env = xsEnv
	search.Dir = home
	out, err := search.Output()
	if err != nil || !strings.Contains(string(out), "claude:s1") {
		t.Fatalf("xs earlyenterword -A failed: err=%v out=%q", err, out)
	}
}
