package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/search"
	"xs/internal/source"
	"xs/internal/source/claude"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func checkNoSecretAnywhere(t *testing.T, dataDir, key string) {
	t.Helper()
	testkit.NoSecretIn(t, dataDir, key)
	items, err := raw.List(context.Background(), dataDir)
	if err != nil {
		t.Fatalf("raw.List: %v", err)
	}
	for _, it := range items {
		if strings.Contains(readAllRawBytes(t, dataDir, it.ID), key) {
			t.Fatalf("key found in unpacked raw copy of %s", it.ID)
		}
	}
}

func readMemoryFile(t *testing.T, dataDir string) memory {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dataDir, memoryFile))
	if err != nil {
		t.Fatalf("read collect.json: %v", err)
	}
	var m memory
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal collect.json: %v", err)
	}
	return m
}

func TestRescrubSecretPurgedAndLeftoverGuard(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	needle := "madeup-rescrub-key-55119933"
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)

	setup := func(t *testing.T) (string, string, string, string, string, config.Config, *lock.Held, *fake.Source, memory) {
		t.Helper()
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		workDir := filepath.Join(root, "work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		src := fake.New("src", false)
		if err := src.AddSessions("plain", now, makeSession("src", "plain", workDir, "hello "+needle, now)); err != nil {
			t.Fatal(err)
		}
		if err := src.AddSessions("packed", oldTime, makeSession("src", "packed", workDir, "old "+needle, oldTime)); err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}
		oldMem := readMemoryFile(t, dataDir)
		tmpLeft := filepath.Join(dataDir, fsx.TempPrefix+"leftover")
		writeFile(t, tmpLeft, needle)
		secretFile := filepath.Join(root, "secrets.txt")
		writeFile(t, secretFile, needle+"\n")
		cfg.SecretFiles = []string{secretFile}
		return root, dataDir, workDir, tmpLeft, secretFile, cfg, held, src, oldMem
	}

	t.Run("normal_purge", func(t *testing.T) {
		_, dataDir, _, tmpLeft, _, cfg, held, src, oldMem := setup(t)
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("Run: err=%v failed=%v", err, rep.Failed)
		}
		checkNoSecretAnywhere(t, dataDir, needle)
		if _, err := os.Stat(tmpLeft); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("leftover %s still exists (err=%v)", tmpLeft, err)
		}
		if got := readMemoryFile(t, dataDir); bytes.Equal(got.Rules, oldMem.Rules) {
			t.Fatal("fingerprint did not update after clean rescrub")
		}
	})

	t.Run("undeletable_leftover", func(t *testing.T) {
		_, dataDir, _, _, _, cfg, held, src, oldMem := setup(t)
		lockedDir := filepath.Join(dataDir, "locked")
		writeFile(t, filepath.Join(lockedDir, fsx.TempPrefix+"stuck"), needle)
		if err := os.Chmod(lockedDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o700) })
		if _, err := Run(ctx, held, cfg, []source.Source{src}, now); err == nil {
			t.Fatal("Run with undeletable leftover succeeded, want error")
		}
		if got := readMemoryFile(t, dataDir); !bytes.Equal(got.Rules, oldMem.Rules) {
			t.Fatal("fingerprint was saved despite leftover file")
		}
	})

	t.Run("stop_before_swap_recovery", func(t *testing.T) {
		_, dataDir, _, tmpLeft, _, cfg, held, src, oldMem := setup(t)
		stopErr := errors.New("stop-rewrite")
		r := &run{held: held, cfg: cfg, sources: []source.Source{src}, after: func(stage string) error {
			if stage == "rewrite" {
				return stopErr
			}
			return nil
		}}
		if _, err := r.all(ctx, now); !errors.Is(err, stopErr) {
			t.Fatalf("stop Run: err=%v, want %v", err, stopErr)
		}
		idxBytes, err := os.ReadFile(filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatalf("read index.db: %v", err)
		}
		if !bytes.Contains(idxBytes, []byte(needle)) {
			t.Fatal("expected needle to still be present in index.db after stop before swap")
		}
		if _, err := os.Stat(tmpLeft); err != nil {
			t.Fatalf("expected leftover %s to still exist after stop before swap: %v", tmpLeft, err)
		}
		if got := readMemoryFile(t, dataDir); !bytes.Equal(got.Rules, oldMem.Rules) {
			t.Fatal("fingerprint changed despite stop before swap")
		}
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("recovery Run: err=%v failed=%v", err, rep.Failed)
		}
		checkNoSecretAnywhere(t, dataDir, needle)
		if _, err := os.Stat(tmpLeft); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("leftover %s still exists (err=%v)", tmpLeft, err)
		}
		if got := readMemoryFile(t, dataDir); bytes.Equal(got.Rules, oldMem.Rules) {
			t.Fatal("fingerprint did not update after recovery rescrub")
		}
	})

	t.Run("note_secret_folder_becomes_unplaced", func(t *testing.T) {
		root, dataDir, _, _, secretFile, cfg, held, src, _ := setup(t)
		dirKey := "madeup-notekey-33881122"
		privDir := filepath.Join(root, "priv-"+dirKey)
		if err := os.MkdirAll(privDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(privDir, ".xs-leave-out"), "")
		noteID := core.SessionID{Source: "src", Native: "plain"}
		if err := raw.Note(ctx, held, dataDir, noteID, &raw.Placement{Cwds: []string{privDir}}); err != nil {
			t.Fatal(err)
		}
		if err := src.AddSessions("plain", now.Add(time.Minute), makeSession("src", "plain", privDir, "hello "+needle, now.Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
		writeFile(t, secretFile, "K1="+needle+"\nK2="+dirKey+"\n")
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("note rescrub Run: err=%v failed=%v", err, rep.Failed)
		}
		if nst, err := raw.LoadState(ctx, dataDir, noteID); err != nil || nst.LeftOut == nil || !nst.LeftOut.Unplaced || len(nst.LeftOut.Cwds) != 0 {
			t.Fatalf("LeftOut after rescrub = %+v (err=%v), want Unplaced with no cwds", nst.LeftOut, err)
		}
		checkNoKeyExceptLeftOut(t, dataDir, dirKey)
	})
}

