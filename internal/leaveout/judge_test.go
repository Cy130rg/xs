package leaveout

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"xs/internal/source"
	"xs/internal/testkit"
)

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(link))
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_") {
			filtered = append(filtered, kv)
		}
	}
	cmd.Env = filtered
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

type fileSnap struct {
	mode    fs.FileMode
	size    int64
	modTime time.Time
	content string
	link    string
}

func snapshotTree(t *testing.T, root string) map[string]fileSnap {
	t.Helper()
	snap := map[string]fileSnap{}
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return snap
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		entry := fileSnap{mode: info.Mode(), size: info.Size(), modTime: info.ModTime()}
		if info.Mode()&os.ModeSymlink != 0 {
			entry.link, err = os.Readlink(path)
			if err != nil {
				return err
			}
		} else if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entry.content = string(data)
		}
		snap[path] = entry
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func TestJudgeTable(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()
	held := takeTestLock(t, dataDir)

	// Listed folders (including /a/b to verify /a/bc is not below it).
	listedPrefix := filepath.Join(home, "a", "b")
	listedSibling := filepath.Join(home, "a", "bc")
	listedParent := filepath.Join(home, "a")
	listedChild := filepath.Join(listedPrefix, "sub")
	mustMkdir(t, listedChild)
	mustMkdir(t, listedSibling)
	if err := Add(ctx, held, dataDir, listedPrefix); err != nil {
		t.Fatalf("Add(listedPrefix): %v", err)
	}

	// Plain allowed folder.
	allowedDir := filepath.Join(home, "allowed", "proj")
	mustMkdir(t, allowedDir)

	// Marker variants.
	emptyMarkerDir := filepath.Join(home, "m-empty")
	mustWriteFile(t, filepath.Join(emptyMarkerDir, MarkerName), "")

	contentMarkerDir := filepath.Join(home, "m-content")
	mustWriteFile(t, filepath.Join(contentMarkerDir, MarkerName), "reason: private\n")

	ancestorMarked := filepath.Join(home, "m-ancestor")
	ancestorChild := filepath.Join(ancestorMarked, "deep", "sub")
	mustMkdir(t, ancestorChild)
	mustWriteFile(t, filepath.Join(ancestorMarked, MarkerName), "")

	symlinkMarkerTarget := filepath.Join(home, "real-marker")
	mustWriteFile(t, symlinkMarkerTarget, "yes")
	symlinkMarkerDir := filepath.Join(home, "m-symlink")
	mustSymlink(t, symlinkMarkerTarget, filepath.Join(symlinkMarkerDir, MarkerName))

	danglingMarkerDir := filepath.Join(home, "m-dangling")
	mustSymlink(t, filepath.Join(home, "does-not-exist-target"), filepath.Join(danglingMarkerDir, MarkerName))

	dirMarkerDir := filepath.Join(home, "m-dir")
	mustMkdir(t, filepath.Join(dirMarkerDir, MarkerName))

	// Symlinked folder pointing to marked target, target's ancestor marked, and listed target.
	linkToMarked := filepath.Join(home, "links", "to-marked")
	mustSymlink(t, emptyMarkerDir, linkToMarked)

	linkToMarkedChild := filepath.Join(home, "links", "to-marked-child")
	mustSymlink(t, ancestorChild, linkToMarkedChild)

	linkToListed := filepath.Join(home, "links", "to-listed")
	mustSymlink(t, listedChild, linkToListed)

	// Symlink written under a marked or listed ancestor pointing to an allowed folder.
	writtenMarkedParent := filepath.Join(home, "m-written-parent")
	mustWriteFile(t, filepath.Join(writtenMarkedParent, MarkerName), "")
	linkUnderMarkedParent := filepath.Join(writtenMarkedParent, "escape")
	mustSymlink(t, allowedDir, linkUnderMarkedParent)

	linkUnderListedParent := filepath.Join(listedPrefix, "escape")
	mustSymlink(t, allowedDir, linkUnderListedParent)

	// Dangling symlink into a marked folder and into a listed folder.
	danglingToMarked := filepath.Join(home, "links", "dangling-marked")
	mustSymlink(t, filepath.Join(ancestorMarked, "gone", "sub"), danglingToMarked)

	danglingToListed := filepath.Join(home, "links", "dangling-listed")
	mustSymlink(t, filepath.Join(listedPrefix, "gone", "sub"), danglingToListed)

	// Relative dangling symlink behind a symlinked ancestor.
	dir1 := filepath.Join(home, "dir1")
	dir2 := filepath.Join(home, "dir2")
	mustWriteFile(t, filepath.Join(dir2, "secret", MarkerName), "")
	mustMkdir(t, filepath.Join(dir2, "x"))
	mustSymlink(t, filepath.Join(dir2, "x"), filepath.Join(dir1, "a"))
	mustSymlink(t, filepath.Join("..", "secret", "gone"), filepath.Join(dir2, "x", "b"))
	relDanglingViaLink := filepath.Join(dir1, "a", "b")

	// Good symlink pointing to an allowed folder (for gone descendant test).
	linkToAllowed := filepath.Join(home, "links", "to-allowed")
	mustSymlink(t, allowedDir, linkToAllowed)

	// Symlink loop (cannot tell -> left out).
	loopA := filepath.Join(home, "loops", "a")
	loopB := filepath.Join(home, "loops", "b")
	mustSymlink(t, loopB, loopA)
	mustSymlink(t, loopA, loopB)

	// Linked git worktree: marker in main checkout and separate listed main checkout.
	mainMarked := filepath.Join(home, "wt-main-marked")
	wtMarked := filepath.Join(home, "wt-linked-marked")
	mustMkdir(t, mainMarked)
	runGit(t, mainMarked, "init", "-b", "main")
	runGit(t, mainMarked, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "init")
	mustWriteFile(t, filepath.Join(mainMarked, MarkerName), "")
	runGit(t, mainMarked, "worktree", "add", wtMarked, "-b", "feature")

	mainListed := filepath.Join(home, "wt-main-listed")
	wtListed := filepath.Join(home, "wt-linked-listed")
	mustMkdir(t, mainListed)
	runGit(t, mainListed, "init", "-b", "main")
	runGit(t, mainListed, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "init")
	runGit(t, mainListed, "worktree", "add", wtListed, "-b", "feature")
	if err := Add(ctx, held, dataDir, mainListed); err != nil {
		t.Fatalf("Add(mainListed): %v", err)
	}

	// Nonexistent folders.
	goneAllowed := filepath.Join(home, "gone-project", "old")
	goneUnderMarker := filepath.Join(ancestorMarked, "deleted-sub")
	goneUnderList := filepath.Join(listedPrefix, "deleted-sub")

	tests := []struct {
		name      string
		cwds      []string
		placement source.Placement
		want      bool
	}{
		{name: "unplaced", cwds: []string{allowedDir}, placement: source.Unplaced, want: true},
		{name: "invalid placement", cwds: []string{allowedDir}, placement: source.Placement(99), want: true},
		{name: "nil cwds", cwds: nil, placement: source.Placed, want: true},
		{name: "empty cwds", cwds: []string{}, placement: source.Placed, want: true},
		{name: "empty string cwd", cwds: []string{""}, placement: source.Placed, want: true},
		{name: "relative cwd", cwds: []string{"relative/path"}, placement: source.Placed, want: true},
		{name: "mixed valid and relative cwd", cwds: []string{allowedDir, "relative/path"}, placement: source.Placed, want: true},
		{name: "allowed folder", cwds: []string{allowedDir}, placement: source.Placed, want: false},
		{name: "listed exact /a/b", cwds: []string{listedPrefix}, placement: source.Placed, want: true},
		{name: "listed uncleaned /a/b/sub/..", cwds: []string{listedChild + "/.."}, placement: source.Placed, want: true},
		{name: "below listed /a/b/sub", cwds: []string{listedChild}, placement: source.Placed, want: true},
		{name: "sibling prefix /a/bc not below /a/b", cwds: []string{listedSibling}, placement: source.Placed, want: false},
		{name: "parent of listed /a", cwds: []string{listedParent}, placement: source.Placed, want: false},
		{name: "empty .xs-leave-out", cwds: []string{emptyMarkerDir}, placement: source.Placed, want: true},
		{name: "non-empty .xs-leave-out", cwds: []string{contentMarkerDir}, placement: source.Placed, want: true},
		{name: "ancestor .xs-leave-out", cwds: []string{ancestorChild}, placement: source.Placed, want: true},
		{name: "symlink .xs-leave-out", cwds: []string{symlinkMarkerDir}, placement: source.Placed, want: true},
		{name: "dangling symlink .xs-leave-out", cwds: []string{danglingMarkerDir}, placement: source.Placed, want: true},
		{name: "directory .xs-leave-out", cwds: []string{dirMarkerDir}, placement: source.Placed, want: true},
		{name: "symlink to marked dir", cwds: []string{linkToMarked}, placement: source.Placed, want: true},
		{name: "symlink to child of marked dir", cwds: []string{linkToMarkedChild}, placement: source.Placed, want: true},
		{name: "symlink to listed dir", cwds: []string{linkToListed}, placement: source.Placed, want: true},
		{name: "symlink under marked parent to allowed target", cwds: []string{linkUnderMarkedParent}, placement: source.Placed, want: true},
		{name: "symlink under listed parent to allowed target", cwds: []string{linkUnderListedParent}, placement: source.Placed, want: true},
		{name: "dangling symlink into marked ancestor", cwds: []string{danglingToMarked}, placement: source.Placed, want: true},
		{name: "dangling symlink into listed ancestor", cwds: []string{danglingToListed}, placement: source.Placed, want: true},
		{name: "relative dangling symlink behind symlinked ancestor", cwds: []string{relDanglingViaLink}, placement: source.Placed, want: true},
		{name: "folder below relative dangling symlink behind symlinked ancestor", cwds: []string{filepath.Join(relDanglingViaLink, "sub")}, placement: source.Placed, want: true},
		{name: "gone folder below good symlink", cwds: []string{filepath.Join(linkToAllowed, "gone", "sub")}, placement: source.Placed, want: false},
		{name: "symlink loop", cwds: []string{loopA}, placement: source.Placed, want: true},
		{name: "worktree with marker in main checkout", cwds: []string{wtMarked}, placement: source.Placed, want: true},
		{name: "worktree with main checkout on list", cwds: []string{wtListed}, placement: source.Placed, want: true},
		{name: "gone folder without list or marker", cwds: []string{goneAllowed}, placement: source.Placed, want: false},
		{name: "gone folder below marked ancestor", cwds: []string{goneUnderMarker}, placement: source.Placed, want: true},
		{name: "gone folder below listed ancestor", cwds: []string{goneUnderList}, placement: source.Placed, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Judge(ctx, dataDir, tc.cwds, tc.placement, Markers(nil))
			if err != nil {
				t.Fatalf("Judge() unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("Judge(%v, placement=%v) = %v, want %v", tc.cwds, tc.placement, got, tc.want)
			}
		})
	}

	// Root directory on the list excludes any absolute folder.
	rootData := filepath.Join(home, "root-data")
	rootHeld := takeTestLock(t, rootData)
	if err := Add(ctx, rootHeld, rootData, "/"); err != nil {
		t.Fatalf("Add(/): %v", err)
	}
	if got, err := Judge(ctx, rootData, []string{allowedDir}, source.Placed, Markers(nil)); !got || err != nil {
		t.Errorf("Judge with / on list = (%v, %v), want (true, nil)", got, err)
	}

	// Canceled context fails closed with error.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := Judge(canceled, dataDir, []string{allowedDir}, source.Placed, Markers(nil)); !got || err == nil {
		t.Errorf("Judge(canceled) = (%v, %v), want (true, non-nil err)", got, err)
	}
}

