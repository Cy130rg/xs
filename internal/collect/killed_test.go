package collect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/raw"
	"xs/internal/search"
	"xs/internal/source"
	"xs/internal/source/claude"
	"xs/internal/testkit"
)

func claudeTestLine(sid, ts, cwd, role, text string) string {
	return fmt.Sprintf(`{"type":%q,"sessionId":%q,"timestamp":%q,"cwd":%q,"message":{"role":%q,"model":"example-model","content":[{"type":"text","text":%q}]}}`+"\n",
		role, sid, ts, cwd, role, text)
}

func readSessionView(t *testing.T, dataDir string, id core.SessionID) (map[string]string, *core.Session) {
	t.Helper()
	ctx := context.Background()
	st, err := raw.LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState(%s): %v", id, err)
	}
	open := raw.Open(dataDir, id)
	files := make(map[string]string, len(st.Files))
	for _, fp := range st.Files {
		rc, err := open(ctx, source.File{Rel: fp.Rel, Size: fp.CopyLength})
		if err != nil {
			t.Fatalf("raw.Open(%s): %v", fp.Rel, err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("ReadAll(%s): %v", fp.Rel, err)
		}
		files[fp.Rel] = string(b)
	}
	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	shown, err := search.Show(ctx, db, dataDir, id.String(), search.Filter{AllRooms: true}, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("search.Show(%s): %v", id, err)
	}
	return files, shown.Session
}

func TestKilledPackSingleFile(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}

	oldTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	quietNow := oldTime.Add(10 * 24 * time.Hour)
	sid := "s1"
	srcPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
	writeFile(t, srcPath,
		claudeTestLine(sid, "2026-05-01T12:00:00Z", workDir, "user", "hello single killed pack")+
			claudeTestLine(sid, "2026-05-01T12:00:01Z", workDir, "assistant", "reply text"))
	if err := os.Chtimes(srcPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	src := claude.New("claude", projRoot, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)
	id := core.SessionID{Source: "claude", Native: sid}

	if rep, err := Run(ctx, held, cfg, []source.Source{src}, oldTime); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
	}
	beforeFiles, beforeSess := readSessionView(t, dataDir, id)

	// Simulate kill between marking Packed=true and compressing the file.
	st, err := raw.LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatal(err)
	}
	st.Packed = true
	if err := raw.SaveState(ctx, held, dataDir, st); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(dataDir, "raw", "claude", "-proj", sid+".jsonl")
	zstPath := plainPath + ".zst"
	if _, err := os.Lstat(plainPath); err != nil {
		t.Fatalf("expected plain file before recovery: %v", err)
	}
	if _, err := os.Lstat(zstPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no .zst before recovery (err=%v)", err)
	}

	// Quiet days still count.
	earlyRep, err := Run(ctx, held, cfg, []source.Source{src}, oldTime.Add(24*time.Hour))
	if err != nil || len(earlyRep.Failed) != 0 || len(earlyRep.Done) != 0 {
		t.Fatalf("early Run: err=%v rep=%+v, want nothing done", err, earlyRep)
	}
	if _, err := os.Lstat(plainPath); err != nil {
		t.Fatalf("plain file was packed before quiet days passed: %v", err)
	}

	// Next run after quiet days finishes packing.
	rep, err := Run(ctx, held, cfg, []source.Source{src}, quietNow)
	if err != nil || len(rep.Failed) != 0 {
		t.Fatalf("recovery Run: err=%v failed=%v", err, rep.Failed)
	}
	if rep.Done["claude: packed"] != 1 {
		t.Fatalf("recovery Run Done = %+v, want claude: packed = 1", rep.Done)
	}
	if _, err := os.Lstat(plainPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("plain file still exists after recovery (err=%v)", err)
	}
	if _, err := os.Lstat(zstPath); err != nil {
		t.Errorf(".zst file missing after recovery: %v", err)
	}
	afterFiles, afterSess := readSessionView(t, dataDir, id)
	if !reflect.DeepEqual(afterFiles, beforeFiles) {
		t.Errorf("raw files changed after recovery:\nbefore=%v\nafter=%v", beforeFiles, afterFiles)
	}
	if !reflect.DeepEqual(afterSess, beforeSess) {
		t.Errorf("session view changed after recovery:\nbefore=%+v\nafter=%+v", beforeSess, afterSess)
	}

	// Run after that reports nothing done.
	rep2, err := Run(ctx, held, cfg, []source.Source{src}, quietNow)
	if err != nil || len(rep2.Failed) != 0 || len(rep2.Done) != 0 {
		t.Fatalf("follow-up Run: err=%v rep=%+v, want nothing done", err, rep2)
	}
}