func TestRescrubRedoSessionUpdatedBeforeRepair(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	needle := "madeup-redo-key-66224488"
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)

	setupFailedRescrub := func(t *testing.T) (string, string, string, config.Config, *lock.Held, *fake.Source, string, []byte) {
		t.Helper()
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		workDir := filepath.Join(root, "work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		src := fake.New("src", false)
		if err := src.AddSessions("s1", oldTime, makeSession("src", "s1", workDir, "old "+needle, oldTime)); err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
		}
		zstPath := filepath.Join(dataDir, "raw", "src", "s1.json.zst")
		bak, err := os.ReadFile(zstPath)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, zstPath, "corrupt-zst")
		secretFile := filepath.Join(root, "secrets.txt")
		writeFile(t, secretFile, needle+"\n")
		cfg.SecretFiles = []string{secretFile}
		rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil {
			t.Fatalf("failed rescrub Run fatal: %v", err)
		}
		if rep.Failed["src: copies not scrubbed again"] != 1 {
			t.Fatalf("Failed = %+v, want 'src: copies not scrubbed again' = 1", rep.Failed)
		}
		if !readMemoryFile(t, dataDir).Redo["src:s1"] {
			t.Fatalf("collect.json Redo = %+v, want src:s1 = true", readMemoryFile(t, dataDir).Redo)
		}
		return root, dataDir, workDir, cfg, held, src, zstPath, bak
	}

	t.Run("moved_to_marked_folder", func(t *testing.T) {
		root, dataDir, _, cfg, held, src, zstPath, bak := setupFailedRescrub(t)
		if err := os.WriteFile(zstPath, bak, 0o600); err != nil {
			t.Fatal(err)
		}
		privDir := filepath.Join(root, "priv-redo")
		if err := os.MkdirAll(privDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(privDir, ".xs-leave-out"), "")
		if err := src.AddSessions("s1", now, makeSession("src", "s1", privDir, "privnewturn", now)); err != nil {
			t.Fatal(err)
		}
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("repair Run: err=%v failed=%v", err, rep.Failed)
		}
		if ids := recentIDs(t, dataDir); len(ids) != 0 {
			t.Fatalf("Recent after repair = %v, want empty (moved session stayed visible)", ids)
		}
		if strings.Contains(readAllRawBytes(t, dataDir, core.SessionID{Source: "src", Native: "s1"}), "privnewturn") {
			t.Fatal("privnewturn was copied into raw/")
		}
		checkNoSecretAnywhere(t, dataDir, needle)
		if redo := readMemoryFile(t, dataDir).Redo; len(redo) != 0 {
			t.Fatalf("collect.json Redo = %+v, want empty", redo)
		}
	})

	t.Run("grew_in_work_dir", func(t *testing.T) {
		_, dataDir, workDir, cfg, held, src, zstPath, bak := setupFailedRescrub(t)
		if err := os.WriteFile(zstPath, bak, 0o600); err != nil {
			t.Fatal(err)
		}
		grown := makeSession("src", "s1", workDir, "old "+needle, oldTime)
		grown.Turns = append(grown.Turns, core.Turn{Seq: 2, Time: now, Role: core.RoleAssistant, Cwd: workDir, Text: "repairedgrowthtoken " + needle})
		grown.Ended = now
		if err := src.AddSessions("s1", now, grown); err != nil {
			t.Fatal(err)
		}
		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("repair Run: err=%v failed=%v", err, rep.Failed)
		}
		db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		res, err := search.Find(ctx, db, dataDir, "repairedgrowthtoken", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "src"}}), 5, leaveout.Markers(nil))
		if err != nil || len(res.Hits) != 1 {
			t.Fatalf("Find(repairedgrowthtoken) hits=%d err=%v, want 1", len(res.Hits), err)
		}
		checkNoSecretAnywhere(t, dataDir, needle)
		if redo := readMemoryFile(t, dataDir).Redo; len(redo) != 0 {
			t.Fatalf("collect.json Redo = %+v, want empty", redo)
		}
	})
}

