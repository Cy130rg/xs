package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/search"
	"xs/internal/source/claude"
	"xs/internal/testkit"
)

func seedRebuildHome(t *testing.T, home string) (string, string) {
	t.Helper()
	dataDir := filepath.Join(home, ".local", "share", "xs")
	projRoot := filepath.Join(home, ".claude", "projects")
	workDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(projRoot, "-proj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":"cmd-r1","timestamp":"2026-04-01T10:00:00Z","cwd":"` + workDir + `","message":{"role":"user","content":"cmdrebuildtoken"}}` + "\n"
	if err := os.WriteFile(filepath.Join(projRoot, "-proj", "cmd-r1.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := lock.Take(context.Background(), dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()
	src := claude.New("claude", projRoot, false)
	items, err := src.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("src.List: %v len=%d", err, len(items))
	}
	if _, err := raw.Copy(context.Background(), held, dataDir, src, items[0], func(b []byte) ([]byte, error) { return b, nil }); err != nil {
		t.Fatal(err)
	}
	return dataDir, projRoot
}

func TestRebuildDoneAndSkipped(t *testing.T) {
	ctx := context.Background()
	t.Run("done", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir, _ := seedRebuildHome(t, home)
		var out, errBuf bytes.Buffer
		if code := Rebuild(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
			t.Fatalf("Rebuild() exit = %d, stderr = %q", code, errBuf.String())
		}
		if out.String() != "xs: the index is rebuilt\n" || errBuf.String() != "" {
			t.Errorf("stdout=%q stderr=%q", out.String(), errBuf.String())
		}
		db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if r, err := search.Find(ctx, db, dataDir, "cmdrebuildtoken", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil)); err != nil || len(r.Hits) != 1 {
			t.Fatalf("Find = %d hits, err=%v", len(r.Hits), err)
		}
	})

	t.Run("skipped", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir, projRoot := seedRebuildHome(t, home)
		badLine := `{"type":"user","sessionId":"cmd-bad","timestamp":"2026-04-01T11:00:00Z","cwd":"` + filepath.Join(home, "proj") + `","message":{"role":"user","content":"badword"}}` + "\n"
		if err := os.WriteFile(filepath.Join(projRoot, "-proj", "cmd-bad.jsonl"), []byte(badLine), 0o600); err != nil {
			t.Fatal(err)
		}
		held, err := lock.Take(ctx, dataDir, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		src := claude.New("claude", projRoot, false)
		items, err := src.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if _, err := raw.Copy(ctx, held, dataDir, src, it, func(b []byte) ([]byte, error) { return b, nil }); err != nil {
				t.Fatal(err)
			}
		}
		badID := core.SessionID{Source: "claude", Native: "cmd-bad"}
		if err := raw.Pack(ctx, held, dataDir, badID); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dataDir, "raw", "claude", "-proj", "cmd-bad.jsonl.zst"), []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = held.Release()

		var out, errBuf bytes.Buffer
		if code := Rebuild(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Rebuild(skipped) exit = %d, want %d", code, ExitFail)
		}
		if out.String() != "xs: the index is rebuilt\n" {
			t.Errorf("stdout = %q, want rebuilt line", out.String())
		}
		errText := strings.ToLower(errBuf.String())
		if !strings.Contains(errText, "1 unreadable item") {
			t.Errorf("stderr = %q, want unreadable item count", errBuf.String())
		}
		for _, forbidden := range []string{"-proj", ".zst", "left out", "forgotten"} {
			if strings.Contains(errText, forbidden) {
				t.Errorf("stderr leaked %q: %q", forbidden, errBuf.String())
			}
		}
	})
}

func TestRebuildArgsBusyAndFatal(t *testing.T) {
	ctx := context.Background()
	t.Run("args", func(t *testing.T) {
		testkit.Env(t)
		for _, tc := range []struct {
			args []string
			want int
		}{
			{[]string{"extra"}, ExitUsage},
			{[]string{"--json"}, ExitUsage},
			{[]string{"-h"}, ExitOK},
		} {
			var out, errBuf bytes.Buffer
			if got := Rebuild(ctx, IO{Out: &out, Err: &errBuf}, tc.args); got != tc.want {
				t.Errorf("Rebuild(%v) = %d, want %d", tc.args, got, tc.want)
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

		orig := rebuildLockWait
		rebuildLockWait = 50 * time.Millisecond
		t.Cleanup(func() { rebuildLockWait = orig })

		var out, errBuf bytes.Buffer
		if code := Rebuild(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Rebuild(busy) = %d, want %d", code, ExitFail)
		}
		if out.String() != "" || !strings.Contains(errBuf.String(), "busy") {
			t.Errorf("stdout=%q stderr=%q, want busy message", out.String(), errBuf.String())
		}
	})

	t.Run("fatal_unchanged", func(t *testing.T) {
		home := testkit.Env(t)
		dataDir := filepath.Join(home, ".local", "share", "xs")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dataDir, "forgotten.json"), []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		if code := Rebuild(ctx, IO{Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Fatalf("Rebuild(fatal) = %d, want %d", code, ExitFail)
		}
		if out.String() != "" || !strings.Contains(errBuf.String(), "old index unchanged") {
			t.Errorf("stdout=%q stderr=%q, want old index unchanged", out.String(), errBuf.String())
		}
	})
}
