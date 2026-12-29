package collect

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/forget"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/rebuild"
	"xs/internal/search"
	"xs/internal/source"
	"xs/internal/source/claude"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func fastPBKDF2(t *testing.T) {
	t.Helper()
	if iterations != 1_000_000 {
		t.Fatalf("default iterations = %d, want 1000000", iterations)
	}
	orig := iterations
	iterations = 1000
	t.Cleanup(func() { iterations = orig })
}

func takeLock(t *testing.T, dataDir string) *lock.Held {
	t.Helper()
	held, err := lock.Take(context.Background(), dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	t.Cleanup(func() { _ = held.Release() })
	return held
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func makeSession(srcName, native, cwd, text string, ts time.Time) core.Session {
	return core.Session{
		ID:       core.SessionID{Source: srcName, Native: native},
		Engine:   "fake",
		Cwd:      cwd,
		Cwds:     []string{cwd},
		Title:    native,
		Kind:     core.KindConversation,
		Finished: true,
		Started:  ts,
		Ended:    ts,
		Turns:    []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Cwd: cwd, Text: text}},
	}
}

type failingListSource struct {
	*fake.Source
	listErr error
}

func (s *failingListSource) List(ctx context.Context) ([]source.Item, error) {
	items, err := s.Source.List(ctx)
	if err != nil {
		return items, err
	}
	return items, s.listErr
}

func recentIDs(t *testing.T, dataDir string) []string {
	t.Helper()
	db, err := index.OpenRead(context.Background(), filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	res, err := search.Recent(context.Background(), db, dataDir, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}, {Name: "src"}}), 50, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	out := make([]string, len(res.Sessions))
	for i, s := range res.Sessions {
		out[i] = s.ID.String()
	}
	return out
}

func TestRunNilLockCancelledAndOldIndex(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	if _, err := Run(ctx, nil, cfg, nil, time.Now()); err == nil {
		t.Fatal("Run(nil lock) succeeded, want error")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	held := takeLock(t, dataDir)
	if _, err := Run(cctx, held, cfg, nil, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run(cancelled) = %v, want context.Canceled", err)
	}

	fastPBKDF2(t)
	if _, err := Run(ctx, held, cfg, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	idxPath := filepath.Join(dataDir, index.FileName)
	db, err := index.Open(ctx, idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE meta SET value = '0' WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := Run(ctx, held, cfg, nil, time.Now()); err == nil || !strings.Contains(err.Error(), "xs rebuild") {
		t.Fatalf("Run(old index) = %v, want error naming xs rebuild", err)
	}
}

func TestRunTwoSourcesPartialFailureGrowthAndPack(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-8 * 24 * time.Hour)
	newTime := now.Add(-1 * time.Hour)

	alpha := fake.New("alpha", false)
	if err := alpha.AddSessions("quiet", oldTime, makeSession("alpha", "quiet", workDir, "quiet session text", oldTime)); err != nil {
		t.Fatal(err)
	}
	if err := alpha.AddSessions("active", newTime, makeSession("alpha", "active", workDir, "active initial text", newTime)); err != nil {
		t.Fatal(err)
	}

	betaInner := fake.New("beta", false)
	if err := betaInner.AddSessions("partial", newTime, makeSession("beta", "partial", workDir, "beta partial text", newTime)); err != nil {
		t.Fatal(err)
	}
	beta := &failingListSource{Source: betaInner, listErr: errors.New("/secret/path/beta-dir")}

	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	srcs := []source.Source{alpha, beta}
	held := takeLock(t, dataDir)

	rep1, err := Run(ctx, held, cfg, srcs, now)
	if err != nil {
		t.Fatalf("Run #1 fatal: %v", err)
	}
	if rep1.Done["alpha: copied"] != 2 || rep1.Done["alpha: indexed"] != 2 || rep1.Done["beta: copied"] != 1 || rep1.Done["beta: indexed"] != 1 || rep1.Done["alpha: packed"] != 1 {
		t.Fatalf("Run #1 Done = %+v", rep1.Done)
	}
	if len(rep1.Failed) != 1 || rep1.Failed["beta: source not read completely"] != 1 {
		t.Fatalf("Run #1 Failed = %+v, want beta source error count", rep1.Failed)
	}
	for k := range rep1.Failed {
		if strings.Contains(k, "/secret/path") {
			t.Fatalf("Failed key leaked path: %q", k)
		}
	}
	stQuiet, err := raw.LoadState(ctx, dataDir, core.SessionID{Source: "alpha", Native: "quiet"})
	if err != nil || !stQuiet.Packed {
		t.Fatalf("quiet state = %+v, err=%v; want Packed=true", stQuiet, err)
	}
	stActive, err := raw.LoadState(ctx, dataDir, core.SessionID{Source: "alpha", Native: "active"})
	if err != nil || stActive.Packed {
		t.Fatalf("active state = %+v, err=%v; want Packed=false", stActive, err)
	}

	// Second run: nothing copied, indexed, or packed.
	beta.listErr = nil
	rep2, err := Run(ctx, held, cfg, srcs, now)
	if err != nil || len(rep2.Failed) != 0 || len(rep2.Done) != 0 {
		t.Fatalf("Run #2: err=%v rep=%+v, want empty Done/Failed", err, rep2)
	}

	// Grow alpha's active session: copied and indexed again.
	grown := makeSession("alpha", "active", workDir, "active initial text", newTime)
	grown.Turns = append(grown.Turns, core.Turn{Seq: 2, Time: now, Role: core.RoleAssistant, Cwd: workDir, Text: "uniquegrowthtoken"})
	grown.Ended = now
	if err := alpha.AddSessions("active", now, grown); err != nil {
		t.Fatal(err)
	}
	rep3, err := Run(ctx, held, cfg, srcs, now)
	if err != nil || len(rep3.Failed) != 0 {
		t.Fatalf("Run #3: err=%v failed=%v", err, rep3.Failed)
	}
	if rep3.Done["alpha: copied"] != 1 || rep3.Done["alpha: indexed"] != 1 {
		t.Fatalf("Run #3 Done = %+v, want alpha copied=1 indexed=1", rep3.Done)
	}
	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	res, err := search.Find(ctx, db, dataDir, "uniquegrowthtoken", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "alpha"}, {Name: "beta"}}), 5, leaveout.Markers(nil))
	if err != nil || len(res.Hits) != 1 {
		t.Fatalf("Find(uniquegrowthtoken) hits=%d err=%v, want 1", len(res.Hits), err)
	}
}

