package leaveout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/source"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func seedLeaveOutSession(t *testing.T, dataDir string, id core.SessionID, parent, cwd, title, text string, kind core.Kind) {
	t.Helper()
	ctx := context.Background()
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take(%s): %v", dataDir, err)
	}
	defer func() { _ = held.Release() }()

	src := fake.New(id.Source, false)
	src.AddRaw(id.Native, time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC), map[string][]byte{
		"proj/" + id.Native + ".jsonl": []byte(`{"text":"` + text + `"}` + "\n"),
	})
	items, err := src.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("src.List: %v len=%d", err, len(items))
	}
	if _, err := raw.Copy(ctx, held, dataDir, src, items[0], func(b []byte) ([]byte, error) { return b, nil }); err != nil {
		t.Fatalf("raw.Copy(%s): %v", id, err)
	}
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.WriteSession(ctx, held, core.Session{
		ID:     id,
		Engine: "claude",
		Parent: parent,
		Title:  title,
		Cwd:    cwd,
		Cwds:   []string{cwd},
		Kind:   kind,
		Turns:  []core.Turn{{Seq: 1, Role: core.RoleUser, Text: text}},
	}); err != nil {
		t.Fatalf("WriteSession(%s): %v", id, err)
	}
}

func resolvedHome(t *testing.T) string {
	t.Helper()
	home := testkit.Env(t)
	if r, err := filepath.EvalSymlinks(home); err == nil {
		return r
	}
	return home
}

