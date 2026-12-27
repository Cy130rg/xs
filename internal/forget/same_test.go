package forget

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/rooms"
)

func seedSameSession(t *testing.T, held *lock.Held, dataDir string, db *index.DB, id core.SessionID, cwd, text string) {
	t.Helper()
	ts := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	copyRaw(t, held, dataDir, id.Source, id.Native, ts, map[string][]byte{
		id.Native + ".jsonl": []byte(`{"text":"` + text + `"}` + "\n"),
	})
	if err := db.WriteSession(context.Background(), held, core.Session{
		ID:      id,
		Engine:  "claude",
		Room:    cwd,
		Cwd:     cwd,
		Cwds:    []string{cwd},
		Kind:    core.KindConversation,
		Started: ts,
		Ended:   ts.Add(time.Minute),
		Turns:   []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: text}},
	}); err != nil {
		t.Fatalf("WriteSession(%s): %v", id, err)
	}
}

func sameIndexedIDs(t *testing.T, db *index.DB) []string {
	t.Helper()
	rows, err := db.SQL().Query(`SELECT id FROM sessions ORDER BY id`)
	if err != nil {
		t.Fatalf("query sessions: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan session id: %v", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows err: %v", err)
	}
	return out
}

type fakeFileInfo struct {
	name string
	id   int
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o700 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return true }
func (f fakeFileInfo) Sys() any           { return f.id }

type fakeDisk struct {
	ignoresCase bool
	dirs        map[string]int
	lstatErr    map[string]error
}

func (d *fakeDisk) Lstat(path string) (os.FileInfo, error) {
	if err, ok := d.lstatErr[path]; ok {
		return nil, err
	}
	if id, ok := d.dirs[path]; ok {
		return fakeFileInfo{name: filepath.Base(path), id: id}, nil
	}
	return nil, os.ErrNotExist
}

func (d *fakeDisk) SameFile(a, b os.FileInfo) bool {
	fa, okA := a.(fakeFileInfo)
	fb, okB := b.(fakeFileInfo)
	return okA && okB && fa.id == fb.id
}

func (d *fakeDisk) IgnoresCase(string) (bool, error) {
	return d.ignoresCase, nil
}

func TestForgetFolderCaseInsensitive(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		name := "existing"
		if deleted {
			name = "deleted"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dataDir, held, db := openFixture(t)
			base := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(base); err == nil {
				base = resolved
			}
			upper := filepath.Join(base, "Private")
			upperSub := filepath.Join(upper, "sub")
			lower := filepath.Join(base, "private")
			sibling := filepath.Join(base, "Privateer")

			d := &fakeDisk{
				ignoresCase: true,
				dirs: map[string]int{
					"/":     1,
					base:    2,
					sibling: 5,
				},
			}
			if !deleted {
				d.dirs[upper] = 3
				d.dirs[lower] = 3
				d.dirs[upperSub] = 4
			}
			t.Cleanup(rooms.UseDisk(d))

			sUpper := core.SessionID{Source: "claude", Native: "s-upper"}
			sSub := core.SessionID{Source: "claude", Native: "s-sub"}
			sSib := core.SessionID{Source: "claude", Native: "s-sib"}
			seedSameSession(t, held, dataDir, db, sUpper, upper, "upper secret")
			seedSameSession(t, held, dataDir, db, sSub, upperSub, "sub secret")
			seedSameSession(t, held, dataDir, db, sSib, sibling, "sibling keep")

			n, err := Folder(ctx, held, dataDir, db, lower)
			if err != nil {
				t.Fatalf("Folder(lower): %v", err)
			}
			if n != 2 {
				t.Fatalf("erased %d sessions, want 2", n)
			}
			listed, err := List(ctx, dataDir)
			if err != nil || !slices.Equal(listed, []core.SessionID{sSub, sUpper}) {
				t.Fatalf("forgotten list = (%v, %v), want [%s %s]", listed, err, sSub, sUpper)
			}
			if got := sameIndexedIDs(t, db); !slices.Equal(got, []string{sSib.String()}) {
				t.Fatalf("remaining index = %v, want [%s]", got, sSib)
			}
		})
	}
}

func TestForgetFolderDiskErrorErasesNothing(t *testing.T) {
	ctx := context.Background()
	dataDir, held, db := openFixture(t)
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	upper := filepath.Join(base, "Private")
	lower := filepath.Join(base, "private")

	d := &fakeDisk{
		ignoresCase: true,
		dirs:        map[string]int{"/": 1, base: 2},
		lstatErr:    map[string]error{upper: os.ErrPermission},
	}
	t.Cleanup(rooms.UseDisk(d))

	sUpper := core.SessionID{Source: "claude", Native: "s-upper"}
	seedSameSession(t, held, dataDir, db, sUpper, upper, "keep me")

	n, err := Folder(ctx, held, dataDir, db, lower)
	if err == nil {
		t.Fatalf("Folder(lower) err = nil, want error")
	}
	if n != 0 {
		t.Fatalf("erased %d sessions on error, want 0", n)
	}
	if !strings.Contains(err.Error(), upper) || !strings.Contains(err.Error(), lower) {
		t.Fatalf("err = %q, want both %q and %q named", err.Error(), upper, lower)
	}
	if got := sameIndexedIDs(t, db); !slices.Equal(got, []string{sUpper.String()}) {
		t.Fatalf("index after error = %v, want [%s] untouched", got, sUpper)
	}
	if listed, err := List(ctx, dataDir); err != nil || len(listed) != 0 {
		t.Fatalf("forgotten list after error = (%v, %v), want empty", listed, err)
	}
}