func TestSessionWithThreeFoldersOneMarked(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()

	dirA := filepath.Join(home, "p1")
	dirB := filepath.Join(home, "p2")
	dirC := filepath.Join(home, "p3")
	for _, d := range []string{dirA, dirB, dirC} {
		mustMkdir(t, d)
	}

	if got, err := Judge(ctx, dataDir, []string{dirA, dirB, dirC}, source.Placed, Markers(nil)); got || err != nil {
		t.Fatalf("Judge(all clean) = (%v, %v), want (false, nil)", got, err)
	}

	mustWriteFile(t, filepath.Join(dirB, MarkerName), "")
	if got, err := Judge(ctx, dataDir, []string{dirA, dirB, dirC}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("Judge(one marked) = (%v, %v), want (true, nil)", got, err)
	}
}

func TestMarkedAddDeleteAndUndo(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()
	held := takeTestLock(t, dataDir)

	proj := filepath.Join(home, "secret-proj")
	sub := filepath.Join(proj, "src", "pkg")
	marker := filepath.Join(proj, MarkerName)
	mustMkdir(t, sub)
	mustWriteFile(t, marker, "")

	dirs, err := Marked([]string{sub}, Markers(nil))
	if err != nil {
		t.Fatalf("Marked() error = %v", err)
	}
	if !reflect.DeepEqual(dirs, []string{proj}) {
		t.Fatalf("Marked(%s) = %v, want [%s]", sub, dirs, proj)
	}
	for _, d := range dirs {
		if err := Add(ctx, held, dataDir, d); err != nil {
			t.Fatalf("Add(%s): %v", d, err)
		}
	}

	// Delete marker: still left out.
	if err := os.Remove(marker); err != nil {
		t.Fatalf("remove marker: %v", err)
	}
	if got, err := Judge(ctx, dataDir, []string{sub}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("after marker delete: Judge = (%v, %v), want (true, nil)", got, err)
	}

	// Delete entire folder: still left out.
	if err := os.RemoveAll(proj); err != nil {
		t.Fatalf("remove proj: %v", err)
	}
	if got, err := Judge(ctx, dataDir, []string{sub}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("after folder delete: Judge = (%v, %v), want (true, nil)", got, err)
	}

	// After Undo, it is no longer left out.
	if err := Undo(ctx, held, dataDir, proj); err != nil {
		t.Fatalf("Undo(%s): %v", proj, err)
	}
	if got, err := Judge(ctx, dataDir, []string{sub}, source.Placed, Markers(nil)); got || err != nil {
		t.Fatalf("after Undo: Judge = (%v, %v), want (false, nil)", got, err)
	}
}

