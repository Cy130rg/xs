package lock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLockHelperProcess(t *testing.T) {
	if os.Getenv("XS_LOCK_HELPER") != "1" {
		return
	}
	dir := os.Getenv("XS_LOCK_DIR")
	held, err := Take(context.Background(), dir, time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper take failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("LOCKED")
	_, _ = io.ReadAll(os.Stdin)
	_ = held.Release()
	os.Exit(0)
}

func startLockHolder(t *testing.T, dir string) (*exec.Cmd, io.WriteCloser) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(), "XS_LOCK_HELPER=1", "XS_LOCK_DIR="+dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LOCKED" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("helper failed to acquire lock: line=%q err=%v", line, err)
	}
	return cmd, stdin
}

func TestSecondProcessGetsErrBusy(t *testing.T) {
	dir := t.TempDir()
	cmd, stdin := startLockHolder(t, dir)
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	start := time.Now()
	_, err := Take(context.Background(), dir, 150*time.Millisecond)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Take() error = %v, want ErrBusy", err)
	}
	if elapsed < 120*time.Millisecond {
		t.Errorf("Take() returned too early: %v", elapsed)
	}
}

func TestKilledHolderFreesLock(t *testing.T) {
	dir := t.TempDir()
	cmd, stdin := startLockHolder(t, dir)
	_ = stdin
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	_ = cmd.Wait()

	held, err := Take(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatalf("Take() after holder killed: %v", err)
	}
	if err := held.Release(); err != nil {
		t.Fatalf("Release(): %v", err)
	}
}

func TestFunctionWithHeldLockDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	held, err := Take(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatalf("Take(): %v", err)
	}
	ran := false
	inner := func(h *Held) {
		if h == nil || h.Path() == "" {
			t.Fatal("expected non-nil Held lock")
		}
		ran = true
	}
	inner(held)
	if !ran {
		t.Fatal("inner function did not run")
	}
	if err := held.Release(); err != nil {
		t.Fatalf("Release(): %v", err)
	}
	if err := held.Release(); err != nil {
		t.Fatalf("second Release(): %v", err)
	}
	held2, err := Take(context.Background(), dir, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Take() after Release: %v", err)
	}
	_ = held2.Release()
}

func TestTakeCanceledContext(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := Take(ctx, dir, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Take(canceledCtx) error = %v, want context.Canceled", err)
	}
}
