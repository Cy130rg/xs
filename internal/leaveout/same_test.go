package leaveout

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"xs/internal/rooms"
	"xs/internal/source"
	"xs/internal/testkit"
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

func TestCaseInsensitiveLeaveOutAndReadmit(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	held := takeTestLock(t, dataDir)

	upper := filepath.Join(home, "Private")
	lower := filepath.Join(home, "private")
	lowerChild := filepath.Join(lower, "x")
	sibling := filepath.Join(home, "Privateer")
	// Real folders exist with NO marker file so only left-out.json keeps Private out.
	mustMkdir(t, upper)
	mustMkdir(t, sibling)

	d := &fakeDisk{
		ignoresCase: true,
		dirs: map[string]int{
			"/":     1,
			home:    2,
			upper:   3,
			lower:   3,
			sibling: 4,
		},
	}
	t.Cleanup(rooms.UseDisk(d))

	if err := Add(ctx, held, dataDir, upper); err != nil {
		t.Fatalf("Add(upper): %v", err)
	}
	// List keeps the spelling that was typed.
	list, err := List(ctx, dataDir)
	if err != nil || !slices.Equal(list, []string{upper}) {
		t.Fatalf("List = (%v, %v), want [%s]", list, err, upper)
	}
	// Session in ~/private/x is left out; ~/Privateer is allowed.
	if left, err := Judge(ctx, dataDir, []string{lowerChild}, source.Placed, Markers(nil)); !left || err != nil {
		t.Fatalf("Judge(lowerChild) = (%v, %v), want (true, nil)", left, err)
	}
	if left, err := Judge(ctx, dataDir, []string{sibling}, source.Placed, Markers(nil)); left || err != nil {
		t.Fatalf("Judge(sibling) = (%v, %v), want (false, nil)", left, err)
	}

	// Readmit with the other spelling removes ~/Private and lets it in again.
	var out bytes.Buffer
	if err := Readmit(ctx, held, dataDir, lower, Markers(nil), &out); err != nil {
		t.Fatalf("Readmit(lower): %v", err)
	}
	if list, err := List(ctx, dataDir); err != nil || len(list) != 0 {
		t.Fatalf("List after Readmit(lower) = (%v, %v), want empty", list, err)
	}
	if left, err := Judge(ctx, dataDir, []string{lowerChild}, source.Placed, Markers(nil)); left || err != nil {
		t.Fatalf("Judge(lowerChild) after Readmit(lower) = (%v, %v), want (false, nil)", left, err)
	}

	// Re-add ~/Private and Readmit with the same spelling.
	if err := Add(ctx, held, dataDir, upper); err != nil {
		t.Fatalf("Add(upper) again: %v", err)
	}
	out.Reset()
	if err := Readmit(ctx, held, dataDir, upper, Markers(nil), &out); err != nil {
		t.Fatalf("Readmit(upper): %v", err)
	}
	if left, err := Judge(ctx, dataDir, []string{lowerChild}, source.Placed, Markers(nil)); left || err != nil {
		t.Fatalf("Judge(lowerChild) after Readmit(upper) = (%v, %v), want (false, nil)", left, err)
	}

	// Both spellings listed simultaneously: Readmit removes every matching spelling.
	if err := Add(ctx, held, dataDir, upper); err != nil {
		t.Fatalf("Add(upper) for both case: %v", err)
	}
	if err := Add(ctx, held, dataDir, lower); err != nil {
		t.Fatalf("Add(lower) for both case: %v", err)
	}
	list, err = List(ctx, dataDir)
	if err != nil || !slices.Equal(list, []string{upper, lower}) {
		t.Fatalf("List with both spellings = (%v, %v), want [%s %s]", list, err, upper, lower)
	}
	out.Reset()
	if err := Readmit(ctx, held, dataDir, lower, Markers(nil), &out); err != nil {
		t.Fatalf("Readmit(lower) with both spellings: %v", err)
	}
	if list, err := List(ctx, dataDir); err != nil || len(list) != 0 {
		t.Fatalf("List after Readmit(lower) with both spellings = (%v, %v), want empty", list, err)
	}
	if left, err := Judge(ctx, dataDir, []string{lowerChild}, source.Placed, Markers(nil)); left || err != nil {
		t.Fatalf("Judge(lowerChild) after Readmit(lower) with both spellings = (%v, %v), want (false, nil)", left, err)
	}

	// Disk that doesn't answer counts as left out.
	if err := Add(ctx, held, dataDir, upper); err != nil {
		t.Fatalf("Add(upper) for err case: %v", err)
	}
	d.lstatErr = map[string]error{upper: os.ErrPermission}
	if left, err := Judge(ctx, dataDir, []string{lowerChild}, source.Placed, Markers(nil)); !left || err != nil {
		t.Fatalf("Judge(lowerChild) with permission error = (%v, %v), want (true, nil)", left, err)
	}
}