func TestKilledPackTwoFilesOnePacked(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}

	oldTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	quietNow := oldTime.Add(10 * 24 * time.Hour)
	sid := "s2"
	mainPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
	subPath := filepath.Join(projRoot, "-proj", sid, "subagents", "agent-1.jsonl")
	writeFile(t, mainPath, claudeTestLine(sid, "2026-05-01T12:00:00Z", workDir, "user", "main file content"))
	writeFile(t, subPath, claudeTestLine(sid, "2026-05-01T12:00:01Z", workDir, "assistant", "subagent file content"))
	for _, p := range []string{mainPath, subPath} {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	src := claude.New("claude", projRoot, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)
	id := core.SessionID{Source: "claude", Native: sid}

	if rep, err := Run(ctx, held, cfg, []source.Source{src}, oldTime); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
	}
	beforeFiles, beforeSess := readSessionView(t, dataDir, id)

	st, err := raw.LoadState(ctx, dataDir, id)
	if err != nil || len(st.Files) != 2 {
		t.Fatalf("LoadState: err=%v files=%d, want 2", err, len(st.Files))
	}
	unpackedRel := st.Files[1].Rel
	unpackedPlain := filepath.Join(dataDir, "raw", "claude", filepath.FromSlash(unpackedRel))
	savedBytes, err := os.ReadFile(unpackedPlain)
	if err != nil {
		t.Fatal(err)
	}

	// Pack both, then restore the second file to plain so one is packed and one is not.
	if err := raw.Pack(ctx, held, dataDir, id); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(unpackedPlain + ".zst"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, unpackedPlain, string(savedBytes))

	rep, err := Run(ctx, held, cfg, []source.Source{src}, quietNow)
	if err != nil || len(rep.Failed) != 0 {
		t.Fatalf("recovery Run: err=%v failed=%v", err, rep.Failed)
	}
	if rep.Done["claude: packed"] != 1 {
		t.Fatalf("recovery Run Done = %+v, want claude: packed = 1", rep.Done)
	}
	for _, fp := range st.Files {
		p := filepath.Join(dataDir, "raw", "claude", filepath.FromSlash(fp.Rel))
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("plain %s still exists after recovery (err=%v)", fp.Rel, err)
		}
		if _, err := os.Lstat(p + ".zst"); err != nil {
			t.Errorf("%s.zst missing after recovery: %v", fp.Rel, err)
		}
	}
	afterFiles, afterSess := readSessionView(t, dataDir, id)
	if !reflect.DeepEqual(afterFiles, beforeFiles) {
		t.Errorf("raw files changed after recovery:\nbefore=%v\nafter=%v", beforeFiles, afterFiles)
	}
	if !reflect.DeepEqual(afterSess, beforeSess) {
		t.Errorf("session view changed after recovery:\nbefore=%+v\nafter=%+v", beforeSess, afterSess)
	}

	rep2, err := Run(ctx, held, cfg, []source.Source{src}, quietNow)
	if err != nil || len(rep2.Failed) != 0 || len(rep2.Done) != 0 {
		t.Fatalf("follow-up Run: err=%v rep=%+v, want nothing done", err, rep2)
	}
}

