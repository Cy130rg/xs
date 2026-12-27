package raw

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/source/fake"
)

func TestRemoveGuardsAndMissing(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	id := core.SessionID{Source: "claude", Native: "s1"}

	if err := Remove(ctx, nil, dataDir, id); err == nil {
		t.Error("Remove with nil lock succeeded, want error")
	}
	if err := Remove(ctx, held, "", id); err == nil {
		t.Error("Remove with empty dataDir succeeded, want error")
	}
	if err := Remove(ctx, held, dataDir, core.SessionID{Source: "claude", Native: "../bad"}); err == nil {
		t.Error("Remove with invalid id succeeded, want error")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Remove(canceled, held, dataDir, id); !errors.Is(err, context.Canceled) {
		t.Errorf("Remove(canceled) = %v, want context.Canceled", err)
	}
	if err := Remove(ctx, held, dataDir, id); err != nil {
		t.Errorf("Remove(missing state) = %v, want nil", err)
	}
	if err := Remove(ctx, held, filepath.Join(dataDir, "nonexistent"), id); err != nil {
		t.Errorf("Remove(missing dataDir) = %v, want nil", err)
	}
}

func TestRemovePlainPackedPrevAndPruning(t *testing.T) {
	ctx := context.Background()
	ts := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)

	src := fake.New("claude", false)
	// Target session has main transcript, subagent, side file, and rewritten .prev-1.
	src.AddRaw("s1", ts, map[string][]byte{
		"proj/s1.jsonl":                        []byte("{\"text\":\"old\"}\n"),
		"proj/s1/subagents/agent-1.jsonl":      []byte("{\"text\":\"sub\"}\n"),
		"proj/s1/subagents/agent-1.meta.json":  []byte(`{"description":"sub"}`),
		"proj/s1/tool-results/result-1.txt":    []byte("tool out"),
		"solo/nested/extra/s1-extra.jsonl.zst": []byte("already-zst-name"),
	})
	items, err := src.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("src.List: %v len=%d", err, len(items))
	}
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy initial: %v", err)
	}
	// Trigger .prev-1 creation by rewriting main file.
	src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{
		"proj/s1.jsonl":                        []byte("{\"text\":\"new\"}\n"),
		"proj/s1/subagents/agent-1.jsonl":      []byte("{\"text\":\"sub\"}\n"),
		"proj/s1/subagents/agent-1.meta.json":  []byte(`{"description":"sub"}`),
		"proj/s1/tool-results/result-1.txt":    []byte("tool out"),
		"solo/nested/extra/s1-extra.jsonl.zst": []byte("already-zst-name"),
	})
	items, _ = src.List(ctx)
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy rewrite: %v", err)
	}
	// Keep a second session in the shared proj folder.
	src.AddRaw("s2", ts, map[string][]byte{
		"proj/s2.jsonl": []byte("{\"text\":\"keep\"}\n"),
	})
	items, _ = src.List(ctx)
	for _, it := range items {
		if it.ID.Native == "s2" {
			if _, err := Copy(ctx, held, dataDir, src, it, identityScrub); err != nil {
				t.Fatalf("Copy s2: %v", err)
			}
		}
	}

	s1 := core.SessionID{Source: "claude", Native: "s1"}
	s2 := core.SessionID{Source: "claude", Native: "s2"}

	// Also drop a .zst copy next to plain .jsonl to confirm both forms are deleted.
	zstExtra := filepath.Join(dataDir, "raw", "claude", "proj", "s1.jsonl.zst")
	if err := os.WriteFile(zstExtra, []byte("zst-extra"), 0o600); err != nil {
		t.Fatalf("write zst extra: %v", err)
	}
	// Delete one file already to confirm missing raw files aren't an error.
	if err := os.Remove(filepath.Join(dataDir, "raw", "claude", "proj", "s1", "tool-results", "result-1.txt")); err != nil {
		t.Fatalf("pre-remove side file: %v", err)
	}

	if err := Remove(ctx, held, dataDir, s1); err != nil {
		t.Fatalf("Remove(s1): %v", err)
	}

	for _, absent := range []string{
		filepath.Join(dataDir, "raw", "claude", "proj", "s1.jsonl"),
		filepath.Join(dataDir, "raw", "claude", "proj", "s1.jsonl.zst"),
		filepath.Join(dataDir, "raw", "claude", "proj", "s1.jsonl.prev-1"),
		filepath.Join(dataDir, "raw", "claude", "proj", "s1"),
		filepath.Join(dataDir, "raw", "claude", "solo"),
		filepath.Join(dataDir, "state", stateFileName(s1)),
	} {
		if _, err := os.Lstat(absent); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s removed, err=%v", absent, err)
		}
	}
	// raw/claude and shared proj/ (with s2) stay intact.
	if fi, err := os.Stat(filepath.Join(dataDir, "raw", "claude", "proj", "s2.jsonl")); err != nil || fi.IsDir() {
		t.Errorf("s2 raw file missing: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "state", stateFileName(s2))); err != nil {
		t.Errorf("s2 state missing: %v", err)
	}

	// Removing the last session leaves raw/SOURCE in place.
	if err := Remove(ctx, held, dataDir, s2); err != nil {
		t.Fatalf("Remove(s2): %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "raw", "claude", "proj")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty proj dir should be pruned, err=%v", err)
	}
	if fi, err := os.Stat(filepath.Join(dataDir, "raw", "claude")); err != nil || !fi.IsDir() {
		t.Errorf("raw/claude should remain, fi=%v err=%v", fi, err)
	}
}