func TestRunForgottenAndLeftOutCases(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := testkit.TempDir(t)
	dataDir := filepath.Join(root, "data")
	dirKey := "madeup-dir-lantern-829104"
	secretFile := filepath.Join(root, "secrets.txt")
	writeFile(t, secretFile, dirKey+"\n")

	normalDir := filepath.Join(root, "normal")
	privDir := filepath.Join(root, "private")
	privSecretDir := filepath.Join(root, "priv-"+dirKey)
	for _, d := range []string{normalDir, privDir, privSecretDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(privDir, ".xs-leave-out"), "")
	writeFile(t, filepath.Join(privSecretDir, ".xs-leave-out"), "")

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	src := fake.New("src", false)
	for _, n := range []string{"kept", "forgot", "moved", "unpl", "secd"} {
		if err := src.AddSessions(n, now, makeSession("src", n, normalDir, n+"word", now)); err != nil {
			t.Fatal(err)
		}
	}
	if err := src.AddSessions("never", now, makeSession("src", "never", privDir, "neverword", now)); err != nil {
		t.Fatal(err)
	}

	held := takeLock(t, dataDir)
	writeFile(t, filepath.Join(dataDir, "forgotten.json"), `["src:forgot"]`+"\n")
	if _, err := forget.List(ctx, dataDir); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dataDir, SecretFiles: []string{secretFile}, PackAfterDays: 7}
	srcs := []source.Source{src}

	if rep, err := Run(ctx, held, cfg, srcs, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run #1: err=%v failed=%v", err, rep.Failed)
	}
	items, err := raw.List(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ID.Native == "forgot" || it.ID.Native == "never" {
			t.Fatalf("raw contains excluded session %s", it.ID)
		}
	}

	// Move three already-collected sessions: marked folder, unplaced, marked folder with secret key.
	t2 := now.Add(time.Minute)
	if err := src.AddSessions("moved", t2, makeSession("src", "moved", privDir, "movedword2", t2)); err != nil {
		t.Fatal(err)
	}
	unplSess := makeSession("src", "unpl", "", "unplword2", t2)
	unplSess.Cwds, unplSess.Unplaced = nil, true
	if err := src.AddSessions("unpl", t2, unplSess); err != nil {
		t.Fatal(err)
	}
	if err := src.AddSessions("secd", t2, makeSession("src", "secd", privSecretDir, "secdword2", t2)); err != nil {
		t.Fatal(err)
	}

	checkOnlyKept := func(label string) {
		t.Helper()
		ids := recentIDs(t, dataDir)
		if len(ids) != 1 || ids[0] != "src:kept" {
			t.Fatalf("%s Recent = %v, want [src:kept]", label, ids)
		}
		// Only left-out.json may hold the real folder name containing dirKey.
		entries, err := os.ReadDir(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name() == "left-out.json" {
				continue
			}
			p := filepath.Join(dataDir, e.Name())
			if e.IsDir() {
				testkit.NoSecretIn(t, p, dirKey)
			} else if data, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(data), dirKey) {
				t.Fatalf("%s found key %q in %s", label, dirKey, p)
			}
		}
	}

	if rep, err := Run(ctx, held, cfg, srcs, t2); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run #2: err=%v failed=%v", err, rep.Failed)
	}
	checkOnlyKept("run2")

	for _, tc := range []struct {
		native   string
		unplaced bool
	}{
		{"moved", false},
		{"unpl", true},
		{"secd", true},
	} {
		id := core.SessionID{Source: "src", Native: tc.native}
		st, err := raw.LoadState(ctx, dataDir, id)
		if err != nil || st.LeftOut == nil || st.LeftOut.Unplaced != tc.unplaced {
			t.Fatalf("%s LeftOut = %+v (err=%v), want Unplaced=%v", tc.native, st.LeftOut, err, tc.unplaced)
		}
		if strings.Contains(readAllRawBytes(t, dataDir, id), tc.native+"word2") {
			t.Fatalf("%s new turn %sword2 was copied into raw/", tc.native, tc.native)
		}
	}

	if rep, err := Run(ctx, held, cfg, srcs, t2); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run #3: err=%v failed=%v", err, rep.Failed)
	}
	checkOnlyKept("run3")

	// Delete source items, folders + markers, and index, then rebuild.Run.
	if err := os.RemoveAll(privDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(privSecretDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dataDir, index.FileName)); err != nil {
		t.Fatal(err)
	}
	emptySrc := fake.New("src", false)
	if err := rebuild.Run(ctx, held, cfg, []source.Source{emptySrc}); err != nil {
		t.Fatalf("rebuild.Run: %v", err)
	}
	checkOnlyKept("after-rebuild")

	// Undo leaveout for privDir: next Run brings back "moved", still hides "unpl" and "secd".
	if err := leaveout.Undo(ctx, held, dataDir, privDir); err != nil {
		t.Fatal(err)
	}
	if rep, err := Run(ctx, held, cfg, []source.Source{emptySrc}, t2); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run after undo: err=%v failed=%v", err, rep.Failed)
	}
	ids := recentIDs(t, dataDir)
	if len(ids) != 2 || !strings.Contains(strings.Join(ids, ","), "src:kept") || !strings.Contains(strings.Join(ids, ","), "src:moved") {
		t.Fatalf("Recent after undo = %v, want src:kept and src:moved", ids)
	}
	checkNoKeyExceptLeftOut(t, dataDir, dirKey)
}

func checkNoKeyExceptLeftOut(t *testing.T, dataDir, key string) {
	t.Helper()
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "left-out.json" {
			continue
		}
		p := filepath.Join(dataDir, e.Name())
		if e.IsDir() {
			testkit.NoSecretIn(t, p, key)
		} else if data, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(data), key) {
			t.Fatalf("found key %q in %s", key, p)
		}
	}
}

