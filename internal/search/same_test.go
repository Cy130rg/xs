package search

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
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/rooms"
)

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

func TestSearchCaseInsensitiveFolders(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	upper := filepath.Join(base, "Private")
	lower := filepath.Join(base, "private")
	upperSub := filepath.Join(upper, "sub")
	other := filepath.Join(base, "Other")
	for _, dir := range []string{filepath.Join(upper, ".git"), filepath.Join(lower, ".git"), upperSub, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	d := &fakeDisk{
		ignoresCase: true,
		dirs: map[string]int{
			"/":      1,
			base:     2,
			upper:    3,
			lower:    3,
			upperSub: 4,
			other:    5,
		},
	}
	t.Cleanup(rooms.UseDisk(d))

	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	mk := func(id, room string, off int) core.Session {
		return core.Session{
			ID:      core.SessionID{Source: "claude", Native: id},
			Engine:  "claude",
			Room:    room,
			Cwd:     room,
			Cwds:    []string{room},
			Kind:    core.KindConversation,
			Started: t0.Add(time.Duration(off) * time.Minute),
			Ended:   t0.Add(time.Duration(off+1) * time.Minute),
			Turns:   []core.Turn{{Seq: 1, Time: t0.Add(time.Duration(off) * time.Minute), Role: core.RoleUser, Text: "casetok " + id}},
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("s-upper", upper, 1),
		mk("s-lower", lower, 2),
		mk("s-sub", upperSub, 3),
		mk("s-other", other, 4),
	})
	markers := leaveout.Markers(nil)

	// --folder private merges both spellings into one match (not ambiguous).
	fName, err := withSrc(Filter{Room: "private"}).WithRoom(ctx, db, dataDir, base, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(private): %v", err)
	}
	resName, err := Find(ctx, db, dataDir, "casetok", fName, 20, markers)
	if err != nil {
		t.Fatalf("Find(private): %v", err)
	}
	if got := findHitKeys(resName.Hits); !slices.Equal(got, []string{"claude:s-lower:1", "claude:s-upper:1"}) || resName.Total != 2 || resName.Elsewhere != 2 {
		t.Errorf("Find(private) hits=%v total=%d elsewhere=%d, want [s-lower s-upper] 2 2", got, resName.Total, resName.Elsewhere)
	}

	// Partial typo "priv" must NOT collapse the two spellings into a silent match.
	if _, err := withSrc(Filter{Room: "priv"}).WithRoom(ctx, db, dataDir, base, nil, markers); err == nil || !strings.Contains(err.Error(), "is not the name of one folder") {
		t.Errorf("WithRoom(priv) err = %v, want ambiguous suggestion error", err)
	}

	// --folder ~/private finds both spellings AND subfolder.
	fPath, err := withSrc(Filter{Room: lower}).WithRoom(ctx, db, dataDir, base, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(lower path): %v", err)
	}
	resPath, err := Find(ctx, db, dataDir, "casetok", fPath, 20, markers)
	if err != nil {
		t.Fatalf("Find(lower path): %v", err)
	}
	if got := findHitKeys(resPath.Hits); !slices.Equal(got, []string{"claude:s-sub:1", "claude:s-lower:1", "claude:s-upper:1"}) || resPath.Total != 3 || resPath.Elsewhere != 1 {
		t.Errorf("Find(lower path) hits=%v total=%d elsewhere=%d, want [s-sub s-lower s-upper] 3 1", got, resPath.Total, resPath.Elsewhere)
	}

	// Search inside ~/private finds both spellings (not subfolder).
	fHere, err := withSrc(Filter{}).WithRoom(ctx, db, dataDir, lower, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(cwd=lower): %v", err)
	}
	resHere, err := Find(ctx, db, dataDir, "casetok", fHere, 20, markers)
	if err != nil {
		t.Fatalf("Find(cwd=lower): %v", err)
	}
	if got := findHitKeys(resHere.Hits); !slices.Equal(got, []string{"claude:s-lower:1", "claude:s-upper:1"}) || resHere.Total != 2 || resHere.Elsewhere != 2 {
		t.Errorf("Find(cwd=lower) hits=%v total=%d elsewhere=%d, want [s-lower s-upper] 2 2", got, resHere.Total, resHere.Elsewhere)
	}

	// RoomBelow is preserved for both empty Room (cwd) and plain folder name.
	fHereBelow, err := withSrc(Filter{RoomBelow: true}).WithRoom(ctx, db, dataDir, lower, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(cwd=lower, below): %v", err)
	}
	if !fHereBelow.matchesRoom(upperSub) {
		t.Errorf("fHereBelow.matchesRoom(%q) = false, want true", upperSub)
	}
	resHereBelow, err := Find(ctx, db, dataDir, "casetok", fHereBelow, 20, markers)
	if err != nil {
		t.Fatalf("Find(cwd=lower, below): %v", err)
	}
	if got := findHitKeys(resHereBelow.Hits); !slices.Equal(got, []string{"claude:s-sub:1", "claude:s-lower:1", "claude:s-upper:1"}) || resHereBelow.Total != 3 || resHereBelow.Elsewhere != 1 {
		t.Errorf("Find(cwd=lower, below) hits=%v total=%d elsewhere=%d, want [s-sub s-lower s-upper] 3 1", got, resHereBelow.Total, resHereBelow.Elsewhere)
	}

	fNameBelow, err := withSrc(Filter{Room: "private", RoomBelow: true}).WithRoom(ctx, db, dataDir, base, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(private, below): %v", err)
	}
	if !fNameBelow.matchesRoom(upperSub) {
		t.Errorf("fNameBelow.matchesRoom(%q) = false, want true", upperSub)
	}
	resNameBelow, err := Find(ctx, db, dataDir, "casetok", fNameBelow, 20, markers)
	if err != nil {
		t.Fatalf("Find(private, below): %v", err)
	}
	if got := findHitKeys(resNameBelow.Hits); !slices.Equal(got, []string{"claude:s-sub:1", "claude:s-lower:1", "claude:s-upper:1"}) || resNameBelow.Total != 3 || resNameBelow.Elsewhere != 1 {
		t.Errorf("Find(private, below) hits=%v total=%d elsewhere=%d, want [s-sub s-lower s-upper] 3 1", got, resNameBelow.Total, resNameBelow.Elsewhere)
	}

	// Left-out check still hides both spellings when ~/Private is on left-out.json.
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	if err := leaveout.Add(ctx, held, dataDir, upper); err != nil {
		_ = held.Release()
		t.Fatalf("leaveout.Add: %v", err)
	}
	_ = held.Release()
	resLeft, err := Find(ctx, db, dataDir, "casetok", fPath, 20, markers)
	if err != nil {
		t.Fatalf("Find(lower path after leave-out): %v", err)
	}
	if resLeft.Total != 0 || resLeft.Elsewhere != 1 {
		t.Errorf("Find(lower path after leave-out) total=%d elsewhere=%d, want 0 1", resLeft.Total, resLeft.Elsewhere)
	}

	// Disk error counts as "not this folder" instead of failing WithRoom/Find.
	d.lstatErr = map[string]error{upper: os.ErrPermission}
	fErr, err := withSrc(Filter{Room: lower}).WithRoom(ctx, db, dataDir, base, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(lower) with permission error: %v", err)
	}
	if slices.Contains(fErr.rooms, upper) {
		t.Errorf("WithRoom(lower) with permission error included %q in %v", upper, fErr.rooms)
	}
}

func TestWithRoomBelowPreserved(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	private := filepath.Join(base, "Private")
	sub := filepath.Join(private, "sub")
	other := filepath.Join(base, "Other")
	for _, dir := range []string{filepath.Join(private, ".git"), sub, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	mk := func(id, room string, off int) core.Session {
		return core.Session{
			ID:      core.SessionID{Source: "claude", Native: id},
			Engine:  "claude",
			Room:    room,
			Cwd:     room,
			Cwds:    []string{room},
			Kind:    core.KindConversation,
			Started: t0.Add(time.Duration(off) * time.Minute),
			Ended:   t0.Add(time.Duration(off+1) * time.Minute),
			Turns:   []core.Turn{{Seq: 1, Time: t0.Add(time.Duration(off) * time.Minute), Role: core.RoleUser, Text: "belowtok " + id}},
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("s-priv", private, 1),
		mk("s-sub", sub, 2),
		mk("s-other", other, 3),
	})
	markers := leaveout.Markers(nil)

	cases := []struct {
		name string
		in   Filter
		cwd  string
	}{
		{name: "empty_room_cwd", in: Filter{RoomBelow: true}, cwd: private},
		{name: "plain_name", in: Filter{Room: "Private", RoomBelow: true}, cwd: base},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotFilter, err := withSrc(tc.in).WithRoom(ctx, db, dataDir, tc.cwd, nil, markers)
			if err != nil {
				t.Fatalf("WithRoom: %v", err)
			}
			if !gotFilter.matchesRoom(sub) {
				t.Errorf("matchesRoom(%q) = false, want true", sub)
			}
			if gotFilter.matchesRoom(other) {
				t.Errorf("matchesRoom(%q) = true, want false", other)
			}
			res, err := Find(ctx, db, dataDir, "belowtok", gotFilter, 20, markers)
			if err != nil {
				t.Fatalf("Find: %v", err)
			}
			if got := findHitKeys(res.Hits); !slices.Equal(got, []string{"claude:s-sub:1", "claude:s-priv:1"}) || res.Total != 2 || res.Elsewhere != 1 {
				t.Errorf("Find hits=%v total=%d elsewhere=%d, want [s-sub s-priv] 2 1", got, res.Total, res.Elsewhere)
			}
		})
	}
}