func TestRemoveBadStateAndSymlinkSafety(t *testing.T) {
	ctx := context.Background()

	t.Run("corrupt_state_deletes_nothing", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		id := core.SessionID{Source: "claude", Native: "s1"}
		rawFile := filepath.Join(dataDir, "raw", "claude", "proj", "s1.jsonl")
		stateFile := filepath.Join(dataDir, "state", stateFileName(id))
		_ = os.MkdirAll(filepath.Dir(rawFile), 0o700)
		_ = os.MkdirAll(filepath.Dir(stateFile), 0o700)
		_ = os.WriteFile(rawFile, []byte("keep"), 0o600)
		_ = os.WriteFile(stateFile, []byte("{corrupt"), 0o600)

		if err := Remove(ctx, held, dataDir, id); err == nil {
			t.Fatal("Remove accepted corrupt state")
		}
		if _, err := os.Stat(rawFile); err != nil {
			t.Errorf("raw file deleted despite corrupt state: %v", err)
		}
		if _, err := os.Stat(stateFile); err != nil {
			t.Errorf("state file deleted despite error: %v", err)
		}
	})

	t.Run("traversal_and_symlink_refused", func(t *testing.T) {
		outside := t.TempDir()
		victim := filepath.Join(outside, "victim.txt")
		_ = os.WriteFile(victim, []byte("keep"), 0o600)

		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		id := core.SessionID{Source: "claude", Native: "s1"}

		// Mismatched ID in state.
		stateFile := filepath.Join(dataDir, "state", stateFileName(id))
		_ = os.MkdirAll(filepath.Dir(stateFile), 0o700)
		_ = os.WriteFile(stateFile, []byte(`{"id":{"source":"claude","native":"other"},"files":[]}`), 0o600)
		if err := Remove(ctx, held, dataDir, id); err == nil {
			t.Error("Remove accepted mismatched state id")
		}
		if _, err := os.Stat(stateFile); err != nil {
			t.Errorf("state file removed on id mismatch: %v", err)
		}

		// Path traversal in state.
		_ = os.WriteFile(stateFile, []byte(`{"id":{"source":"claude","native":"s1"},"files":[{"rel":"../victim.txt"}]}`), 0o600)
		if err := Remove(ctx, held, dataDir, id); err == nil {
			t.Error("Remove accepted traversal rel")
		}
		if _, err := os.Stat(victim); err != nil {
			t.Errorf("outside victim removed: %v", err)
		}

		// Symlink parent dir inside raw/claude pointing outside.
		_ = os.MkdirAll(filepath.Join(dataDir, "raw", "claude"), 0o700)
		_ = os.Symlink(outside, filepath.Join(dataDir, "raw", "claude", "escape"))
		if err := SaveState(ctx, held, dataDir, State{
			ID:    id,
			Files: []FileProgress{{Rel: "escape/victim.txt"}},
		}); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		if err := Remove(ctx, held, dataDir, id); err == nil {
			t.Error("Remove followed symlink parent dir")
		}
		if _, err := os.Stat(victim); err != nil {
			t.Errorf("victim deleted through symlink: %v", err)
		}
		if _, err := os.Stat(stateFile); err != nil {
			t.Errorf("state file removed despite symlink refusal: %v", err)
		}
	})
}