func TestMarkedWorktreePersistsAfterDeletion(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()
	held := takeTestLock(t, dataDir)

	mainRepo := filepath.Join(home, "main-repo")
	wtDir := filepath.Join(home, "wt-branch")
	mustMkdir(t, mainRepo)
	runGit(t, mainRepo, "init", "-b", "main")
	runGit(t, mainRepo, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial")
	marker := filepath.Join(mainRepo, MarkerName)
	mustWriteFile(t, marker, "")
	runGit(t, mainRepo, "worktree", "add", wtDir, "-b", "feature")
	wtSub := filepath.Join(wtDir, "sub")
	mustMkdir(t, wtSub)

	dirs, err := Marked([]string{wtSub}, Markers(nil))
	if err != nil {
		t.Fatalf("Marked(wtSub) error = %v", err)
	}
	want := []string{mainRepo, wtSub}
	slices.Sort(want)
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("Marked(wtSub) = %v, want %v", dirs, want)
	}
	for _, d := range dirs {
		if err := Add(ctx, held, dataDir, d); err != nil {
			t.Fatalf("Add(%s): %v", d, err)
		}
	}

	// Delete marker in main checkout: still left out.
	if err := os.Remove(marker); err != nil {
		t.Fatalf("remove marker: %v", err)
	}
	if got, err := Judge(ctx, dataDir, []string{wtSub}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("after marker delete: Judge = (%v, %v), want (true, nil)", got, err)
	}

	// Delete worktree: still left out.
	if err := os.RemoveAll(wtDir); err != nil {
		t.Fatalf("remove worktree: %v", err)
	}
	if got, err := Judge(ctx, dataDir, []string{wtSub}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("after worktree delete: Judge = (%v, %v), want (true, nil)", got, err)
	}

	// After Undo of both entries, it is no longer left out.
	for _, d := range dirs {
		if err := Undo(ctx, held, dataDir, d); err != nil {
			t.Fatalf("Undo(%s): %v", d, err)
		}
	}
	if got, err := Judge(ctx, dataDir, []string{wtSub}, source.Placed, Markers(nil)); got || err != nil {
		t.Fatalf("after Undo: Judge = (%v, %v), want (false, nil)", got, err)
	}
}