func TestExclude(t *testing.T) {
	ctx := context.Background()

	t.Run("creates_list_and_marker_and_is_idempotent", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "proj")
		mustMkdir(t, dir)
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		if err := Exclude(ctx, held, dataDir, dir, Markers(nil), &out); err != nil {
			t.Fatalf("Exclude() error = %v", err)
		}
		got, err := List(ctx, dataDir)
		if err != nil || !reflect.DeepEqual(got, []string{dir}) {
			t.Fatalf("List() = (%v, %v), want [%s]", got, err, dir)
		}
		marker := filepath.Join(dir, MarkerName)
		fi, err := os.Lstat(marker)
		if err != nil {
			t.Fatalf("stat .xs-leave-out: %v", err)
		}
		if fi.Size() != 0 || fi.Mode().Perm() != 0o600 {
			t.Errorf(".xs-leave-out size=%d mode=%04o, want 0 and 0600", fi.Size(), fi.Mode().Perm())
		}
		if _, err := os.Stat(filepath.Join(dataDir, index.FileName)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("index created on empty data folder: err=%v", err)
		}
		if left, err := Judge(ctx, dataDir, []string{dir}, source.Placed, Markers(nil)); !left || err != nil {
			t.Errorf("Judge() = (%v, %v), want (true, nil)", left, err)
		}
		if !strings.Contains(out.String(), fmt.Sprintf("Left out %q", dir)) {
			t.Errorf("output = %q, want Left out message", out.String())
		}

		// Second run changes nothing.
		snapData := snapshotTree(t, dataDir)
		snapDir := snapshotTree(t, dir)
		out.Reset()
		if err := Exclude(ctx, held, dataDir, dir, Markers(nil), &out); err != nil {
			t.Fatalf("second Exclude() error = %v", err)
		}
		if !reflect.DeepEqual(snapData, snapshotTree(t, dataDir)) {
			t.Error("second Exclude() modified dataDir")
		}
		if !reflect.DeepEqual(snapDir, snapshotTree(t, dir)) {
			t.Error("second Exclude() modified target dir")
		}
	})

	t.Run("missing_folder_stays_listed_and_warns", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		missing := filepath.Join(home, "typo-folder")
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		if err := Exclude(ctx, held, dataDir, missing, Markers(nil), &out); err != nil {
			t.Fatalf("Exclude(missing) error = %v", err)
		}
		if got, err := List(ctx, dataDir); err != nil || !reflect.DeepEqual(got, []string{missing}) {
			t.Fatalf("List() = (%v, %v), want [%s]", got, err, missing)
		}
		if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("missing folder was created: err=%v", err)
		}
		if !strings.Contains(out.String(), "does not exist") {
			t.Errorf("output = %q, want warning about missing folder", out.String())
		}
	})

	t.Run("marker_write_failure_via_injected_func", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "ro-proj")
		mustMkdir(t, dir)
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		failMarker := func(string) (*os.File, error) { return nil, errors.New("disk full") }
		if err := exclude(ctx, held, dataDir, dir, Markers(nil), &out, failMarker, nil); err != nil {
			t.Fatalf("exclude(failMarker) error = %v, want nil", err)
		}
		if got, err := List(ctx, dataDir); err != nil || !reflect.DeepEqual(got, []string{dir}) {
			t.Fatalf("List() = (%v, %v), want [%s]", got, err, dir)
		}
		if left, err := Judge(ctx, dataDir, []string{dir}, source.Placed, Markers(nil)); !left || err != nil {
			t.Errorf("Judge() = (%v, %v), want (true, nil)", left, err)
		}
		if !strings.Contains(out.String(), "Could not place .xs-leave-out") || !strings.Contains(out.String(), "disk full") {
			t.Errorf("output = %q, want marker failure message", out.String())
		}
	})

	t.Run("file_and_dangling_symlink_refused", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		filePath := filepath.Join(home, "plain.txt")
		mustWriteFile(t, filePath, "hi")
		dangling := filepath.Join(home, "dangling")
		mustSymlink(t, filepath.Join(home, "nope"), dangling)
		held := takeTestLock(t, dataDir)

		for _, p := range []string{filePath, dangling} {
			var out bytes.Buffer
			if err := Exclude(ctx, held, dataDir, p, Markers(nil), &out); err == nil {
				t.Errorf("Exclude(%q) = nil, want error", p)
			}
		}
		if got, err := List(ctx, dataDir); err != nil || len(got) != 0 {
			t.Errorf("List() = (%v, %v), want empty", got, err)
		}
	})

	t.Run("damaged_list_writes_nothing_and_no_marker", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "proj")
		mustMkdir(t, dir)
		listPath := filepath.Join(dataDir, listFileName)
		bad := []byte("{broken")
		mustWriteFile(t, listPath, string(bad))
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		if err := Exclude(ctx, held, dataDir, dir, Markers(nil), &out); err == nil {
			t.Fatal("Exclude(damaged list) = nil, want error")
		}
		after, err := os.ReadFile(listPath)
		if err != nil || !bytes.Equal(after, bad) {
			t.Errorf("damaged list changed: %q err=%v", after, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, MarkerName)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("marker created despite damaged list: err=%v", err)
		}
	})

	t.Run("validation", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		held := takeTestLock(t, dataDir)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		var out bytes.Buffer
		if err := Exclude(ctx, nil, dataDir, filepath.Join(home, "a"), Markers(nil), &out); err == nil {
			t.Error("Exclude(nil lock) = nil")
		}
		if err := Exclude(ctx, held, "", filepath.Join(home, "a"), Markers(nil), &out); err == nil {
			t.Error("Exclude(empty dataDir) = nil")
		}
		if err := Exclude(ctx, held, dataDir, filepath.Join(home, "a"), Markers(nil), nil); err == nil {
			t.Error("Exclude(nil out) = nil")
		}
		if err := Exclude(ctx, held, dataDir, "relative", Markers(nil), &out); err == nil {
			t.Error("Exclude(relative) = nil")
		}
		if err := Exclude(canceled, held, dataDir, filepath.Join(home, "a"), Markers(nil), &out); err == nil {
			t.Error("Exclude(canceled) = nil")
		}
		if err := Exclude(ctx, held, dataDir, filepath.Join(home, "a"), nil, &out); err == nil {
			t.Error("Exclude(nil markers) = nil")
		}
		if err := Exclude(ctx, held, dataDir, filepath.Join(home, "a"), []string{}, &out); err == nil {
			t.Error("Exclude(empty markers) = nil")
		}
	})
}