func TestRescrubDamagedZstRetryAndRedaction(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	workDir := filepath.Join(root, "work")
	privDir := filepath.Join(root, "priv-secret-folder")
	for _, d := range []string{workDir, privDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	needle := "madeup-damaged-key-77442211"
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-10 * 24 * time.Hour)

	src := fake.New("src", false)
	for _, tc := range []struct {
		native string
		ts     time.Time
	}{{"good", now}, {"badnorm", oldTime}, {"badpriv", oldTime}} {
		if err := src.AddSessions(tc.native, tc.ts, makeSession("src", tc.native, workDir, tc.native+" "+needle, tc.ts)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)
	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
	}

	writeFile(t, filepath.Join(privDir, ".xs-leave-out"), "")
	t2 := oldTime.Add(time.Minute)
	if err := src.AddSessions("badpriv", t2, makeSession("src", "badpriv", privDir, "badpriv "+needle, t2)); err != nil {
		t.Fatal(err)
	}
	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("move priv Run: err=%v failed=%v", err, rep.Failed)
	}
	if err := raw.Pack(ctx, held, dataDir, core.SessionID{Source: "src", Native: "badpriv"}); err != nil {
		t.Fatal(err)
	}

	normZst := filepath.Join(dataDir, "raw", "src", "badnorm.json.zst")
	privZst := filepath.Join(dataDir, "raw", "src", "badpriv.json.zst")
	normBak, err := os.ReadFile(normZst)
	if err != nil {
		t.Fatal(err)
	}
	privBak, err := os.ReadFile(privZst)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, normZst, "corrupt-zst")
	writeFile(t, privZst, "corrupt-zst")

	secretFile := filepath.Join(root, "secrets.txt")
	writeFile(t, secretFile, needle+"\n")
	cfg.SecretFiles = []string{secretFile}

	checkFailed := func(label string, failed map[string]int) {
		t.Helper()
		if failed["src: copies not scrubbed again"] != 2 {
			t.Errorf("%s Failed = %+v, want 'src: copies not scrubbed again' = 2", label, failed)
		}
		for k := range failed {
			for _, forbidden := range []string{"badnorm", "badpriv", privDir, workDir, ".zst", "left out", "forgotten"} {
				if strings.Contains(strings.ToLower(k), strings.ToLower(forbidden)) {
					t.Errorf("%s Failed key leaked %q: %q", label, forbidden, k)
				}
			}
		}
	}

	rep1, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil {
		t.Fatalf("rescrub Run fatal: %v", err)
	}
	checkFailed("rescrub", rep1.Failed)
	if strings.Contains(readAllRawBytes(t, dataDir, core.SessionID{Source: "src", Native: "good"}), needle) {
		t.Fatal("good session was not rewritten")
	}

	rep2, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil {
		t.Fatalf("retry Run fatal: %v", err)
	}
	checkFailed("retry", rep2.Failed)

	if err := os.WriteFile(normZst, normBak, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privZst, privBak, 0o600); err != nil {
		t.Fatal(err)
	}
	rep3, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil || len(rep3.Failed) != 0 {
		t.Fatalf("repaired Run: err=%v failed=%v", err, rep3.Failed)
	}
	checkNoSecretAnywhere(t, dataDir, needle)
	if ids := recentIDs(t, dataDir); len(ids) != 2 {
		t.Fatalf("Recent after repair = %v, want good and badnorm (badpriv hidden)", ids)
	}
}