func TestRunMarkedOwnFolderThenDeleted(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	ownDir := filepath.Join(root, "own")
	badLink := filepath.Join(root, "dangling")
	for _, d := range []string{ownDir, badLink} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	src := fake.New("src", false)
	if err := src.AddSessions("s1", now, makeSession("src", "s1", ownDir, "ownfolderword", now)); err != nil {
		t.Fatal(err)
	}
	if err := src.AddSessions("s3", now, makeSession("src", "s3", badLink, "danglingword", now)); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)
	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run #1: err=%v failed=%v", err, rep.Failed)
	}

	writeFile(t, filepath.Join(ownDir, ".xs-leave-out"), "")
	if err := os.RemoveAll(badLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), badLink); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil {
		t.Fatalf("Run #2 fatal: %v", err)
	}
	if err := os.RemoveAll(ownDir); err != nil {
		t.Fatal(err)
	}
	rep3, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil {
		t.Fatalf("Run #3 fatal: %v", err)
	}
	if rep3.Failed["folders not checked for a marker"] != 1 {
		t.Fatalf("Run #3 Failed = %+v, want folders not checked count 1", rep3.Failed)
	}
	for k := range rep3.Failed {
		if strings.Contains(k, "dangling") || strings.Contains(k, badLink) {
			t.Fatalf("Failed key leaked path: %q", k)
		}
	}
	for _, id := range recentIDs(t, dataDir) {
		if id == "src:s1" {
			t.Fatalf("src:s1 reappeared after ownDir deletion")
		}
	}
}

func TestRunStopAfterCopyIndexesNextRun(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	for _, removeAtSource := range []bool{false, true} {
		name := "still_at_source"
		if removeAtSource {
			name = "gone_at_source"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			workDir := filepath.Join(root, "work")
			if err := os.MkdirAll(workDir, 0o700); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
			src := fake.New("src", false)
			if err := src.AddSessions("s1", now, makeSession("src", "s1", workDir, "aftercopyword", now)); err != nil {
				t.Fatal(err)
			}
			cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
			held := takeLock(t, dataDir)

			stopErr := errors.New("stopped")
			r := &run{held: held, cfg: cfg, sources: []source.Source{src}, after: func(stage string) error {
				if stage == "copy" {
					return stopErr
				}
				return nil
			}}
			if _, err := r.all(ctx, now); !errors.Is(err, stopErr) {
				t.Fatalf("r.all() err = %v, want %v", err, stopErr)
			}
			if ids := recentIDs(t, dataDir); len(ids) != 0 {
				t.Fatalf("expected unindexed session after stop, got %v", ids)
			}
			rawJSON, err := os.ReadFile(filepath.Join(dataDir, memoryFile))
			if err != nil {
				t.Fatal(err)
			}
			var m memory
			if err := json.Unmarshal(rawJSON, &m); err != nil {
				t.Fatal(err)
			}
			if _, ok := m.Redo["src:s1"]; !ok {
				t.Fatalf("collect.json redo = %+v, want src:s1", m.Redo)
			}
			nextSrcs := []source.Source{src}
			if removeAtSource {
				nextSrcs = []source.Source{fake.New("src", false)}
			}
			if rep, err := Run(ctx, held, cfg, nextSrcs, now); err != nil || len(rep.Failed) != 0 {
				t.Fatalf("recovery Run: err=%v failed=%v", err, rep.Failed)
			}
			if ids := recentIDs(t, dataDir); len(ids) != 1 || ids[0] != "src:s1" {
				t.Fatalf("Recent after recovery = %v, want [src:s1]", ids)
			}
		})
	}
}