func TestExcludeLeavesExistingSessionIntact(t *testing.T) {
	home := resolvedHome(t)
	dataDir := filepath.Join(home, "data")
	target := filepath.Join(home, "secret-proj")
	mustMkdir(t, target)
	ctx := context.Background()

	sid := core.SessionID{Source: "claude", Native: "keep-in-store"}
	seedLeaveOutSession(t, dataDir, sid, "", target, "SecretTitleOne", "EXISTING_SESSION_BODY", core.KindConversation)

	held := takeTestLock(t, dataDir)
	var out bytes.Buffer
	if err := Exclude(ctx, held, dataDir, target, Markers(nil), &out); err != nil {
		t.Fatalf("Exclude() error = %v", err)
	}
	msg := out.String()
	for _, want := range []string{"no longer show up", fmt.Sprintf("xs forget --folder %q", target)} {
		if !strings.Contains(msg, want) {
			t.Errorf("output missing %q: %q", want, msg)
		}
	}
	for _, forbid := range []string{"SecretTitleOne", sid.String()} {
		if strings.Contains(msg, forbid) {
			t.Errorf("output leaked %q: %q", forbid, msg)
		}
	}

	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, sid.String()).Scan(&n); err != nil || n != 1 {
		t.Errorf("session count = %d (err=%v), want 1", n, err)
	}
	var turns int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns WHERE session_id = ?`, sid.String()).Scan(&turns); err != nil || turns != 1 {
		t.Errorf("turn count = %d (err=%v), want 1", turns, err)
	}
	st, err := raw.LoadState(ctx, dataDir, sid)
	if err != nil || len(st.Files) != 1 {
		t.Fatalf("raw state = (%+v, %v), want 1 file", st, err)
	}
	rawPath := filepath.Join(dataDir, "raw", sid.Source, "proj", sid.Native+".jsonl")
	rawBytes, err := os.ReadFile(rawPath)
	if err != nil || !strings.Contains(string(rawBytes), "EXISTING_SESSION_BODY") {
		t.Errorf("raw file missing or altered: err=%v bytes=%q", err, rawBytes)
	}
}

func TestExcludeAndReadmitLink(t *testing.T) {
	ctx := context.Background()
	for _, undoBy := range []string{"link", "real"} {
		t.Run("undo_by_"+undoBy, func(t *testing.T) {
			home := resolvedHome(t)
			dataDir := filepath.Join(home, "data")
			realDir := filepath.Join(home, "real-proj")
			mustMkdir(t, realDir)
			linkDir := filepath.Join(home, "links", "proj-link")
			mustSymlink(t, realDir, linkDir)
			held := takeTestLock(t, dataDir)

			var out bytes.Buffer
			if err := Exclude(ctx, held, dataDir, linkDir, Markers(nil), &out); err != nil {
				t.Fatalf("Exclude(link) error = %v", err)
			}
			if err := os.Remove(filepath.Join(realDir, MarkerName)); err != nil {
				t.Fatalf("remove marker: %v", err)
			}
			for _, p := range []string{realDir, linkDir} {
				if left, err := Judge(ctx, dataDir, []string{p}, source.Placed, Markers(nil)); !left || err != nil {
					t.Errorf("after marker delete Judge(%s) = (%v, %v), want (true, nil)", p, left, err)
				}
			}
			target := linkDir
			if undoBy == "real" {
				target = realDir
			}
			out.Reset()
			if err := Readmit(ctx, held, dataDir, target, Markers(nil), &out); err != nil {
				t.Fatalf("Readmit(%s) error = %v", undoBy, err)
			}
			if list, err := List(ctx, dataDir); err != nil || len(list) != 0 {
				t.Errorf("List() = (%v, %v), want empty", list, err)
			}
			for _, p := range []string{realDir, linkDir} {
				if left, err := Judge(ctx, dataDir, []string{p}, source.Placed, Markers(nil)); left || err != nil {
					t.Errorf("after Readmit Judge(%s) = (%v, %v), want (false, nil)", p, left, err)
				}
			}
		})
	}
}

func TestReadmitWorktree(t *testing.T) {
	home := resolvedHome(t)
	dataDir := filepath.Join(home, "data")
	ctx := context.Background()
	held := takeTestLock(t, dataDir)

	mainRepo := filepath.Join(home, "main-repo")
	wtDir := filepath.Join(home, "wt-branch")
	mustMkdir(t, mainRepo)
	runGit(t, mainRepo, "init", "-b", "main")
	runGit(t, mainRepo, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "init")
	mustWriteFile(t, filepath.Join(mainRepo, MarkerName), "")
	runGit(t, mainRepo, "worktree", "add", wtDir, "-b", "feature")

	marked, err := Marked([]string{wtDir}, Markers(nil))
	if err != nil {
		t.Fatalf("Marked(wtDir): %v", err)
	}
	for _, d := range marked {
		if err := Add(ctx, held, dataDir, d); err != nil {
			t.Fatalf("Add(%s): %v", d, err)
		}
	}

	// Readmit worktree while mainRepo still has .xs-leave-out and is on list.
	var out bytes.Buffer
	err = Readmit(ctx, held, dataDir, wtDir, Markers(nil), &out)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", mainRepo)) || !strings.Contains(err.Error(), "xs leave-out --list") {
		t.Fatalf("Readmit(wtDir) err = %v, want error naming mainRepo %q and --list", err, mainRepo)
	}
	if _, serr := os.Lstat(filepath.Join(mainRepo, MarkerName)); serr != nil {
		t.Errorf("mainRepo .xs-leave-out was touched: %v", serr)
	}

	// Re-add worktree entry as collect would, then Readmit mainRepo.
	if err := Add(ctx, held, dataDir, wtDir); err != nil {
		t.Fatalf("re-Add(wtDir): %v", err)
	}
	out.Reset()
	if err := Readmit(ctx, held, dataDir, mainRepo, Markers(nil), &out); err != nil {
		t.Fatalf("Readmit(mainRepo) error = %v", err)
	}
	if !strings.Contains(out.String(), "xs leave-out --list") {
		t.Errorf("Readmit(mainRepo) output = %q, want xs leave-out --list", out.String())
	}
	if list, err := List(ctx, dataDir); err != nil || !slices.Equal(list, []string{wtDir}) {
		t.Errorf("List() = (%v, %v), want [%s]", list, err, wtDir)
	}
	if left, err := Judge(ctx, dataDir, []string{mainRepo}, source.Placed, Markers(nil)); left || err != nil {
		t.Errorf("Judge(mainRepo) = (%v, %v), want (false, nil)", left, err)
	}
	if left, err := Judge(ctx, dataDir, []string{wtDir}, source.Placed, Markers(nil)); !left || err != nil {
		t.Errorf("Judge(wtDir) = (%v, %v), want (true, nil)", left, err)
	}
}

func TestReadmitCases(t *testing.T) {
	ctx := context.Background()

	t.Run("marker_above_names_folder_and_errors", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		parent := filepath.Join(home, "parent")
		child := filepath.Join(parent, "child")
		mustMkdir(t, child)
		parentMarker := filepath.Join(parent, MarkerName)
		mustWriteFile(t, parentMarker, "")
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		err := Readmit(ctx, held, dataDir, child, Markers(nil), &out)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", parent)) {
			t.Fatalf("Readmit(child) err = %v, want error naming %q", err, parent)
		}
		if _, serr := os.Lstat(parentMarker); serr != nil {
			t.Errorf("parent marker touched: %v", serr)
		}
	})

	t.Run("entry_above_errors_and_points_to_list", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		parent := filepath.Join(home, "parent")
		child := filepath.Join(parent, "child")
		mustMkdir(t, child)
		held := takeTestLock(t, dataDir)
		if err := Add(ctx, held, dataDir, parent); err != nil {
			t.Fatalf("Add(parent): %v", err)
		}

		var out bytes.Buffer
		err := Readmit(ctx, held, dataDir, child, Markers(nil), &out)
		if err == nil || !strings.Contains(err.Error(), "xs leave-out --list") {
			t.Fatalf("Readmit(child) err = %v, want error pointing to --list", err)
		}
	})

	t.Run("entry_below_stays_listed_without_error", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		parent := filepath.Join(home, "parent")
		child := filepath.Join(parent, "child")
		mustMkdir(t, child)
		held := takeTestLock(t, dataDir)
		var out bytes.Buffer
		if err := Exclude(ctx, held, dataDir, parent, Markers(nil), &out); err != nil {
			t.Fatalf("Exclude(parent): %v", err)
		}
		if err := Add(ctx, held, dataDir, child); err != nil {
			t.Fatalf("Add(child): %v", err)
		}

		out.Reset()
		if err := Readmit(ctx, held, dataDir, parent, Markers(nil), &out); err != nil {
			t.Fatalf("Readmit(parent) error = %v", err)
		}
		if list, err := List(ctx, dataDir); err != nil || !slices.Equal(list, []string{child}) {
			t.Errorf("List() = (%v, %v), want [%s]", list, err, child)
		}
		msg := out.String()
		for _, want := range []string{"run xs collect", "stay erased", "xs leave-out --list"} {
			if !strings.Contains(msg, want) {
				t.Errorf("output = %q, want %q", msg, want)
			}
		}
	})

	t.Run("never_left_out_errors", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "clean")
		mustMkdir(t, dir)
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		if err := Readmit(ctx, held, dataDir, dir, Markers(nil), &out); err == nil || !strings.Contains(err.Error(), "not left out") {
			t.Errorf("Readmit(clean) err = %v, want not left out", err)
		}
	})

	t.Run("dir_marker_refused_and_list_kept", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "dir-marker")
		nested := filepath.Join(dir, MarkerName, "inside")
		mustWriteFile(t, nested, "keep")
		held := takeTestLock(t, dataDir)
		if err := Add(ctx, held, dataDir, dir); err != nil {
			t.Fatalf("Add(dir): %v", err)
		}

		var out bytes.Buffer
		if err := Readmit(ctx, held, dataDir, dir, Markers(nil), &out); err == nil {
			t.Fatal("Readmit(dir marker) = nil, want error")
		}
		if _, err := os.Lstat(nested); err != nil {
			t.Errorf("file inside .xs-leave-out dir removed: %v", err)
		}
		if list, err := List(ctx, dataDir); err != nil || !reflect.DeepEqual(list, []string{dir}) {
			t.Errorf("List() = (%v, %v), want [%s]", list, err, dir)
		}
	})

	t.Run("symlink_and_dangling_marker_removed_and_missing_dir", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		held := takeTestLock(t, dataDir)

		target := filepath.Join(home, "target-file")
		mustWriteFile(t, target, "stay")
		d1 := filepath.Join(home, "sym-marker")
		mustSymlink(t, target, filepath.Join(d1, MarkerName))
		d2 := filepath.Join(home, "dangling-marker")
		mustSymlink(t, filepath.Join(home, "gone"), filepath.Join(d2, MarkerName))
		d3 := filepath.Join(home, "gone-listed")
		if err := Add(ctx, held, dataDir, d3); err != nil {
			t.Fatalf("Add(d3): %v", err)
		}

		var out bytes.Buffer
		for _, d := range []string{d1, d2, d3} {
			if err := Readmit(ctx, held, dataDir, d, Markers(nil), &out); err != nil {
				t.Errorf("Readmit(%s) error = %v", d, err)
			}
		}
		if _, err := os.Lstat(target); err != nil {
			t.Errorf("symlink marker target was removed: %v", err)
		}
	})

	t.Run("validation", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		held := takeTestLock(t, dataDir)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		var out bytes.Buffer
		if err := Readmit(ctx, nil, dataDir, filepath.Join(home, "a"), Markers(nil), &out); err == nil {
			t.Error("Readmit(nil lock) = nil")
		}
		if err := Readmit(ctx, held, "", filepath.Join(home, "a"), Markers(nil), &out); err == nil {
			t.Error("Readmit(empty dataDir) = nil")
		}
		if err := Readmit(ctx, held, dataDir, filepath.Join(home, "a"), Markers(nil), nil); err == nil {
			t.Error("Readmit(nil out) = nil")
		}
		if err := Readmit(ctx, held, dataDir, "relative", Markers(nil), &out); err == nil {
			t.Error("Readmit(relative) = nil")
		}
		if err := Readmit(canceled, held, dataDir, filepath.Join(home, "a"), Markers(nil), &out); err == nil {
			t.Error("Readmit(canceled) = nil")
		}
		if err := Readmit(ctx, held, dataDir, filepath.Join(home, "a"), nil, &out); err == nil {
			t.Error("Readmit(nil markers) = nil")
		}
		if err := Readmit(ctx, held, dataDir, filepath.Join(home, "a"), []string{}, &out); err == nil {
			t.Error("Readmit(empty markers) = nil")
		}
	})
}

func TestStopAtEveryStep(t *testing.T) {
	ctx := context.Background()
	stopErr := errors.New("stopped")

	// Discover exclude steps on a symlink (add resolved, add link, marker).
	excludeSteps := 0
	{
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		realDir := filepath.Join(home, "real")
		mustMkdir(t, realDir)
		linkDir := filepath.Join(home, "link")
		mustSymlink(t, realDir, linkDir)
		held := takeTestLock(t, dataDir)
		var out bytes.Buffer
		if err := exclude(ctx, held, dataDir, linkDir, Markers(nil), &out, fsx.OpenPrivate, func() error {
			excludeSteps++
			return nil
		}); err != nil {
			t.Fatalf("discover exclude steps: %v", err)
		}
	}
	if excludeSteps != 3 {
		t.Fatalf("excludeSteps = %d, want 3", excludeSteps)
	}
	for stopAt := 1; stopAt <= excludeSteps; stopAt++ {
		t.Run(fmt.Sprintf("exclude_step_%d", stopAt), func(t *testing.T) {
			home := resolvedHome(t)
			dataDir := filepath.Join(home, "data")
			realDir := filepath.Join(home, "real")
			mustMkdir(t, realDir)
			linkDir := filepath.Join(home, "link")
			mustSymlink(t, realDir, linkDir)
			held := takeTestLock(t, dataDir)

			step := 0
			var out bytes.Buffer
			err := exclude(ctx, held, dataDir, linkDir, Markers(nil), &out, fsx.OpenPrivate, func() error {
				step++
				if step == stopAt {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("exclude stop at %d: err = %v, want %v", stopAt, err, stopErr)
			}
			for _, p := range []string{linkDir, realDir} {
				if left, jerr := Judge(ctx, dataDir, []string{p}, source.Placed, Markers(nil)); !left || jerr != nil {
					t.Errorf("after exclude stop %d Judge(%s) = (%v, %v), want (true, nil)", stopAt, p, left, jerr)
				}
			}
			out.Reset()
			if err := Exclude(ctx, held, dataDir, linkDir, Markers(nil), &out); err != nil {
				t.Fatalf("second Exclude after %d error = %v", stopAt, err)
			}
			if _, err := os.Lstat(filepath.Join(realDir, MarkerName)); err != nil {
				t.Errorf(".xs-leave-out missing after second Exclude: %v", err)
			}
		})
	}

	// Discover readmit steps on an excluded symlink (marker, undo link, undo real).
	readmitSteps := 0
	{
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		realDir := filepath.Join(home, "real")
		mustMkdir(t, realDir)
		linkDir := filepath.Join(home, "link")
		mustSymlink(t, realDir, linkDir)
		held := takeTestLock(t, dataDir)
		var out bytes.Buffer
		if err := Exclude(ctx, held, dataDir, linkDir, Markers(nil), &out); err != nil {
			t.Fatalf("Exclude: %v", err)
		}
		if err := readmit(ctx, held, dataDir, linkDir, Markers(nil), &out, func() error {
			readmitSteps++
			return nil
		}); err != nil {
			t.Fatalf("discover readmit steps: %v", err)
		}
	}
	if readmitSteps != 3 {
		t.Fatalf("readmitSteps = %d, want 3", readmitSteps)
	}
	for stopAt := 1; stopAt < readmitSteps; stopAt++ {
		t.Run(fmt.Sprintf("readmit_step_%d", stopAt), func(t *testing.T) {
			home := resolvedHome(t)
			dataDir := filepath.Join(home, "data")
			realDir := filepath.Join(home, "real")
			mustMkdir(t, realDir)
			linkDir := filepath.Join(home, "link")
			mustSymlink(t, realDir, linkDir)
			held := takeTestLock(t, dataDir)
			var out bytes.Buffer
			if err := Exclude(ctx, held, dataDir, linkDir, Markers(nil), &out); err != nil {
				t.Fatalf("Exclude: %v", err)
			}
			step := 0
			err := readmit(ctx, held, dataDir, linkDir, Markers(nil), &out, func() error {
				step++
				if step == stopAt {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("readmit stop at %d: err = %v, want %v", stopAt, err, stopErr)
			}
			for _, p := range []string{linkDir, realDir} {
				if left, jerr := Judge(ctx, dataDir, []string{p}, source.Placed, Markers(nil)); !left || jerr != nil {
					t.Errorf("after readmit stop %d Judge(%s) = (%v, %v), want (true, nil)", stopAt, p, left, jerr)
				}
			}
			out.Reset()
			if err := Readmit(ctx, held, dataDir, linkDir, Markers(nil), &out); err != nil {
				t.Fatalf("second Readmit after %d error = %v", stopAt, err)
			}
			for _, p := range []string{linkDir, realDir} {
				if left, jerr := Judge(ctx, dataDir, []string{p}, source.Placed, Markers(nil)); left || jerr != nil {
					t.Errorf("after second Readmit Judge(%s) = (%v, %v), want (false, nil)", p, left, jerr)
				}
			}
		})
	}
}

func TestExcludeAndReadmitWithExtraMarkers(t *testing.T) {
	ctx := context.Background()
	markers := Markers([]string{".private"})

	t.Run("exclude_keeps_existing_extra_marker", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "proj")
		mustWriteFile(t, filepath.Join(dir, ".private"), "keep")
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		if err := Exclude(ctx, held, dataDir, dir, markers, &out); err != nil {
			t.Fatalf("Exclude() error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, MarkerName)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(".xs-leave-out created when .private already existed: err=%v", err)
		}
		if strings.Contains(out.String(), "Could not place") {
			t.Errorf("unexpected warning in output: %q", out.String())
		}
		if b, err := os.ReadFile(filepath.Join(dir, ".private")); err != nil || string(b) != "keep" {
			t.Errorf(".private altered: %q err=%v", b, err)
		}
	})

	t.Run("exclude_writes_builtin_name_in_clean_dir", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "proj")
		mustMkdir(t, dir)
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		if err := Exclude(ctx, held, dataDir, dir, markers, &out); err != nil {
			t.Fatalf("Exclude() error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, MarkerName)); err != nil {
			t.Errorf("expected .xs-leave-out to be written: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, ".private")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(".private should not be written by Exclude: err=%v", err)
		}
	})

	t.Run("readmit_deletes_both_files", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		dir := filepath.Join(home, "proj")
		mustWriteFile(t, filepath.Join(dir, MarkerName), "")
		mustWriteFile(t, filepath.Join(dir, ".private"), "")
		held := takeTestLock(t, dataDir)
		if err := Add(ctx, held, dataDir, dir); err != nil {
			t.Fatalf("Add: %v", err)
		}

		var out bytes.Buffer
		if err := Readmit(ctx, held, dataDir, dir, markers, &out); err != nil {
			t.Fatalf("Readmit() error = %v", err)
		}
		for _, m := range []string{MarkerName, ".private"} {
			if _, err := os.Lstat(filepath.Join(dir, m)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s still exists after Readmit: err=%v", m, err)
			}
		}
		if left, err := Judge(ctx, dataDir, []string{dir}, source.Placed, markers); left || err != nil {
			t.Errorf("Judge after Readmit = (%v, %v), want (false, nil)", left, err)
		}
	})

	t.Run("readmit_refuses_dir_named_like_extra_marker", func(t *testing.T) {
		for _, withBuiltin := range []bool{false, true} {
			name := "dir_only"
			if withBuiltin {
				name = "dir_with_builtin"
			}
			t.Run(name, func(t *testing.T) {
				home := resolvedHome(t)
				dataDir := filepath.Join(home, "data")
				dir := filepath.Join(home, "proj")
				nested := filepath.Join(dir, ".private", "inside")
				mustWriteFile(t, nested, "keep")
				if withBuiltin {
					mustWriteFile(t, filepath.Join(dir, MarkerName), "")
				}
				held := takeTestLock(t, dataDir)
				if err := Add(ctx, held, dataDir, dir); err != nil {
					t.Fatalf("Add: %v", err)
				}

				var out bytes.Buffer
				if err := Readmit(ctx, held, dataDir, dir, markers, &out); err == nil {
					t.Fatal("Readmit(dir .private) = nil, want error")
				}
				if _, err := os.Lstat(nested); err != nil {
					t.Errorf("file inside .private dir removed: %v", err)
				}
				if withBuiltin {
					if _, err := os.Lstat(filepath.Join(dir, MarkerName)); err != nil {
						t.Errorf(".xs-leave-out should stay untouched when .private is a dir: %v", err)
					}
				}
				if list, err := List(ctx, dataDir); err != nil || !reflect.DeepEqual(list, []string{dir}) {
					t.Errorf("List() = (%v, %v), want [%s]", list, err, dir)
				}
			})
		}
	})

	t.Run("readmit_removes_symlink_extra_marker_and_keeps_target", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		target := filepath.Join(home, "target")
		mustWriteFile(t, target, "stay")
		d1 := filepath.Join(home, "sym")
		mustSymlink(t, target, filepath.Join(d1, ".private"))
		d2 := filepath.Join(home, "dangling")
		mustSymlink(t, filepath.Join(home, "gone"), filepath.Join(d2, ".private"))
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		for _, d := range []string{d1, d2} {
			if err := Readmit(ctx, held, dataDir, d, markers, &out); err != nil {
				t.Errorf("Readmit(%s) error = %v", d, err)
			}
		}
		if _, err := os.Lstat(target); err != nil {
			t.Errorf("target removed: %v", err)
		}
	})

	t.Run("readmit_parent_extra_marker_refused", func(t *testing.T) {
		home := resolvedHome(t)
		dataDir := filepath.Join(home, "data")
		parent := filepath.Join(home, "parent")
		child := filepath.Join(parent, "child")
		mustMkdir(t, child)
		parentMarker := filepath.Join(parent, ".private")
		mustWriteFile(t, parentMarker, "")
		held := takeTestLock(t, dataDir)

		var out bytes.Buffer
		err := Readmit(ctx, held, dataDir, child, markers, &out)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", parent)) {
			t.Fatalf("Readmit(child) err = %v, want error naming %q", err, parent)
		}
		if _, serr := os.Lstat(parentMarker); serr != nil {
			t.Errorf("parent .private touched: %v", serr)
		}
	})
}
