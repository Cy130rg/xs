package leaveout

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"xs/internal/lock"
	"xs/internal/source"
	"xs/internal/testkit"
)

func takeTestLock(t *testing.T, dataDir string) *lock.Held {
	t.Helper()
	held, err := lock.Take(context.Background(), dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take(%s): %v", dataDir, err)
	}
	t.Cleanup(func() { _ = held.Release() })
	return held
}

func TestKeptAddListUndo(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()

	// Missing dataDir and missing file yield an empty list.
	got, err := List(ctx, dataDir)
	if err != nil {
		t.Fatalf("List(missing dir) error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("List(missing dir) = %v, want empty", got)
	}

	held := takeTestLock(t, dataDir)

	// Undo when no list file exists is safe and creates no list file.
	if err := Undo(ctx, held, dataDir, "/workspace/alpha"); err != nil {
		t.Fatalf("Undo(missing file) error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, listFileName)); !os.IsNotExist(err) {
		t.Fatalf("Undo(missing file) created %s (stat err = %v)", listFileName, err)
	}

	// Add cleans paths, sorts output, and is safe to call twice.
	for _, dir := range []string{
		"/workspace/zeta/",
		"/workspace/alpha/sub/..",
		"/workspace/alpha",
		"/workspace/alpha/",
		"/workspace/alpha-extra",
	} {
		if err := Add(ctx, held, dataDir, dir); err != nil {
			t.Fatalf("Add(%q) error = %v", dir, err)
		}
	}

	got, err = List(ctx, dataDir)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	want := []string{"/workspace/alpha", "/workspace/alpha-extra", "/workspace/zeta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %v, want %v", got, want)
	}

	// Verify private file and directory permissions.
	if fi, err := os.Stat(dataDir); err != nil {
		t.Fatalf("stat dataDir: %v", err)
	} else if fi.Mode().Perm() != 0o700 {
		t.Errorf("dataDir mode = %04o, want 0700", fi.Mode().Perm())
	}
	if fi, err := os.Stat(filepath.Join(dataDir, listFileName)); err != nil {
		t.Fatalf("stat %s: %v", listFileName, err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("%s mode = %04o, want 0600", listFileName, fi.Mode().Perm())
	}

	// Undo removes only the exact folder, never siblings, and leaves .xs-leave-out untouched.
	realDir := filepath.Join(home, "marked")
	marker := filepath.Join(realDir, MarkerName)
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", realDir, err)
	}
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	if err := Add(ctx, held, dataDir, realDir); err != nil {
		t.Fatalf("Add(realDir): %v", err)
	}
	if err := Undo(ctx, held, dataDir, realDir+"/"); err != nil {
		t.Fatalf("Undo(realDir): %v", err)
	}
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("Undo removed or damaged .xs-leave-out: %v", err)
	}

	if err := Undo(ctx, held, dataDir, "/workspace/alpha"); err != nil {
		t.Fatalf("Undo(alpha): %v", err)
	}
	// Second Undo is a no-op.
	if err := Undo(ctx, held, dataDir, "/workspace/alpha"); err != nil {
		t.Fatalf("second Undo(alpha): %v", err)
	}
	got, err = List(ctx, dataDir)
	if err != nil {
		t.Fatalf("List() after Undo error = %v", err)
	}
	want = []string{"/workspace/alpha-extra", "/workspace/zeta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List() after Undo = %v, want %v", got, want)
	}

	// Undo remaining entries produces a readable empty list.
	for _, dir := range want {
		if err := Undo(ctx, held, dataDir, dir); err != nil {
			t.Fatalf("Undo(%q): %v", dir, err)
		}
	}
	got, err = List(ctx, dataDir)
	if err != nil {
		t.Fatalf("List() after clearing error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("List() after clearing = %v, want empty", got)
	}
}