func TestMarkedSymlinkPersistsAfterDeletion(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()
	held := takeTestLock(t, dataDir)

	markedDir := filepath.Join(home, "marked-target")
	sub := filepath.Join(markedDir, "sub")
	marker := filepath.Join(markedDir, MarkerName)
	mustMkdir(t, sub)
	mustWriteFile(t, marker, "")

	link := filepath.Join(home, "links", "into-marked")
	mustSymlink(t, sub, link)

	dirs, err := Marked([]string{link}, Markers(nil))
	if err != nil {
		t.Fatalf("Marked(link) error = %v", err)
	}
	want := []string{link, markedDir}
	slices.Sort(want)
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("Marked(link) = %v, want %v", dirs, want)
	}
	for _, d := range dirs {
		if err := Add(ctx, held, dataDir, d); err != nil {
			t.Fatalf("Add(%s): %v", d, err)
		}
	}

	// Delete marker: both link and target sub remain left out.
	if err := os.Remove(marker); err != nil {
		t.Fatalf("remove marker: %v", err)
	}
	if got, err := Judge(ctx, dataDir, []string{link}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("after marker delete: Judge(link) = (%v, %v), want (true, nil)", got, err)
	}
	if got, err := Judge(ctx, dataDir, []string{sub}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("after marker delete: Judge(sub) = (%v, %v), want (true, nil)", got, err)
	}

	// Delete symlink: still left out.
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	if got, err := Judge(ctx, dataDir, []string{link}, source.Placed, Markers(nil)); !got || err != nil {
		t.Fatalf("after link delete: Judge(link) = (%v, %v), want (true, nil)", got, err)
	}

	// After Undo of both entries, link is no longer left out.
	for _, d := range dirs {
		if err := Undo(ctx, held, dataDir, d); err != nil {
			t.Fatalf("Undo(%s): %v", d, err)
		}
	}
	if got, err := Judge(ctx, dataDir, []string{link}, source.Placed, Markers(nil)); got || err != nil {
		t.Fatalf("after Undo: Judge(link) = (%v, %v), want (false, nil)", got, err)
	}
}

