package testkit

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTempDir(t *testing.T) {
	outer := t.TempDir()
	realDir := filepath.Join(outer, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", realDir, err)
	}
	linkDir := filepath.Join(outer, "lnk")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink %s -> %s: %v", linkDir, realDir, err)
	}
	t.Setenv("TMPDIR", linkDir)
	t.Setenv("GOTMPDIR", linkDir)

	t.Run("resolves_symlink_tmpdir", func(t *testing.T) {
		got := TempDir(t)
		want, err := filepath.EvalSymlinks(got)
		if err != nil {
			t.Fatalf("EvalSymlinks(%s): %v", got, err)
		}
		if got != want {
			t.Fatalf("TempDir() = %q, want resolved %q", got, want)
		}
		wantPrefix, err := filepath.EvalSymlinks(realDir)
		if err != nil {
			t.Fatalf("EvalSymlinks(%s): %v", realDir, err)
		}
		if !strings.HasPrefix(got, wantPrefix+string(filepath.Separator)) {
			t.Fatalf("TempDir() = %q, want prefix %q", got, wantPrefix+string(filepath.Separator))
		}
	})
}

func TestEnv(t *testing.T) {
	home := Env(t)
	if got := os.Getenv("HOME"); got != home {
		t.Fatalf("HOME = %q, want %q", got, home)
	}
	if got := os.Getenv("XDG_CONFIG_HOME"); got != filepath.Join(home, ".config") {
		t.Fatalf("XDG_CONFIG_HOME = %q", got)
	}
	if got := os.Getenv("XDG_DATA_HOME"); got != filepath.Join(home, ".local", "share") {
		t.Fatalf("XDG_DATA_HOME = %q", got)
	}
}

func TestClock(t *testing.T) {
	start := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	c := NewClock(start)
	if !c.Now().Equal(start) {
		t.Fatalf("Now() = %v, want %v", c.Now(), start)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Advance(time.Second)
			_ = c.Now()
		}()
	}
	wg.Wait()
	want := start.Add(10 * time.Second)
	if !c.Now().Equal(want) {
		t.Fatalf("Now() = %v, want %v", c.Now(), want)
	}
	later := start.Add(time.Hour)
	c.Set(later)
	if !c.Now().Equal(later) {
		t.Fatalf("Now() = %v, want %v", c.Now(), later)
	}
}

func TestTranscripts(t *testing.T) {
	root := Transcripts(t)
	alpha := filepath.Join(root, "-workspace-alpha", "sess-alpha-1.jsonl")
	sub := filepath.Join(root, "-workspace-alpha", "sess-alpha-1", "subagents", "agent-sub1.jsonl")
	beta := filepath.Join(root, "-workspace-beta", "sess-beta-1.jsonl")

	alphaBytes, err := os.ReadFile(alpha)
	if err != nil {
		t.Fatalf("read alpha: %v", err)
	}
	alphaText := string(alphaBytes)
	if !strings.Contains(alphaText, `"tool_result"`) {
		t.Errorf("expected tool_result in alpha transcript")
	}
	if strings.HasSuffix(alphaText, "\n") {
		t.Errorf("expected truncated trailing line without newline in alpha transcript")
	}

	if _, err := os.Stat(sub); err != nil {
		t.Fatalf("stat subagent: %v", err)
	}
	if _, err := os.Stat(beta); err != nil {
		t.Fatalf("stat beta: %v", err)
	}
}

func TestNoSecretIn(t *testing.T) {
	dir := t.TempDir()
	clean := filepath.Join(dir, "clean.txt")
	if err := os.WriteFile(clean, []byte("ordinary text"), 0o600); err != nil {
		t.Fatalf("write clean: %v", err)
	}
	NoSecretIn(t, dir, "EXAMPLE-SECRET-TOKEN")

	dirty := filepath.Join(dir, "sub", "dirty.bin")
	if err := os.MkdirAll(filepath.Dir(dirty), 0o700); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := os.WriteFile(dirty, []byte{0x00, 'a', 'b', 'S', 'E', 'C', 'R', 'E', 'T', 0xff}, 0o600); err != nil {
		t.Fatalf("write dirty: %v", err)
	}
	if err := CheckNoSecretIn(dir, "SECRET"); err == nil {
		t.Fatal("expected CheckNoSecretIn to fail when secret bytes exist")
	}
}