func TestKeptValidation(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, "data")
	held := takeTestLock(t, dataDir)
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()

	if err := Add(ctx, nil, dataDir, "/workspace/a"); err == nil {
		t.Error("Add(nil lock) = nil, want error")
	}
	if err := Undo(ctx, nil, dataDir, "/workspace/a"); err == nil {
		t.Error("Undo(nil lock) = nil, want error")
	}
	for _, bad := range []string{"", "relative/dir", "./here", "/bad\x00dir"} {
		if err := Add(ctx, held, dataDir, bad); err == nil {
			t.Errorf("Add(%q) = nil, want error", bad)
		}
		if err := Undo(ctx, held, dataDir, bad); err == nil {
			t.Errorf("Undo(%q) = nil, want error", bad)
		}
	}
	if err := Add(ctx, held, "", "/workspace/a"); err == nil {
		t.Error("Add(empty dataDir) = nil, want error")
	}
	if err := Undo(ctx, held, "", "/workspace/a"); err == nil {
		t.Error("Undo(empty dataDir) = nil, want error")
	}
	if _, err := List(ctx, ""); err == nil {
		t.Error("List(empty dataDir) = nil, want error")
	}
	if err := Add(canceled, held, dataDir, "/workspace/a"); err == nil {
		t.Error("Add(canceled) = nil, want error")
	}
	if err := Undo(canceled, held, dataDir, "/workspace/a"); err == nil {
		t.Error("Undo(canceled) = nil, want error")
	}
	if _, err := List(canceled, dataDir); err == nil {
		t.Error("List(canceled) = nil, want error")
	}
}

func TestKeptDamagedFileRefused(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		content string
		symlink string
	}{
		{name: "malformed json", content: "{not json"},
		{name: "empty file", content: ""},
		{name: "json null", content: "null\n"},
		{name: "json object", content: "{}\n"},
		{name: "null entry", content: `["/workspace/a", null]`},
		{name: "relative entry", content: `["workspace/a"]`},
		{name: "trailing data", content: `["/workspace/a"] "extra"`},
		{name: "symlink to valid file", symlink: "target.json"},
		{name: "dangling symlink", symlink: "missing.json"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			dataDir := filepath.Join(home, "data")
			held := takeTestLock(t, dataDir)
			listPath := filepath.Join(dataDir, listFileName)

			var beforeBytes []byte
			var beforeLink string
			if tc.symlink != "" {
				target := filepath.Join(dataDir, tc.symlink)
				if tc.symlink == "target.json" {
					if err := os.WriteFile(target, []byte(`["/workspace/a"]`), 0o600); err != nil {
						t.Fatalf("write target: %v", err)
					}
				}
				if err := os.Symlink(target, listPath); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				beforeLink = target
			} else {
				beforeBytes = []byte(tc.content)
				if err := os.WriteFile(listPath, beforeBytes, 0o600); err != nil {
					t.Fatalf("write damaged file: %v", err)
				}
			}

			if got, err := List(ctx, dataDir); err == nil {
				t.Errorf("List() = %v, nil; want error", got)
			}
			if err := Add(ctx, held, dataDir, "/workspace/b"); err == nil {
				t.Error("Add() = nil; want error")
			}
			if err := Undo(ctx, held, dataDir, "/workspace/a"); err == nil {
				t.Error("Undo() = nil; want error")
			}
			if left, err := Judge(ctx, dataDir, []string{"/workspace/c"}, source.Placed, Markers(nil)); !left || err == nil {
				t.Errorf("Judge() = (%v, %v), want (true, non-nil err)", left, err)
			}
			if left, err := Judge(ctx, dataDir, nil, source.Unplaced, Markers(nil)); !left || err == nil {
				t.Errorf("Judge(unplaced) = (%v, %v), want (true, non-nil err)", left, err)
			}

			// Damaged file must remain untouched.
			if tc.symlink != "" {
				fi, err := os.Lstat(listPath)
				if err != nil || fi.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("symlink was altered: err=%v mode=%v", err, fi.Mode())
				}
				afterLink, err := os.Readlink(listPath)
				if err != nil || afterLink != beforeLink {
					t.Fatalf("symlink target = %q (err=%v), want %q", afterLink, err, beforeLink)
				}
			} else {
				afterBytes, err := os.ReadFile(listPath)
				if err != nil {
					t.Fatalf("read damaged file after calls: %v", err)
				}
				if !bytes.Equal(beforeBytes, afterBytes) {
					t.Fatalf("damaged file changed:\nbefore: %q\nafter:  %q", beforeBytes, afterBytes)
				}
			}
		})
	}
}

func TestAddCreatesDataDirWhenMissing(t *testing.T) {
	home := testkit.Env(t)
	lockDir := filepath.Join(home, "locks")
	dataDir := filepath.Join(home, "nested", "data")
	held := takeTestLock(t, lockDir)

	if err := Add(context.Background(), held, dataDir, "/workspace/only"); err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	got, err := List(context.Background(), dataDir)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if !slices.Equal(got, []string{"/workspace/only"}) {
		t.Fatalf("List() = %v, want [/workspace/only]", got)
	}
}