func TestUnsearchableFolderFailsClosed(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()

	cases := []struct {
		name    string
		markers []string
		failAt  string
		failErr error
		want    bool
	}{
		{name: "permission denied on target", markers: Markers(nil), failAt: "/fake/dir/.xs-leave-out", failErr: os.ErrPermission, want: true},
		{name: "permission denied on ancestor", markers: Markers(nil), failAt: "/fake/.xs-leave-out", failErr: os.ErrPermission, want: true},
		{name: "io error on target", markers: Markers(nil), failAt: "/fake/dir/.xs-leave-out", failErr: syscall.EIO, want: true},
		{name: "permission denied on extra marker target", markers: Markers([]string{".private"}), failAt: "/fake/dir/.private", failErr: os.ErrPermission, want: true},
		{name: "permission denied on extra marker ancestor", markers: Markers([]string{".private"}), failAt: "/fake/.private", failErr: os.ErrPermission, want: true},
		{name: "io error on extra marker target", markers: Markers([]string{".private"}), failAt: "/fake/dir/.private", failErr: syscall.EIO, want: true},
		{name: "not exist everywhere", markers: Markers([]string{".private"}), failAt: "", failErr: nil, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeStat := func(path string) (os.FileInfo, error) {
				if tc.failAt != "" && path == tc.failAt {
					return nil, tc.failErr
				}
				return nil, os.ErrNotExist
			}
			got, err := judge(ctx, dataDir, []string{"/fake/dir"}, source.Placed, tc.markers, fakeStat)
			if err != nil {
				t.Fatalf("judge() unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("judge() = %v, want %v", got, tc.want)
			}

			dirs, merr := marked([]string{"/fake/dir"}, tc.markers, fakeStat)
			if tc.failAt != "" {
				if merr == nil {
					t.Errorf("marked() = (%v, nil), want error", dirs)
				}
			} else if merr != nil || len(dirs) != 0 {
				t.Errorf("marked() = (%v, %v), want (empty, nil)", dirs, merr)
			}
		})
	}
}