func readAllRawBytes(t *testing.T, dataDir string, id core.SessionID) string {
	t.Helper()
	st, err := raw.LoadState(context.Background(), dataDir, id)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	open := raw.Open(dataDir, id)
	for _, fp := range st.Files {
		rc, err := open(context.Background(), source.File{Rel: fp.Rel, Size: fp.CopyLength})
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

type failingOpenSource struct {
	*fake.Source
	failNative string
	openErr    error
}

func (s *failingOpenSource) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	if it.ID.Native == s.failNative {
		return nil, s.openErr
	}
	return s.Source.Open(ctx, it, f)
}

func TestRunCompleteGoneDetailsAndSecretError(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("secret_error_names_path_without_value", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		missingSecret := filepath.Join(root, "missing-tokens.env")
		held := takeLock(t, dataDir)
		cfg := config.Config{DataDir: dataDir, SecretFiles: []string{missingSecret}, PackAfterDays: 7}
		_, err := Run(ctx, held, cfg, nil, now)
		if err == nil {
			t.Fatal("Run(missing secret) = nil, want error")
		}
		if !strings.Contains(err.Error(), missingSecret) {
			t.Errorf("err = %q, want path %q", err.Error(), missingSecret)
		}
	})

	t.Run("complete_false_on_errroot_true_on_partial_and_copy_err", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		workDir := filepath.Join(root, "work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		inner := fake.New("alpha", false)
		if err := inner.AddSessions("s1", now, makeSession("alpha", "s1", workDir, "ok", now)); err != nil {
			t.Fatal(err)
		}
		if err := inner.AddSessions("bad", now, makeSession("alpha", "bad", workDir, "boom", now)); err != nil {
			t.Fatal(err)
		}
		src := &failingListSource{
			Source:  inner,
			listErr: errors.Join(errors.New("sub-err-1"), errors.New("sub-err-2")),
		}
		openSrc := &failingOpenSource{
			Source:     inner,
			failNative: "bad",
			openErr:    errors.New("copy-err-bad"),
		}
		held := takeLock(t, dataDir)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}

		rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil {
			t.Fatalf("Run(partial): %v", err)
		}
		if !rep.Complete {
			t.Errorf("Complete = false for non-ErrRoot list error, want true")
		}
		if len(rep.Details) != 2 || rep.Details[0] != "sub-err-1" || rep.Details[1] != "sub-err-2" {
			t.Errorf("Details = %v, want [sub-err-1 sub-err-2]", rep.Details)
		}

		// Use a fresh data dir so "bad" is not already up to date from the run above.
		copyDataDir := filepath.Join(root, "data-copy")
		copyHeld := takeLock(t, copyDataDir)
		copyCfg := config.Config{DataDir: copyDataDir, PackAfterDays: 7}
		repCopy, err := Run(ctx, copyHeld, copyCfg, []source.Source{openSrc}, now)
		if err != nil {
			t.Fatalf("Run(copy err): %v", err)
		}
		if !repCopy.Complete {
			t.Errorf("Complete = false for single copy error, want true")
		}
		if len(repCopy.Details) != 1 || !strings.Contains(repCopy.Details[0], "copy-err-bad") {
			t.Errorf("Details = %v, want copy-err-bad", repCopy.Details)
		}

		// ErrRoot marks Complete=false and keeps wrapped error as one detail entry.
		rootSrc := &failingListSource{
			Source:  fake.New("beta", false),
			listErr: errors.Join(errors.New("root failed"), source.ErrRoot),
		}
		repRoot, err := Run(ctx, held, cfg, []source.Source{rootSrc}, now)
		if err != nil {
			t.Fatalf("Run(ErrRoot): %v", err)
		}
		if repRoot.Complete {
			t.Errorf("Complete = true for ErrRoot, want false")
		}
		if len(repRoot.Details) == 0 {
			t.Errorf("Details empty for ErrRoot, want entry")
		}
	})

	t.Run("missing_never_indexed_is_complete_and_gone_after_index_is_incomplete", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		workDir := filepath.Join(root, "work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		missingPath := filepath.Join(root, "never-existed")
		vanishingPath := filepath.Join(root, "vanished")
		if err := os.MkdirAll(vanishingPath, 0o700); err != nil {
			t.Fatal(err)
		}
		vanSrc := fake.New("van", false)
		if err := vanSrc.AddSessions("v1", now, makeSession("van", "v1", workDir, "hello", now)); err != nil {
			t.Fatal(err)
		}
		otherSrc := fake.New("other", false)
		if err := otherSrc.AddSessions("o1", now, makeSession("other", "o1", workDir, "world", now)); err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{
			DataDir:       dataDir,
			PackAfterDays: 7,
			Sources: []config.Source{
				{Name: "never", Kind: "claude", Path: missingPath},
				{Name: "van", Kind: "claude", Path: vanishingPath},
				{Name: "other", Kind: "claude", Path: workDir},
			},
		}
		held := takeLock(t, dataDir)

		// First run: "never" doesn't exist and has no indexed sessions -> Complete=true.
		rep1, err := Run(ctx, held, cfg, []source.Source{fake.New("never", false), vanSrc, otherSrc}, now)
		if err != nil {
			t.Fatalf("Run #1: %v", err)
		}
		if !rep1.Complete || len(rep1.Gone) != 0 || len(rep1.Failed) != 0 {
			t.Fatalf("Run #1 rep = %+v, want Complete=true and no Gone/Failed", rep1)
		}

		// Remove vanishingPath and have van return empty list -> Gone contains vanishingPath, Complete=false, other still runs.
		if err := os.RemoveAll(vanishingPath); err != nil {
			t.Fatal(err)
		}
		otherSrc2 := fake.New("other", false)
		if err := otherSrc2.AddSessions("o2", now, makeSession("other", "o2", workDir, "second", now)); err != nil {
			t.Fatal(err)
		}
		rep2, err := Run(ctx, held, cfg, []source.Source{fake.New("never", false), fake.New("van", false), otherSrc2}, now)
		if err != nil {
			t.Fatalf("Run #2: %v", err)
		}
		if rep2.Complete {
			t.Errorf("Run #2 Complete = true, want false")
		}
		if rep2.Failed["van: source folder is gone"] != 1 {
			t.Errorf("Run #2 Failed = %+v, want van: source folder is gone = 1", rep2.Failed)
		}
		if len(rep2.Gone) != 1 || rep2.Gone[0] != vanishingPath {
			t.Errorf("Run #2 Gone = %v, want [%s]", rep2.Gone, vanishingPath)
		}
		if rep2.Done["other: copied"] != 1 {
			t.Errorf("Run #2 Done = %+v, want other: copied = 1", rep2.Done)
		}
	})

	t.Run("appendDetails_keeps_single_fmt_errorf", func(t *testing.T) {
		e := errors.Join(errors.New("a"), errors.New("b"))
		if got := appendDetails(nil, e); len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Errorf("appendDetails(Join) = %v, want [a b]", got)
		}
		wrapped := os.NewSyscallError("open", errors.New("boom"))
		if got := appendDetails(nil, wrapped); len(got) != 1 || got[0] != wrapped.Error() {
			t.Errorf("appendDetails(wrapped) = %v, want [%q]", got, wrapped.Error())
		}
	})
}

func TestRunNewDateSameBytes(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)

	src := fake.New("alpha", false)
	if err := src.AddSessions("s1", t1, makeSession("alpha", "s1", workDir, "same bytes text", t1)); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)

	rep1, err := Run(ctx, held, cfg, []source.Source{src}, t1)
	if err != nil || len(rep1.Failed) != 0 {
		t.Fatalf("Run #1: err=%v failed=%v", err, rep1.Failed)
	}
	if rep1.Done["alpha: copied"] != 1 || rep1.Done["alpha: indexed"] != 1 {
		t.Fatalf("Run #1 Done = %+v, want copied=1 indexed=1", rep1.Done)
	}

	// Same session bytes, new Modified date.
	if err := src.AddSessions("s1", t2, makeSession("alpha", "s1", workDir, "same bytes text", t1)); err != nil {
		t.Fatal(err)
	}
	rep2, err := Run(ctx, held, cfg, []source.Source{src}, t2)
	if err != nil || len(rep2.Failed) != 0 {
		t.Fatalf("Run #2: err=%v failed=%v", err, rep2.Failed)
	}
	if rep2.Done["alpha: copied"] != 0 {
		t.Fatalf("Run #2 Done = %+v, want no copy for new date alone", rep2.Done)
	}

	rep3, err := Run(ctx, held, cfg, []source.Source{src}, t2)
	if err != nil || len(rep3.Failed) != 0 {
		t.Fatalf("Run #3: err=%v failed=%v", err, rep3.Failed)
	}
	if len(rep3.Done) != 0 {
		t.Fatalf("Run #3 Done = %+v, want empty", rep3.Done)
	}
}