func TestRescrubVersionSecretsAndPartial(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	src := fake.New("src", false)
	if err := src.AddSessions("s1", now, makeSession("src", "s1", workDir, "word", now)); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)
	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
	}

	runHook := func() bool {
		t.Helper()
		rewrote := false
		r := &run{held: held, cfg: cfg, sources: []source.Source{src}, after: func(stage string) error {
			if stage == "rewrite" {
				rewrote = true
			}
			return nil
		}}
		if _, err := r.all(ctx, now); err != nil {
			t.Fatalf("run: %v", err)
		}
		return rewrote
	}

	// Same secrets and version: no rewrite.
	if runHook() {
		t.Fatal("unchanged rules triggered a rewrite")
	}

	// Different version (simulated by replacing fingerprint with version+1): must rewrite.
	m := readMemoryFile(t, dataDir)
	fp, err := fingerprint(nil, m.Salt, 999)
	if err != nil {
		t.Fatal(err)
	}
	m.Rules = fp
	writeFile(t, filepath.Join(dataDir, memoryFile), mustJSON(t, m))
	if !runHook() {
		t.Fatal("different version did not trigger a rewrite")
	}

	// Different secrets: must rewrite.
	secretFile := filepath.Join(root, "secrets.txt")
	writeFile(t, secretFile, "madeup-new-key-99887766\n")
	cfg.SecretFiles = []string{secretFile}
	if !runHook() {
		t.Fatal("different secrets did not trigger a rewrite")
	}

	// Partial true -> complete raw.List: must rewrite.
	m = readMemoryFile(t, dataDir)
	m.Partial = true
	writeFile(t, filepath.Join(dataDir, memoryFile), mustJSON(t, m))
	if !runHook() {
		t.Fatal("partial->complete transition did not trigger a rewrite")
	}
	if got := readMemoryFile(t, dataDir); got.Partial {
		t.Fatal("Partial remained true after complete run")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRescrubLeftOutFolderNamedWithSecretStaysHidden(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	folderKey := "madeup-folderkey-44118822"
	projDir := filepath.Join(root, "proj-"+folderKey)
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	src := fake.New("src", false)
	if err := src.AddSessions("s1", now, makeSession("src", "s1", projDir, "sensitive folder session", now)); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)

	// Collect normally: visible in search.Recent.
	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run #1: err=%v failed=%v", err, rep.Failed)
	}
	if ids := recentIDs(t, dataDir); len(ids) != 1 || ids[0] != "src:s1" {
		t.Fatalf("Recent after Run #1 = %v, want [src:s1]", ids)
	}

	// Add folder to leave-out list and run: hidden.
	if err := leaveout.Add(ctx, held, dataDir, projDir); err != nil {
		t.Fatal(err)
	}
	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run #2: err=%v failed=%v", err, rep.Failed)
	}
	if ids := recentIDs(t, dataDir); len(ids) != 0 {
		t.Fatalf("Recent after Run #2 = %v, want empty", ids)
	}

	// Add folderKey to secrets and run: must stay hidden and scrubbed everywhere except left-out.json.
	secretFile := filepath.Join(root, "secrets.txt")
	writeFile(t, secretFile, folderKey+"\n")
	cfg.SecretFiles = []string{secretFile}
	if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
		t.Fatalf("Run #3: err=%v failed=%v", err, rep.Failed)
	}
	if ids := recentIDs(t, dataDir); len(ids) != 0 {
		t.Fatalf("Recent after secret rescrub = %v, want empty (session unhidden!)", ids)
	}
	checkNoKeyExceptLeftOut(t, dataDir, folderKey)
	if strings.Contains(readAllRawBytes(t, dataDir, core.SessionID{Source: "src", Native: "s1"}), folderKey) {
		t.Fatal("folderKey remained in unpacked raw copy")
	}
	if st, err := raw.LoadState(ctx, dataDir, core.SessionID{Source: "src", Native: "s1"}); err != nil || st.LeftOut == nil || !st.LeftOut.Unplaced {
		t.Fatalf("state LeftOut = %+v (err=%v), want Unplaced=true", st.LeftOut, err)
	}
}