func TestJudgeAndMarkedWriteNoFiles(t *testing.T) {
	home := testkit.Env(t)
	ctx := context.Background()

	work := filepath.Join(home, "work")
	markedDir := filepath.Join(work, "private")
	cleanDir := filepath.Join(work, "public")
	mustMkdir(t, cleanDir)
	mustWriteFile(t, filepath.Join(markedDir, MarkerName), "")

	// Case 1: dataDir does not exist yet.
	emptyData := filepath.Join(home, "data-absent")
	beforeWork := snapshotTree(t, work)
	beforeData := snapshotTree(t, emptyData)

	if _, err := Judge(ctx, emptyData, []string{cleanDir, markedDir}, source.Placed, Markers(nil)); err != nil {
		t.Fatalf("Judge(absent data) error: %v", err)
	}
	if _, err := Marked([]string{cleanDir, markedDir}, Markers(nil)); err != nil {
		t.Fatalf("Marked() error: %v", err)
	}
	if !reflect.DeepEqual(beforeWork, snapshotTree(t, work)) {
		t.Error("Judge/Marked modified workspace tree")
	}
	if !reflect.DeepEqual(beforeData, snapshotTree(t, emptyData)) {
		t.Error("Judge/Marked created files in absent dataDir")
	}

	// Case 2: dataDir has an existing left-out.json.
	dataDir := filepath.Join(home, "data-present")
	held := takeTestLock(t, dataDir)
	if err := Add(ctx, held, dataDir, filepath.Join(home, "other")); err != nil {
		t.Fatalf("Add(): %v", err)
	}
	beforeData = snapshotTree(t, dataDir)
	if _, err := Judge(ctx, dataDir, []string{cleanDir, markedDir}, source.Placed, Markers(nil)); err != nil {
		t.Fatalf("Judge(present data) error: %v", err)
	}
	if _, err := Marked([]string{cleanDir, markedDir}, Markers(nil)); err != nil {
		t.Fatalf("Marked() error: %v", err)
	}
	if !reflect.DeepEqual(beforeData, snapshotTree(t, dataDir)) {
		t.Error("Judge/Marked modified existing dataDir")
	}
	if !reflect.DeepEqual(beforeWork, snapshotTree(t, work)) {
		t.Error("Judge/Marked modified workspace tree")
	}
}

func TestMarkersHelperAndRequiredNames(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	cleanDir := filepath.Join(home, "clean")
	mustMkdir(t, cleanDir)
	ctx := context.Background()

	if got := Markers(nil); !reflect.DeepEqual(got, []string{".xs-leave-out"}) {
		t.Errorf("Markers(nil) = %v, want [.xs-leave-out]", got)
	}
	if got := Markers([]string{".private", ".xs-leave-out", ".private", ".alt"}); !reflect.DeepEqual(got, []string{".xs-leave-out", ".private", ".alt"}) {
		t.Errorf("Markers(dups) = %v, want [.xs-leave-out .private .alt]", got)
	}

	// Calling Judge or Marked without any marker names returns an error, and Judge says left out.
	for _, tc := range []struct {
		name    string
		markers []string
	}{
		{"nil_markers", nil},
		{"empty_markers", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, cwds := range [][]string{{cleanDir}, nil} {
				if left, err := Judge(ctx, dataDir, cwds, source.Placed, tc.markers); !left || err == nil {
					t.Errorf("Judge(cwds=%v, markers=%v) = (%v, %v), want (true, error)", cwds, tc.markers, left, err)
				}
				if dirs, err := Marked(cwds, tc.markers); err == nil || dirs != nil {
					t.Errorf("Marked(cwds=%v, markers=%v) = (%v, %v), want (nil, error)", cwds, tc.markers, dirs, err)
				}
			}
		})
	}

	// Invalid marker names fail closed.
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b"} {
		if left, err := Judge(ctx, dataDir, []string{cleanDir}, source.Placed, []string{bad}); !left || err == nil {
			t.Errorf("Judge(bad=%q) = (%v, %v), want (true, error)", bad, left, err)
		}
		if dirs, err := Marked([]string{cleanDir}, []string{bad}); err == nil || dirs != nil {
			t.Errorf("Marked(bad=%q) = (%v, %v), want (nil, error)", bad, dirs, err)
		}
	}
}