func writeFileAt(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	writeFile(t, path, content)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func claudeLine(role, cwd, text string) string {
	b, err := json.Marshal(map[string]any{
		"type":      role,
		"cwd":       cwd,
		"timestamp": "2026-05-10T12:00:00Z",
		"message":   map[string]any{"content": text},
	})
	if err != nil {
		return ""
	}
	return string(b) + "\n"
}

func assertNoRegularFiles(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			t.Errorf("unexpected file under %s: %s", dir, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func TestRunClaudeMissingMainFile(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	convTime := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	oldTime := convTime.Add(-time.Hour)
	s1ID := core.SessionID{Source: "claude", Native: "s1"}

	setup := func(t *testing.T, mainDir string, withSub bool, subDir string, secretFiles []string) (string, string, string, *claude.Source, config.Config, *lock.Held) {
		t.Helper()
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		srcRoot := filepath.Join(root, "claude")
		projDir := filepath.Join(srcRoot, "-proj")
		mainPath := filepath.Join(projDir, "s1.jsonl")
		writeFileAt(t, mainPath, claudeLine("user", mainDir, "main session message"), convTime)
		writeFileAt(t, filepath.Join(projDir, "s1", "tool-results", "out.txt"), "old tool output", oldTime)
		if withSub {
			writeFileAt(t, filepath.Join(projDir, "s1", "subagents", "agent-a.jsonl"), claudeLine("user", subDir, "subagent message"), oldTime)
		}
		src := claude.New("claude", srcRoot, false)
		cfg := config.Config{DataDir: dataDir, SecretFiles: secretFiles, PackAfterDays: 7}
		held := takeLock(t, dataDir)
		return root, dataDir, mainPath, src, cfg, held
	}

	t.Run("2a_open_folder_tool_results_only", func(t *testing.T) {
		openDir := t.TempDir()
		_, dataDir, mainPath, src, cfg, held := setup(t, openDir, false, "", nil)
		srcs := []source.Source{src}

		if rep, err := Run(ctx, held, cfg, srcs, convTime); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 1 || ids[0] != "claude:s1" {
			t.Fatalf("initial Recent = %v, want [claude:s1]", ids)
		}
		if err := os.Remove(mainPath); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 3; i++ {
			rep, err := Run(ctx, held, cfg, srcs, convTime)
			if err != nil || len(rep.Failed) != 0 {
				t.Fatalf("Run #%d after delete: err=%v failed=%v", i, err, rep.Failed)
			}
			if ids := recentIDs(t, dataDir); len(ids) != 1 || ids[0] != "claude:s1" {
				t.Fatalf("Run #%d Recent = %v, want [claude:s1]", i, ids)
			}
			if i == 3 && len(rep.Done) != 0 {
				t.Fatalf("Run #3 Done = %+v, want empty", rep.Done)
			}
		}
	})

	t.Run("2b_open_folder_with_subagent_left", func(t *testing.T) {
		openDir := t.TempDir()
		_, dataDir, mainPath, src, cfg, held := setup(t, openDir, true, openDir, nil)
		srcs := []source.Source{src}

		if rep, err := Run(ctx, held, cfg, srcs, convTime); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 2 {
			t.Fatalf("initial Recent = %v, want 2 sessions", ids)
		}
		if err := os.Remove(mainPath); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 3; i++ {
			rep, err := Run(ctx, held, cfg, srcs, convTime)
			if err != nil || len(rep.Failed) != 0 {
				t.Fatalf("Run #%d after delete: err=%v failed=%v", i, err, rep.Failed)
			}
			ids := recentIDs(t, dataDir)
			if len(ids) != 2 || !strings.Contains(strings.Join(ids, ","), "claude:s1") || !strings.Contains(strings.Join(ids, ","), "claude:s1.agent-a") {
				t.Fatalf("Run #%d Recent = %v, want claude:s1 and claude:s1.agent-a", i, ids)
			}
			if i == 3 && len(rep.Done) != 0 {
				t.Fatalf("Run #3 Done = %+v, want empty", rep.Done)
			}
		}
	})

	for _, withSub := range []bool{false, true} {
		name := "2c_left_out_after_delete"
		if withSub {
			name += "_with_open_subagent"
		}
		t.Run(name, func(t *testing.T) {
			mainDir := t.TempDir()
			openSubDir := t.TempDir()
			_, dataDir, mainPath, src, cfg, held := setup(t, mainDir, withSub, openSubDir, nil)
			srcs := []source.Source{src}

			if rep, err := Run(ctx, held, cfg, srcs, convTime); err != nil || len(rep.Failed) != 0 {
				t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
			}
			if ids := recentIDs(t, dataDir); len(ids) == 0 {
				t.Fatalf("expected session visible before leave-out")
			}
			if err := os.Remove(mainPath); err != nil {
				t.Fatal(err)
			}
			if err := leaveout.Add(ctx, held, dataDir, mainDir); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 3; i++ {
				rep, err := Run(ctx, held, cfg, srcs, convTime)
				if err != nil || len(rep.Failed) != 0 {
					t.Fatalf("Run #%d: err=%v failed=%v", i, err, rep.Failed)
				}
				if ids := recentIDs(t, dataDir); len(ids) != 0 {
					t.Fatalf("Run #%d Recent = %v, want empty", i, ids)
				}
			}
		})
	}

	t.Run("2d_left_out_and_noted_before_delete_with_open_subagent", func(t *testing.T) {
		mainDir := t.TempDir()
		openSubDir := t.TempDir()
		_, dataDir, mainPath, src, cfg, held := setup(t, mainDir, true, openSubDir, nil)
		srcs := []source.Source{src}

		if rep, err := Run(ctx, held, cfg, srcs, convTime); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}
		if err := leaveout.Add(ctx, held, dataDir, mainDir); err != nil {
			t.Fatal(err)
		}
		bumped := convTime.Add(time.Minute)
		if err := os.Chtimes(mainPath, bumped, bumped); err != nil {
			t.Fatal(err)
		}
		if rep, err := Run(ctx, held, cfg, srcs, bumped); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("note Run: err=%v failed=%v", err, rep.Failed)
		}
		st, err := raw.LoadState(ctx, dataDir, s1ID)
		if err != nil || st.LeftOut == nil {
			t.Fatalf("expected LeftOut note before delete, got %+v (err=%v)", st.LeftOut, err)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 0 {
			t.Fatalf("expected hidden before delete, got %v", ids)
		}
		if err := os.Remove(mainPath); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 3; i++ {
			rep, err := Run(ctx, held, cfg, srcs, bumped)
			if err != nil || len(rep.Failed) != 0 {
				t.Fatalf("Run #%d after delete: err=%v failed=%v", i, err, rep.Failed)
			}
			if ids := recentIDs(t, dataDir); len(ids) != 0 {
				t.Fatalf("Run #%d Recent = %v, want empty", i, ids)
			}
		}
	})

	t.Run("2e_secret_folder_left_out_and_noted_before_delete", func(t *testing.T) {
		root := t.TempDir()
		dirKey := "madeup-dir-quartz-491827"
		secretFile := filepath.Join(root, "secrets.txt")
		writeFile(t, secretFile, dirKey+"\n")
		secretDir := filepath.Join(root, "proj-"+dirKey)
		if err := os.MkdirAll(secretDir, 0o700); err != nil {
			t.Fatal(err)
		}
		dataDir := filepath.Join(root, "data")
		srcRoot := filepath.Join(root, "claude")
		projDir := filepath.Join(srcRoot, "-proj")
		mainPath := filepath.Join(projDir, "s1.jsonl")
		writeFileAt(t, mainPath, claudeLine("user", secretDir, "secret folder message"), convTime)
		writeFileAt(t, filepath.Join(projDir, "s1", "tool-results", "out.txt"), "old tool output", oldTime)

		src := claude.New("claude", srcRoot, false)
		srcs := []source.Source{src}
		cfg := config.Config{DataDir: dataDir, SecretFiles: []string{secretFile}, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		if rep, err := Run(ctx, held, cfg, srcs, convTime); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}
		if err := leaveout.Add(ctx, held, dataDir, secretDir); err != nil {
			t.Fatal(err)
		}
		bumped := convTime.Add(time.Minute)
		if err := os.Chtimes(mainPath, bumped, bumped); err != nil {
			t.Fatal(err)
		}
		if rep, err := Run(ctx, held, cfg, srcs, bumped); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("note Run: err=%v failed=%v", err, rep.Failed)
		}
		st, err := raw.LoadState(ctx, dataDir, s1ID)
		if err != nil || st.LeftOut == nil || !st.LeftOut.Unplaced {
			t.Fatalf("expected LeftOut.Unplaced=true before delete, got %+v (err=%v)", st.LeftOut, err)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 0 {
			t.Fatalf("expected hidden before delete, got %v", ids)
		}
		if err := os.Remove(mainPath); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 3; i++ {
			rep, err := Run(ctx, held, cfg, srcs, bumped)
			if err != nil || len(rep.Failed) != 0 {
				t.Fatalf("Run #%d after delete: err=%v failed=%v", i, err, rep.Failed)
			}
			if ids := recentIDs(t, dataDir); len(ids) != 0 {
				t.Fatalf("Run #%d Recent = %v, want empty", i, ids)
			}
			checkNoKeyExceptLeftOut(t, dataDir, dirKey)
		}
	})

	t.Run("3_gzip_main_and_subagent_only_never_copied", func(t *testing.T) {
		root := t.TempDir()
		openDir := filepath.Join(root, "open")
		otherDir := filepath.Join(root, "other")
		for _, d := range []string{openDir, otherDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dataDir := filepath.Join(root, "data")
		srcRoot := filepath.Join(root, "claude")
		projDir := filepath.Join(srcRoot, "-proj")
		writeFileAt(t, filepath.Join(projDir, "s1.jsonl.gz"), "fake gz data", convTime)
		writeFileAt(t, filepath.Join(projDir, "s1", "subagents", "agent-a.jsonl"), claudeLine("user", openDir, "subagent only"), oldTime)

		src := claude.New("claude", srcRoot, false)
		srcs := []source.Source{src}
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)
		if err := leaveout.Add(ctx, held, dataDir, otherDir); err != nil {
			t.Fatal(err)
		}

		for i := 1; i <= 3; i++ {
			rep, err := Run(ctx, held, cfg, srcs, convTime)
			if err != nil || len(rep.Failed) != 0 {
				t.Fatalf("Run #%d: err=%v failed=%v", i, err, rep.Failed)
			}
			if rep.MainGoneLeftOut != 1 {
				t.Fatalf("Run #%d MainGoneLeftOut = %d, want 1", i, rep.MainGoneLeftOut)
			}
			if ids := recentIDs(t, dataDir); len(ids) != 0 {
				t.Fatalf("Run #%d Recent = %v, want empty", i, ids)
			}
			items, err := raw.List(ctx, dataDir)
			if err != nil {
				t.Fatalf("Run #%d raw.List: %v", i, err)
			}
			if len(items) != 0 {
				t.Fatalf("Run #%d raw.List = %+v, want empty", i, items)
			}
			assertNoRegularFiles(t, filepath.Join(dataDir, "raw"))
		}
	})

	t.Run("4_legacy_copied_subagent_only_hidden_after_one_collect", func(t *testing.T) {
		root := t.TempDir()
		openDir := filepath.Join(root, "open")
		otherDir := filepath.Join(root, "other")
		for _, d := range []string{openDir, otherDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dataDir := filepath.Join(root, "data")
		srcRoot := filepath.Join(root, "claude")
		projDir := filepath.Join(srcRoot, "-proj")
		writeFileAt(t, filepath.Join(projDir, "s1.jsonl.gz"), "fake gz data", convTime)
		writeFileAt(t, filepath.Join(projDir, "s1", "subagents", "agent-a.jsonl"), claudeLine("user", openDir, "legacy subagent"), oldTime)

		src := claude.New("claude", srcRoot, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		// Seed collect.json and index.db so the next Run relies on copyOne/finish, not rules().
		if rep, err := Run(ctx, held, cfg, nil, convTime); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("seed Run: err=%v failed=%v", err, rep.Failed)
		}
		items, err := src.List(ctx)
		if err != nil || len(items) != 1 {
			t.Fatalf("List: items=%+v err=%v", items, err)
		}
		it := items[0]
		if _, err := raw.Copy(ctx, held, dataDir, src, it, func(b []byte) ([]byte, error) { return b, nil }); err != nil {
			t.Fatalf("raw.Copy: %v", err)
		}
		sessions, err := rebuild.Sessions(ctx, cfg, nil, src, it)
		if err != nil || len(sessions) != 1 {
			t.Fatalf("rebuild.Sessions: len=%d err=%v", len(sessions), err)
		}
		db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.WriteSession(ctx, held, sessions[0]); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		_ = db.Close()

		if ids := recentIDs(t, dataDir); len(ids) != 1 || ids[0] != "claude:s1.agent-a" {
			t.Fatalf("before collect Recent = %v, want [claude:s1.agent-a]", ids)
		}
		if err := leaveout.Add(ctx, held, dataDir, otherDir); err != nil {
			t.Fatal(err)
		}

		// One collect hides the legacy subagent-only copy.
		rep, err := Run(ctx, held, cfg, []source.Source{src}, convTime)
		if err != nil || len(rep.Failed) != 0 {
			t.Fatalf("Run: err=%v failed=%v", err, rep.Failed)
		}
		if rep.MainGoneLeftOut != 1 {
			t.Fatalf("MainGoneLeftOut = %d, want 1", rep.MainGoneLeftOut)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 0 {
			t.Fatalf("after one collect Recent = %v, want empty", ids)
		}
	})

	t.Run("5_noted_unplaced_open_session_recovers_after_one_collect", func(t *testing.T) {
		openDir := t.TempDir()
		_, dataDir, mainPath, src, cfg, held := setup(t, openDir, false, "", nil)
		srcs := []source.Source{src}

		if rep, err := Run(ctx, held, cfg, srcs, convTime); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}
		if err := os.Remove(mainPath); err != nil {
			t.Fatal(err)
		}
		if err := raw.Note(ctx, held, dataDir, s1ID, &raw.Placement{Unplaced: true}); err != nil {
			t.Fatal(err)
		}
		if err := rebuild.Run(ctx, held, cfg, srcs); err != nil {
			t.Fatalf("rebuild.Run: %v", err)
		}
		st, err := raw.LoadState(ctx, dataDir, s1ID)
		if err != nil || st.LeftOut == nil || !st.LeftOut.Unplaced {
			t.Fatalf("expected LeftOut.Unplaced=true, got %+v (err=%v)", st.LeftOut, err)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 0 {
			t.Fatalf("before recovery Recent = %v, want empty", ids)
		}

		if rep, err := Run(ctx, held, cfg, srcs, convTime); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("recovery Run: err=%v failed=%v", err, rep.Failed)
		}
		st, err = raw.LoadState(ctx, dataDir, s1ID)
		if err != nil || st.LeftOut != nil {
			t.Fatalf("after recovery LeftOut = %+v (err=%v), want nil", st.LeftOut, err)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 1 || ids[0] != "claude:s1" {
			t.Fatalf("after recovery Recent = %v, want [claude:s1]", ids)
		}
	})
}

func TestClaudeMainGoneHelpers(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("lifecycle_no_double_count_and_undo", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		srcRoot := filepath.Join(root, "claude")
		helperDir := filepath.Join(root, "helper")
		otherDir := filepath.Join(root, "other")
		for _, d := range []string{helperDir, otherDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		subPath := filepath.Join(srcRoot, "-proj", "s1", "subagents", "agent-a.jsonl")
		writeFileAt(t, subPath, claudeLine("user", helperDir, "helperonlytoken"), now)
		src := &countingSource{Source: claude.New("claude", srcRoot, false)}
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		// 1. Nothing left out: found after one collect, MainGoneLeftOut == 0.
		rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 0 {
			t.Fatalf("Run 1: rep=%+v err=%v", rep, err)
		}
		if src.parses != 1 {
			t.Fatalf("Run 1 parses = %d, want 1", src.parses)
		}
		if hits := findHits(t, dataDir, "helperonlytoken"); hits != 1 {
			t.Fatalf("Run 1 hits = %d, want 1", hits)
		}

		// Repeat collect: not re-parsed (subagent turns satisfy hasTurns).
		rep, err = Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 0 {
			t.Fatalf("Run 2: rep=%+v err=%v", rep, err)
		}
		if src.parses != 1 {
			t.Fatalf("Run 2 parses = %d, want 1 (should not re-parse)", src.parses)
		}

		// 2. Leave out unrelated folder: hidden at once, before any collect.
		if err := leaveout.Add(ctx, held, dataDir, otherDir); err != nil {
			t.Fatal(err)
		}
		if hits := findHits(t, dataDir, "helperonlytoken"); hits != 0 {
			t.Fatalf("immediately after leave-out hits = %d, want 0", hits)
		}

		// Bump mtime so both copyOne and finish see s1: must still count 1, and note must NOT be Unplaced.
		bumped := now.Add(time.Minute)
		if err := os.Chtimes(subPath, bumped, bumped); err != nil {
			t.Fatal(err)
		}
		rep, err = Run(ctx, held, cfg, []source.Source{src}, bumped)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 1 {
			t.Fatalf("Run 3 (both copyOne and finish): rep=%+v err=%v, want MainGoneLeftOut=1", rep, err)
		}
		s1ID := core.SessionID{Source: "claude", Native: "s1"}
		st, err := raw.LoadState(ctx, dataDir, s1ID)
		if err != nil || st.LeftOut == nil || st.LeftOut.Unplaced {
			t.Fatalf("LeftOut note = %+v (err=%v), want non-nil with Unplaced=false", st.LeftOut, err)
		}
		if hits := findHits(t, dataDir, "helperonlytoken"); hits != 0 {
			t.Fatalf("Run 3 hits = %d, want 0", hits)
		}

		// Collect again without source change: still counted 1 via finish.
		rep, err = Run(ctx, held, cfg, []source.Source{src}, bumped)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 1 {
			t.Fatalf("Run 4: rep=%+v err=%v, want MainGoneLeftOut=1", rep, err)
		}

		// Rebuild while left out: still not found, no placeholder row, and next collect counts 1.
		if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
			t.Fatalf("rebuild.Run: %v", err)
		}
		if hits := findHits(t, dataDir, "helperonlytoken"); hits != 0 {
			t.Fatalf("after rebuild hits = %d, want 0", hits)
		}
		rep, err = Run(ctx, held, cfg, []source.Source{src}, bumped)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 1 {
			t.Fatalf("Run 5 (after rebuild): rep=%+v err=%v, want MainGoneLeftOut=1", rep, err)
		}

		// 3. Undo folder and delete source file: recovers from raw copy after one collect.
		if err := leaveout.Undo(ctx, held, dataDir, otherDir); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(subPath); err != nil {
			t.Fatal(err)
		}
		rep, err = Run(ctx, held, cfg, []source.Source{src}, bumped)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 0 {
			t.Fatalf("Run 6 (after undo): rep=%+v err=%v, want MainGoneLeftOut=0", rep, err)
		}
		if hits := findHits(t, dataDir, "helperonlytoken"); hits != 1 {
			t.Fatalf("after undo hits = %d, want 1", hits)
		}
	})

	t.Run("rebuild_marker_after_helper_then_collect", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		srcRoot := filepath.Join(root, "claude")
		helperDir := filepath.Join(root, "helper")
		markedDir := filepath.Join(root, "marked")
		for _, d := range []string{helperDir, markedDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		src := claude.New("claude", srcRoot, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		// Initialize collect.json rules fingerprint before copying so the collect
		// after rebuild relies on finish's recheck rather than r.rules rebuilding.
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("init Run: rep=%+v err=%v", rep, err)
		}

		a1Time := now.Add(time.Minute)
		writeFileAt(t, filepath.Join(srcRoot, "-proj", "a1", "subagents", "agent-a.jsonl"),
			claudeLine("user", helperDir, "rebuildlatermarkerword"), a1Time)
		writeFileAt(t, filepath.Join(srcRoot, "-proj", "z1.jsonl"),
			claudeLine("user", markedDir, "markedlaterword"), now)

		items, err := src.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		identity := func(b []byte) ([]byte, error) { return b, nil }
		for _, it := range items {
			if _, err := raw.Copy(ctx, held, dataDir, src, it, identity); err != nil {
				t.Fatalf("raw.Copy(%s): %v", it.ID, err)
			}
		}
		rawItems, err := raw.List(ctx, dataDir)
		if err != nil || len(rawItems) != 2 || rawItems[0].ID.String() != "claude:a1" || rawItems[1].ID.String() != "claude:z1" {
			t.Fatalf("raw.List = %+v (err=%v), want [claude:a1, claude:z1]", rawItems, err)
		}
		if list, err := leaveout.List(ctx, dataDir); err != nil || len(list) != 0 {
			t.Fatalf("leaveout.List before rebuild = %v (err=%v), want empty", list, err)
		}

		// Place marker by hand in markedDir while left-out.json is still empty.
		writeFile(t, filepath.Join(markedDir, leaveout.MarkerName), "")
		if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
			t.Fatalf("rebuild.Run: %v", err)
		}

		list, err := leaveout.List(ctx, dataDir)
		if err != nil {
			t.Fatal(err)
		}
		foundMarked := false
		for _, d := range list {
			if d == markedDir {
				foundMarked = true
			}
		}
		if !foundMarked {
			t.Fatalf("leaveout.List after rebuild = %v, want %s", list, markedDir)
		}
		if hits := findHits(t, dataDir, "rebuildlatermarkerword"); hits != 0 {
			t.Fatalf("after rebuild hits = %d, want 0", hits)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 0 {
			t.Fatalf("after rebuild recent = %v, want empty", ids)
		}

		// Next collect removes the helper session from the index and counts 1.
		rep, err := Run(ctx, held, cfg, []source.Source{src}, a1Time)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 1 {
			t.Fatalf("collect after rebuild: rep=%+v err=%v, want MainGoneLeftOut=1", rep, err)
		}
		db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		for _, q := range []string{
			`SELECT count(*) FROM sessions WHERE id LIKE 'claude:a1%'`,
			`SELECT count(*) FROM turns WHERE session_id LIKE 'claude:a1%'`,
		} {
			var n int
			if err := db.SQL().QueryRow(q).Scan(&n); err != nil || n != 0 {
				t.Fatalf("query %q = %d (err=%v), want 0", q, n, err)
			}
		}
		if hits := findHits(t, dataDir, "rebuildlatermarkerword"); hits != 0 {
			t.Fatalf("after collect hits = %d, want 0", hits)
		}
	})

	t.Run("helper_own_folder_left_out_not_counted", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		srcRoot := filepath.Join(root, "claude")
		helperDir := filepath.Join(root, "helper")
		if err := os.MkdirAll(helperDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(srcRoot, "-proj", "s1", "subagents", "agent-a.jsonl"),
			claudeLine("user", helperDir, "ownfolderleftout"), now)
		src := claude.New("claude", srcRoot, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)
		if err := leaveout.Add(ctx, held, dataDir, helperDir); err != nil {
			t.Fatal(err)
		}
		rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil || len(rep.Failed) != 0 || rep.MainGoneLeftOut != 0 {
			t.Fatalf("Run: rep=%+v err=%v, want MainGoneLeftOut=0", rep, err)
		}
	})

	t.Run("hasTurns_ignores_same_source_job_with_parent", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		held := takeLock(t, dataDir)
		db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		parentID := core.SessionID{Source: "runs", Native: "empty-parent"}
		if err := db.WriteSession(ctx, held, core.Session{
			ID: parentID, Engine: "e", Cwd: "/w", Cwds: []string{"/w"}, Kind: core.KindJob,
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.WriteSession(ctx, held, core.Session{
			ID: core.SessionID{Source: "runs", Native: "child-job"}, Engine: "e", Parent: parentID.String(),
			Cwd: "/w", Cwds: []string{"/w"}, Kind: core.KindJob,
			Turns: []core.Turn{{Seq: 1, Time: now, Role: core.RoleUser, Text: "child turn"}},
		}); err != nil {
			t.Fatal(err)
		}
		r := &run{db: db}
		if r.hasTurns(ctx, parentID) {
			t.Fatalf("hasTurns(%s) = true, want false when only a non-subagent names it as parent", parentID)
		}
		if err := db.WriteSession(ctx, held, core.Session{
			ID: core.SessionID{Source: "runs", Native: "real-sub"}, Engine: "e", Parent: parentID.String(),
			Cwd: "/w", Cwds: []string{"/w"}, Kind: core.KindSubagent,
			Turns: []core.Turn{{Seq: 1, Time: now, Role: core.RoleUser, Text: "sub turn"}},
		}); err != nil {
			t.Fatal(err)
		}
		if !r.hasTurns(ctx, parentID) {
			t.Fatalf("hasTurns(%s) = false, want true when a same-source subagent has turns", parentID)
		}
	})
}