type countingSource struct {
	source.Source
	parses int
}

func (c *countingSource) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	c.parses++
	return c.Source.Parse(ctx, it, open)
}

func TestRulesMovedRebuildsWithoutRescrub(t *testing.T) {
	fastPBKDF2(t)
	ctx := context.Background()
	root := testkit.TempDir(t)
	dataDir := filepath.Join(root, "data")
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	c := filepath.Join(root, "c")
	for _, d := range []string{filepath.Join(b, ".git"), filepath.Join(c, ".git")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	base := fake.New("src", false)
	if err := base.AddSessions("s1", now, makeSession("src", "s1", a, "movedruleword", now)); err != nil {
		t.Fatal(err)
	}
	held := takeLock(t, dataDir)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}

	runWith := func(moved []config.Move, expectRewrite bool) (parses int, rewrote bool, err error) {
		t.Helper()
		cfg.Moved = moved
		cs := &countingSource{
			Source: source.WithMoved(base, func(dir string) []string { return config.Follow(moved, dir) }),
		}
		r := &run{
			held:    held,
			cfg:     cfg,
			sources: []source.Source{cs},
			after: func(stage string) error {
				if stage == "rewrite" {
					rewrote = true
				}
				return nil
			},
		}
		_, err = r.all(ctx, now)
		if !expectRewrite && rewrote {
			t.Errorf("unexpected copy rewrite")
		}
		return cs.parses, rewrote, err
	}

	idxFile := filepath.Join(dataDir, index.FileName)
	statIndex := func() os.FileInfo {
		t.Helper()
		fi, err := os.Stat(idxFile)
		if err != nil {
			t.Fatalf("stat index.db: %v", err)
		}
		return fi
	}

	// Initial run with nil moved.
	if _, _, err := runWith(nil, true); err != nil {
		t.Fatalf("initial run: %v", err)
	}
	fi1 := statIndex()

	// Empty slice matches nil (no rebuild).
	if parses, _, err := runWith([]config.Move{}, false); err != nil || parses != 0 {
		t.Fatalf("empty moved run: parses=%d err=%v, want 0, nil", parses, err)
	}
	if !os.SameFile(fi1, statIndex()) {
		t.Fatal("empty moved triggered index rebuild")
	}

	// Explicit "moved": [] in collect.json matches nil (no rebuild).
	m := readMemoryFile(t, dataDir)
	rawMem := mustJSON(t, map[string]any{"salt": m.Salt, "rules": m.Rules, "moved": []config.Move{}, "redo": m.Redo})
	writeFile(t, filepath.Join(dataDir, memoryFile), rawMem)
	if parses, _, err := runWith(nil, false); err != nil || parses != 0 {
		t.Fatalf("explicit empty moved run: parses=%d err=%v, want 0, nil", parses, err)
	}
	if !os.SameFile(fi1, statIndex()) {
		t.Fatal("explicit empty moved triggered index rebuild")
	}

	// Change moved to a -> b: rebuilds without rewriting copies, saves moved.
	m1 := []config.Move{{Old: a, New: b}}
	if parses, _, err := runWith(m1, false); err != nil || parses == 0 {
		t.Fatalf("moved m1 run: parses=%d err=%v, want >0, nil", parses, err)
	}
	fi2 := statIndex()
	if os.SameFile(fi1, fi2) {
		t.Fatal("moved m1 did not rebuild index.db")
	}
	if got := readMemoryFile(t, dataDir).Moved; !reflect.DeepEqual(got, m1) {
		t.Fatalf("saved moved = %+v, want %+v", got, m1)
	}

	// Same moved list: no rebuild.
	if parses, _, err := runWith(m1, false); err != nil || parses != 0 {
		t.Fatalf("repeat m1 run: parses=%d err=%v, want 0, nil", parses, err)
	}
	if !os.SameFile(fi2, statIndex()) {
		t.Fatal("repeat m1 triggered index rebuild")
	}

	// Change moved to a -> c, but block rebuild.Run by placing a directory at index.db.new.
	m2 := []config.Move{{Old: a, New: c}}
	blocker := idxFile + ".new"
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runWith(m2, false); err == nil {
		t.Fatal("expected error when rebuild fails, got nil")
	}
	if got := readMemoryFile(t, dataDir).Moved; !reflect.DeepEqual(got, m1) {
		t.Fatalf("moved after failed rebuild = %+v, want old %+v", got, m1)
	}

	// Unblock and retry: rebuild succeeds and saves m2.
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if parses, _, err := runWith(m2, false); err != nil || parses == 0 {
		t.Fatalf("retry m2 run: parses=%d err=%v, want >0, nil", parses, err)
	}
	if got := readMemoryFile(t, dataDir).Moved; !reflect.DeepEqual(got, m2) {
		t.Fatalf("saved moved after retry = %+v, want %+v", got, m2)
	}
	db, err := index.OpenRead(ctx, idxFile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var room string
	if err := db.SQL().QueryRowContext(ctx, `SELECT room FROM sessions WHERE id = 'src:s1'`).Scan(&room); err != nil {
		t.Fatal(err)
	}
	if room != c {
		t.Fatalf("session room = %q, want %q", room, c)
	}
}

func TestRewriteMainGoneUsesThreeValuedJudge(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	for _, withList := range []bool{false, true} {
		name := "empty_list"
		if withList {
			name = "non_empty_list"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			srcRoot := filepath.Join(root, "claude")
			dirKey := "madeup-rewrite-key-773311"
			secretDir := filepath.Join(root, "proj-"+dirKey)
			otherDir := filepath.Join(root, "other")
			for _, d := range []string{secretDir, otherDir} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			secretFile := filepath.Join(root, "secrets.txt")
			writeFile(t, secretFile, dirKey+"\n")
			writeFileAt(t, filepath.Join(srcRoot, "-proj", "s1", "subagents", "agent-a.jsonl"),
				claudeLine("user", secretDir, "helper with secret folder"), now)

			src := claude.New("claude", srcRoot, false)
			cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
			held := takeLock(t, dataDir)
			if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
				t.Fatalf("initial Run: err=%v failed=%v", err, rep.Failed)
			}
			if withList {
				if err := leaveout.Add(ctx, held, dataDir, otherDir); err != nil {
					t.Fatal(err)
				}
			}
			cfg.SecretFiles = []string{secretFile}
			if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
				t.Fatalf("rescrub Run: err=%v failed=%v", err, rep.Failed)
			}
			s1ID := core.SessionID{Source: "claude", Native: "s1"}
			st, err := raw.LoadState(ctx, dataDir, s1ID)
			if err != nil {
				t.Fatal(err)
			}
			if withList {
				if st.LeftOut == nil || !st.LeftOut.Unplaced {
					t.Fatalf("with non-empty list, LeftOut = %+v, want Unplaced=true", st.LeftOut)
				}
			} else if st.LeftOut != nil {
				t.Fatalf("with empty list, LeftOut = %+v, want nil", st.LeftOut)
			}
		})
	}
}