func TestExtraMarkerBehavior(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()

	// Built-in .xs-leave-out cannot be dropped even if caller passes only ".private".
	builtinDir := filepath.Join(home, "with-builtin")
	mustWriteFile(t, filepath.Join(builtinDir, MarkerName), "")
	if left, err := Judge(ctx, dataDir, []string{builtinDir}, source.Placed, []string{".private"}); !left || err != nil {
		t.Errorf("Judge(%s with only .private passed) = (%v, %v), want (true, nil)", MarkerName, left, err)
	}
	if dirs, err := Marked([]string{builtinDir}, []string{".private"}); err != nil || !reflect.DeepEqual(dirs, []string{builtinDir}) {
		t.Errorf("Marked(%s with only .private passed) = (%v, %v), want [%s]", MarkerName, dirs, err, builtinDir)
	}

	// Legacy .noscan is ignored unless listed in markers or on the left-out list.
	noscanDir := filepath.Join(home, "with-noscan")
	mustWriteFile(t, filepath.Join(noscanDir, ".noscan"), "")
	if left, err := Judge(ctx, dataDir, []string{noscanDir}, source.Placed, Markers(nil)); left || err != nil {
		t.Errorf("Judge(.noscan with default markers) = (%v, %v), want (false, nil)", left, err)
	}
	if dirs, err := Marked([]string{noscanDir}, Markers(nil)); err != nil || len(dirs) != 0 {
		t.Errorf("Marked(.noscan with default markers) = (%v, %v), want empty", dirs, err)
	}
	if left, err := Judge(ctx, dataDir, []string{noscanDir}, source.Placed, Markers([]string{".noscan"})); !left || err != nil {
		t.Errorf("Judge(.noscan with .noscan marker) = (%v, %v), want (true, nil)", left, err)
	}
	if dirs, err := Marked([]string{noscanDir}, Markers([]string{".noscan"})); err != nil || !reflect.DeepEqual(dirs, []string{noscanDir}) {
		t.Errorf("Marked(.noscan with .noscan marker) = (%v, %v), want [%s]", dirs, err, noscanDir)
	}
	held := takeTestLock(t, dataDir)
	if err := Add(ctx, held, dataDir, noscanDir); err != nil {
		t.Fatalf("Add(noscanDir): %v", err)
	}
	if left, err := Judge(ctx, dataDir, []string{noscanDir}, source.Placed, Markers(nil)); !left || err != nil {
		t.Errorf("Judge(listed .noscan with default markers) = (%v, %v), want (true, nil)", left, err)
	}

	markers := Markers([]string{".private"})
	privDir := filepath.Join(home, "priv")
	privChild := filepath.Join(privDir, "a", "b")
	mustMkdir(t, privChild)
	mustWriteFile(t, filepath.Join(privDir, ".private"), "")

	symTarget := filepath.Join(home, "sym-target")
	mustWriteFile(t, symTarget, "yes")
	symDir := filepath.Join(home, "priv-sym")
	mustSymlink(t, symTarget, filepath.Join(symDir, ".private"))

	danglingDir := filepath.Join(home, "priv-dangling")
	mustSymlink(t, filepath.Join(home, "missing"), filepath.Join(danglingDir, ".private"))

	dirMarker := filepath.Join(home, "priv-dir")
	mustMkdir(t, filepath.Join(dirMarker, ".private"))

	mainRepo := filepath.Join(home, "wt-main-priv")
	wtDir := filepath.Join(home, "wt-linked-priv")
	mustMkdir(t, mainRepo)
	runGit(t, mainRepo, "init", "-b", "main")
	runGit(t, mainRepo, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "init")
	mustWriteFile(t, filepath.Join(mainRepo, ".private"), "")
	runGit(t, mainRepo, "worktree", "add", wtDir, "-b", "feature")

	for _, tc := range []struct {
		name string
		dir  string
		want []string
	}{
		{"direct", privDir, []string{privDir}},
		{"ancestor", privChild, []string{privDir}},
		{"symlink", symDir, []string{symDir}},
		{"dangling", danglingDir, []string{danglingDir}},
		{"directory", dirMarker, []string{dirMarker}},
		{"worktree", wtDir, []string{mainRepo, wtDir}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if left, err := Judge(ctx, dataDir, []string{tc.dir}, source.Placed, markers); !left || err != nil {
				t.Errorf("Judge(%s) = (%v, %v), want (true, nil)", tc.dir, left, err)
			}
			slices.Sort(tc.want)
			if dirs, err := Marked([]string{tc.dir}, markers); err != nil || !reflect.DeepEqual(dirs, tc.want) {
				t.Errorf("Marked(%s) = (%v, %v), want %v", tc.dir, dirs, err, tc.want)
			}
			// Without .private in markers, the folder is not marked.
			if left, err := Judge(ctx, dataDir, []string{tc.dir}, source.Placed, Markers(nil)); left || err != nil {
				t.Errorf("Judge(%s, default markers) = (%v, %v), want (false, nil)", tc.dir, left, err)
			}
		})
	}
}