func TestCollectCleansLeftoversAfterKilledRun(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	srcPath := filepath.Join(projRoot, "-proj", "s1.jsonl")
	writeFile(t, srcPath, claudeTestLine("s1", "2026-05-10T12:00:00Z", workDir, "user", "leftover test"))
	src := claude.New("claude", projRoot, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)

	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
	}

	toRemove := []string{
		filepath.Join(dataDir, fsx.TempPrefix+"top"),
		filepath.Join(dataDir, "raw", "claude", fsx.TempPrefix+"below-raw"),
		filepath.Join(dataDir, index.FileName+".new"),
		filepath.Join(dataDir, index.FileName+".new-journal"),
		filepath.Join(dataDir, index.FileName+".new-wal"),
		filepath.Join(dataDir, index.FileName+".new-shm"),
	}
	for _, p := range toRemove {
		writeFile(t, p, "leftover")
	}
	mine := filepath.Join(dataDir, index.FileName+".mine")
	writeFile(t, mine, "keep-me")

	rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil || len(rep.Failed) != 0 {
		t.Fatalf("clean Run: err=%v failed=%v", err, rep.Failed)
	}
	for _, p := range toRemove {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists after Run (err=%v)", p, err)
		}
	}
	gotMine, err := os.ReadFile(mine)
	if err != nil || string(gotMine) != "keep-me" {
		t.Errorf("%s = %q (err=%v), want %q", mine, gotMine, err, "keep-me")
	}
}

type cancelOnCwdsSource struct {
	source.Source
	cancel context.CancelFunc
}

func (c *cancelOnCwdsSource) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, source.Placement, error) {
	c.cancel()
	return nil, source.Placed, ctx.Err()
}

func TestCollectCleanFailureAndFinishError(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)

	t.Run("undeletable_leftover_counted", func(t *testing.T) {
		ctx := context.Background()
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		projRoot := filepath.Join(root, "projects")
		workDir := filepath.Join(root, "work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(projRoot, "-proj", "s1.jsonl"),
			claudeTestLine("s1", "2026-05-10T12:00:00Z", workDir, "user", "stuck"))
		src := claude.New("claude", projRoot, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}

		lockedDir := filepath.Join(dataDir, "locked")
		writeFile(t, filepath.Join(lockedDir, fsx.TempPrefix+"stuck"), "x")
		if err := os.Chmod(lockedDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o700) })

		newFile := filepath.Join(dataDir, index.FileName+".new")
		writeFile(t, newFile, "new")

		rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil {
			t.Fatalf("Run returned error %v, want nil with Failed count", err)
		}
		if rep.Failed["leftover files not deleted"] != 1 {
			t.Fatalf("Failed = %+v, want 'leftover files not deleted' = 1", rep.Failed)
		}
		if _, err := os.Lstat(newFile); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists (err=%v)", newFile, err)
		}
	})

	t.Run("cleans_when_finish_errors", func(t *testing.T) {
		ctx := context.Background()
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		projRoot := filepath.Join(root, "projects")
		workDir := filepath.Join(root, "work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(projRoot, "-proj", "s1.jsonl"),
			claudeTestLine("s1", "2026-05-10T12:00:00Z", workDir, "user", "finish error"))
		src := claude.New("claude", projRoot, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}

		// Delete turns so finish invokes rebuild.Item -> src.Cwds.
		db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.SQL().Exec(`DELETE FROM turns`); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		_ = db.Close()

		newFile := filepath.Join(dataDir, index.FileName+".new")
		tmpFile := filepath.Join(dataDir, fsx.TempPrefix+"after-err")
		writeFile(t, newFile, "new")
		writeFile(t, tmpFile, "tmp")

		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		cancelSrc := &cancelOnCwdsSource{Source: src, cancel: cancel}

		_, err = Run(runCtx, held, cfg, []source.Source{cancelSrc}, now)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run err = %v, want context.Canceled", err)
		}
		for _, p := range []string{newFile, tmpFile} {
			if _, statErr := os.Lstat(p); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("%s still exists after finish error (err=%v)", p, statErr)
			}
		}
	})
}