func TestJudgeMainGone(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	allowed := filepath.Join(home, "allowed")
	other := filepath.Join(home, "other")
	marked := filepath.Join(home, "marked")
	for _, d := range []string{allowed, other, marked} {
		mustMkdir(t, d)
	}
	mustWriteFile(t, filepath.Join(marked, MarkerName), "")

	// Empty list: MainGone is placed by its helpers' folders.
	if left, err := Judge(ctx, dataDir, []string{allowed}, source.MainGone, Markers(nil)); left || err != nil {
		t.Fatalf("empty list MainGone(allowed) = (%v, %v), want (false, nil)", left, err)
	}
	if left, err := Judge(ctx, dataDir, []string{marked}, source.MainGone, Markers(nil)); !left || err != nil {
		t.Fatalf("empty list MainGone(marked) = (%v, %v), want (true, nil)", left, err)
	}
	if left, err := Judge(ctx, dataDir, nil, source.MainGone, Markers(nil)); !left || err != nil {
		t.Fatalf("empty list MainGone(nil cwds) = (%v, %v), want (true, nil)", left, err)
	}
	if left, err := Judge(ctx, dataDir, []string{allowed}, source.Placement(42), Markers(nil)); !left || err != nil {
		t.Fatalf("invalid placement = (%v, %v), want (true, nil)", left, err)
	}

	// Non-empty list: any entry leaves all MainGone sessions out.
	held := takeTestLock(t, dataDir)
	if err := Add(ctx, held, dataDir, other); err != nil {
		t.Fatalf("Add(other): %v", err)
	}
	if left, err := Judge(ctx, dataDir, []string{allowed}, source.MainGone, Markers(nil)); !left || err != nil {
		t.Fatalf("non-empty list MainGone(allowed) = (%v, %v), want (true, nil)", left, err)
	}
	// Placed session in allowed folder is unaffected.
	if left, err := Judge(ctx, dataDir, []string{allowed}, source.Placed, Markers(nil)); left || err != nil {
		t.Fatalf("non-empty list Placed(allowed) = (%v, %v), want (false, nil)", left, err)
	}

	// Undo makes list empty again: MainGone is allowed again.
	if err := Undo(ctx, held, dataDir, other); err != nil {
		t.Fatalf("Undo(other): %v", err)
	}
	if left, err := Judge(ctx, dataDir, []string{allowed}, source.MainGone, Markers(nil)); left || err != nil {
		t.Fatalf("after Undo MainGone(allowed) = (%v, %v), want (false, nil)", left, err)
	}

	// Zero value of Placement is Unplaced and fails closed even on an empty list.
	var zero source.Placement
	if zero != source.Unplaced {
		t.Fatalf("zero Placement = %v, want Unplaced", zero)
	}
	if left, err := Judge(ctx, dataDir, []string{allowed}, zero, Markers(nil)); !left || err != nil {
		t.Fatalf("zero Placement = (%v, %v), want (true, nil)", left, err)
	}
}
