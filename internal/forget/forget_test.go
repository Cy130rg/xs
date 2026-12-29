package forget

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

func fakeFile(rel string) source.File { return source.File{Rel: rel} }

func stateFilePath(dataDir string, id core.SessionID) string {
	sum := sha256.Sum256([]byte(id.String()))
	return filepath.Join(dataDir, "state", hex.EncodeToString(sum[:])+".json")
}

func openFixture(t *testing.T) (string, *lock.Held, *index.DB) {
	t.Helper()
	dataDir := t.TempDir()
	held, err := lock.Take(context.Background(), dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	t.Cleanup(func() { _ = held.Release() })

	db, err := index.Open(context.Background(), filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return dataDir, held, db
}

func identityScrub(b []byte) ([]byte, error) { return b, nil }

func copyRaw(t *testing.T, held *lock.Held, dataDir, sourceName, native string, ts time.Time, files map[string][]byte) {
	t.Helper()
	src := fake.New(sourceName, false)
	src.AddRaw(native, ts, files)
	items, err := src.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("src.List: %v len=%d", err, len(items))
	}
	if _, err := raw.Copy(context.Background(), held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("raw.Copy(%s:%s): %v", sourceName, native, err)
	}
}

func buildEraseFixture(t *testing.T, packed bool) (dataDir string, held *lock.Held, db *index.DB, targetID core.SessionID, others []core.SessionID, phrase, rareWord string) {
	t.Helper()
	ctx := context.Background()
	dataDir = t.TempDir()
	var err error
	held, err = lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	t.Cleanup(func() { _ = held.Release() })

	db, err = index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}

	ts := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	phrase = "velvet compass lantern"
	rareWord = "xylophonium"
	targetID = core.SessionID{Source: "claude", Native: "target-sess"}
	subID := core.SessionID{Source: "claude", Native: "target-sess.subagents.agent-1"}

	// Create 3,000 turns across 10 other sessions.
	for i := 0; i < 10; i++ {
		oid := core.SessionID{Source: "claude", Native: fmt.Sprintf("other-%02d", i)}
		others = append(others, oid)
		turns := make([]core.Turn, 300)
		var buf strings.Builder
		for j := 0; j < 300; j++ {
			txt := fmt.Sprintf("keep-session-%02d turn-%03d ordinary text", i, j)
			turns[j] = core.Turn{Seq: j + 1, Time: ts.Add(time.Duration(j) * time.Second), Role: core.RoleUser, Text: txt}
			fmt.Fprintf(&buf, "{\"type\":\"user\",\"text\":\"%s\"}\n", txt)
		}
		copyRaw(t, held, dataDir, oid.Source, oid.Native, ts, map[string][]byte{
			"proj-other/" + oid.Native + ".jsonl": []byte(buf.String()),
		})
		if err := db.WriteSession(ctx, held, core.Session{
			ID:     oid,
			Engine: "claude",
			Room:   "/workspace/other",
			Cwd:    "/workspace/other",
			Title:  fmt.Sprintf("Other session %02d", i),
			Kind:   core.KindConversation,
			Cwds:   []string{"/workspace/other"},
			Turns:  turns,
		}); err != nil {
			t.Fatalf("WriteSession(%s): %v", oid, err)
		}
	}

	// Build target session with initial raw copy then rewrite to create .prev-1.
	oldMain := fmt.Sprintf("{\"type\":\"user\",\"text\":\"previous %s %s\"}\n", phrase, rareWord)
	subText := fmt.Sprintf("{\"type\":\"assistant\",\"text\":\"subagent %s %s\"}\n", phrase, rareWord)
	metaText := fmt.Sprintf(`{"description":"meta %s %s"}`, phrase, rareWord)
	toolText := fmt.Sprintf("tool result %s %s", phrase, rareWord)
	targetFiles := map[string][]byte{
		"proj-target/target-sess.jsonl":                       []byte(oldMain),
		"proj-target/target-sess/subagents/agent-1.jsonl":     []byte(subText),
		"proj-target/target-sess/subagents/agent-1.meta.json": []byte(metaText),
		"proj-target/target-sess/tool-results/r1.txt":         []byte(toolText),
	}
	copyRaw(t, held, dataDir, targetID.Source, targetID.Native, ts, targetFiles)

	var newMain strings.Builder
	targetTurns := make([]core.Turn, 30)
	for j := 0; j < 30; j++ {
		role := core.RoleUser
		if j == 5 {
			role = core.RoleToolResult
		}
		txt := fmt.Sprintf("turn %d contains %s and %s", j, phrase, rareWord)
		targetTurns[j] = core.Turn{Seq: j + 1, Time: ts.Add(time.Duration(j) * time.Second), Role: role, Text: txt}
		fmt.Fprintf(&newMain, "{\"type\":\"user\",\"text\":\"%s\"}\n", txt)
	}
	targetFiles["proj-target/target-sess.jsonl"] = []byte(newMain.String())
	copyRaw(t, held, dataDir, targetID.Source, targetID.Native, ts.Add(time.Minute), targetFiles)

	if packed {
		if err := raw.Pack(ctx, held, dataDir, targetID); err != nil {
			t.Fatalf("raw.Pack(%s): %v", targetID, err)
		}
	}

	if err := db.WriteSession(ctx, held, core.Session{
		ID:     targetID,
		Engine: "claude",
		Room:   "/workspace/target",
		Cwd:    "/workspace/target",
		Title:  fmt.Sprintf("Title %s %s", phrase, rareWord),
		Kind:   core.KindConversation,
		Cwds:   []string{"/workspace/target"},
		Turns:  targetTurns,
	}); err != nil {
		t.Fatalf("WriteSession(target): %v", err)
	}
	if err := db.WriteSession(ctx, held, core.Session{
		ID:     subID,
		Engine: "claude",
		Room:   "/workspace/target",
		Cwd:    "/workspace/target",
		Title:  fmt.Sprintf("Sub %s %s", phrase, rareWord),
		Parent: targetID.String(),
		Kind:   core.KindSubagent,
		Cwds:   []string{"/workspace/target"},
		Turns:  []core.Turn{{Seq: 1, Time: ts, Role: core.RoleAssistant, Text: subText}},
	}); err != nil {
		t.Fatalf("WriteSession(sub): %v", err)
	}

	// Leftover temporary file inside the target session's raw folder.
	leftoverPath := filepath.Join(dataDir, "raw", "claude", "proj-target", "target-sess", fsx.TempPrefix+"target-12345678")
	if err := os.WriteFile(leftoverPath, []byte(phrase+" "+rareWord), 0o600); err != nil {
		t.Fatalf("write leftover: %v", err)
	}

	// Second index file (e.g. from an interrupted rebuild).
	newIdxPath := filepath.Join(dataDir, index.FileName+".new")
	newDB, err := index.Open(ctx, newIdxPath)
	if err != nil {
		t.Fatalf("index.Open(.new): %v", err)
	}
	if err := newDB.WriteSession(ctx, held, core.Session{
		ID:     targetID,
		Engine: "claude",
		Cwd:    "/workspace/target",
		Title:  "NewIdx " + phrase,
		Kind:   core.KindConversation,
		Cwds:   []string{"/workspace/target"},
		Turns:  targetTurns,
	}); err != nil {
		t.Fatalf("WriteSession(.new): %v", err)
	}
	if err := newDB.Close(); err != nil {
		t.Fatalf("newDB.Close: %v", err)
	}

	return dataDir, held, db, targetID, others, phrase, rareWord
}

func TestEraseSession(t *testing.T) {
	for _, tc := range []struct {
		name   string
		packed bool
	}{
		{"plain", false},
		{"packed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dataDir, held, db, targetID, others, phrase, rareWord := buildEraseFixture(t, tc.packed)

			prevPath := filepath.Join(dataDir, "raw", "claude", "proj-target", "target-sess.jsonl.prev-1")
			if tc.packed {
				prevPath += ".zst"
			}
			if _, err := os.Stat(prevPath); err != nil {
				t.Fatalf("expected %s to exist before Session: %v", prevPath, err)
			}
			statePath := stateFilePath(dataDir, targetID)
			if _, err := os.Stat(statePath); err != nil {
				t.Fatalf("expected state file %s to exist before Session: %v", statePath, err)
			}

			if err := Session(ctx, held, dataDir, db, targetID); err != nil {
				t.Fatalf("Session(%s): %v", targetID, err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("db.Close: %v", err)
			}

			testkit.NoSecretIn(t, dataDir, phrase, rareWord)

			for _, absent := range []string{
				filepath.Join(dataDir, "raw", "claude", "proj-target"),
				filepath.Join(dataDir, index.FileName+".new"),
				statePath,
			} {
				if _, err := os.Lstat(absent); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("expected %s removed, err=%v", absent, err)
				}
			}
			rawItems, err := raw.List(ctx, dataDir)
			if err != nil {
				t.Fatalf("raw.List: %v", err)
			}
			for _, it := range rawItems {
				if it.ID == targetID {
					t.Errorf("raw.List still contains %s", targetID)
				}
			}
			if left, err := fsx.Leftovers(dataDir); err != nil || len(left) != 0 {
				t.Errorf("leftovers = %v, err=%v, want empty", left, err)
			}

			// Verify forgotten.json holds only the session ID string.
			rawListBytes, err := os.ReadFile(filepath.Join(dataDir, listFileName))
			if err != nil {
				t.Fatalf("read forgotten.json: %v", err)
			}
			var stored []string
			if err := json.Unmarshal(rawListBytes, &stored); err != nil {
				t.Fatalf("unmarshal forgotten.json: %v", err)
			}
			if !reflect.DeepEqual(stored, []string{targetID.String()}) {
				t.Errorf("forgotten.json = %v, want [%s]", stored, targetID.String())
			}

			// Verify all other sessions and all 3,000 turns remain intact.
			ro, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
			if err != nil {
				t.Fatalf("OpenRead: %v", err)
			}
			defer func() { _ = ro.Close() }()
			var sessCount, turnCount int
			if err := ro.SQL().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessCount); err != nil {
				t.Fatalf("count sessions: %v", err)
			}
			if err := ro.SQL().QueryRow(`SELECT count(*) FROM turns`).Scan(&turnCount); err != nil {
				t.Fatalf("count turns: %v", err)
			}
			if sessCount != len(others) || turnCount != 3000 {
				t.Errorf("remaining sessions=%d turns=%d, want %d and 3000", sessCount, turnCount, len(others))
			}
			for _, oid := range others {
				rc, err := raw.Open(dataDir, oid)(ctx, fakeFile("proj-other/"+oid.Native+".jsonl"))
				if err != nil {
					t.Errorf("raw.Open(%s): %v", oid, err)
					continue
				}
				_ = rc.Close()
			}
		})
	}
}

func TestSessionPreservesJournal(t *testing.T) {
	ctx := context.Background()
	dataDir, held, db := openFixture(t)
	id := core.SessionID{Source: "claude", Native: "j1"}
	if err := db.WriteSession(ctx, held, core.Session{
		ID: id, Engine: "claude", Cwd: "/w/a", Cwds: []string{"/w/a"}, Kind: core.KindConversation,
		Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "hi"}},
	}); err != nil {
		t.Fatalf("WriteSession: %v", err)
	}
	journal := filepath.Join(dataDir, index.FileName+"-journal")
	extra := filepath.Join(dataDir, index.FileName+".new")
	wantJournal := []byte("journal-keep")
	// Plant journal and extra index right after SQLite commits RemoveSession,
	// so SQLite itself does not consume the dummy journal file.
	err := session(ctx, held, dataDir, db, id, func(step string) error {
		if step == "index" {
			if err := os.WriteFile(journal, wantJournal, 0o600); err != nil {
				return err
			}
			return os.WriteFile(extra, []byte("stale-new"), 0o600)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if _, err := os.Lstat(extra); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("index.db.new was not removed: err=%v", err)
	}
	got, err := os.ReadFile(journal)
	if err != nil || !bytes.Equal(got, wantJournal) {
		t.Errorf("index.db-journal = (%q, %v), want (%q, nil)", got, err, wantJournal)
	}
}

func TestSessionStopAtEveryStep(t *testing.T) {
	ctx := context.Background()
	// Discover every emitted step name.
	var steps []string
	{
		dataDir, held, db := openFixture(t)
		id := core.SessionID{Source: "claude", Native: "s-disc"}
		_ = db.WriteSession(ctx, held, core.Session{
			ID: id, Engine: "claude", Cwd: "/w/a", Cwds: []string{"/w/a"}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "disc"}},
		})
		if err := session(ctx, held, dataDir, db, id, func(s string) error {
			steps = append(steps, s)
			return nil
		}); err != nil {
			t.Fatalf("discover steps: %v", err)
		}
	}
	if len(steps) != 5 {
		t.Fatalf("steps = %v, want 5 steps", steps)
	}

	stopErr := errors.New("stopped")
	for _, stopAt := range steps {
		t.Run(stopAt, func(t *testing.T) {
			dataDir, held, db := openFixture(t)
			id := core.SessionID{Source: "claude", Native: "s-retry"}
			const secret = "StepRetrySecretToken"
			copyRaw(t, held, dataDir, id.Source, id.Native, time.Now(), map[string][]byte{
				"proj/s-retry.jsonl": []byte(`{"text":"` + secret + `"}` + "\n"),
			})
			if err := db.WriteSession(ctx, held, core.Session{
				ID: id, Engine: "claude", Cwd: "/w/a", Cwds: []string{"/w/a"}, Kind: core.KindConversation,
				Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: secret}},
			}); err != nil {
				t.Fatalf("WriteSession: %v", err)
			}
			_ = os.WriteFile(filepath.Join(dataDir, fsx.TempPrefix+"left"), []byte(secret), 0o600)
			_ = os.WriteFile(filepath.Join(dataDir, index.FileName+".new"), []byte(secret), 0o600)

			err := session(ctx, held, dataDir, db, id, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("stop at %q: err = %v, want %v", stopAt, err, stopErr)
			}
			// ID must already be on forgotten.json after every single step.
			listed, lerr := List(ctx, dataDir)
			if lerr != nil || !slices.Contains(listed, id) {
				t.Fatalf("after %q: List() = (%v, %v), want %s present", stopAt, listed, lerr, id)
			}
			// Second call completes erasure cleanly.
			if err := Session(ctx, held, dataDir, db, id); err != nil {
				t.Fatalf("retry after %q: %v", stopAt, err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			testkit.NoSecretIn(t, dataDir, secret)
		})
	}
}

func TestDamagedForgottenList(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(t *testing.T, dataDir string) []byte
	}{
		{"bad_json", func(t *testing.T, d string) []byte {
			b := []byte("{broken")
			_ = os.WriteFile(filepath.Join(d, listFileName), b, 0o600)
			return b
		}},
		{"null", func(t *testing.T, d string) []byte {
			b := []byte("null")
			_ = os.WriteFile(filepath.Join(d, listFileName), b, 0o600)
			return b
		}},
		{"trailing_data", func(t *testing.T, d string) []byte {
			b := []byte(`["claude:s1"] {}`)
			_ = os.WriteFile(filepath.Join(d, listFileName), b, 0o600)
			return b
		}},
		{"invalid_id", func(t *testing.T, d string) []byte {
			b := []byte(`["not-an-id"]`)
			_ = os.WriteFile(filepath.Join(d, listFileName), b, 0o600)
			return b
		}},
		{"symlink", func(t *testing.T, d string) []byte {
			target := filepath.Join(t.TempDir(), "real.json")
			_ = os.WriteFile(target, []byte(`[]`), 0o600)
			_ = os.Symlink(target, filepath.Join(d, listFileName))
			return nil
		}},
		{"directory", func(t *testing.T, d string) []byte {
			_ = os.Mkdir(filepath.Join(d, listFileName), 0o700)
			return nil
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, held, db := openFixture(t)
			id := core.SessionID{Source: "claude", Native: "keep"}
			copyRaw(t, held, dataDir, id.Source, id.Native, time.Now(), map[string][]byte{
				"proj/keep.jsonl": []byte(`{"text":"untouched"}` + "\n"),
			})
			if err := db.WriteSession(ctx, held, core.Session{
				ID: id, Engine: "claude", Cwd: "/w/k", Cwds: []string{"/w/k"}, Kind: core.KindConversation,
				Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "untouched"}},
			}); err != nil {
				t.Fatalf("WriteSession: %v", err)
			}
			wantBytes := tc.setup(t, dataDir)

			if _, err := List(ctx, dataDir); err == nil {
				t.Error("List() succeeded on damaged forgotten.json, want error")
			}
			if err := Session(ctx, held, dataDir, db, id); err == nil {
				t.Error("Session() succeeded on damaged forgotten.json, want error")
			}
			if _, err := Folder(ctx, held, dataDir, db, "/w/k"); err == nil {
				t.Error("Folder() succeeded on damaged forgotten.json, want error")
			}
			if wantBytes != nil {
				got, err := os.ReadFile(filepath.Join(dataDir, listFileName))
				if err != nil || !bytes.Equal(got, wantBytes) {
					t.Errorf("forgotten.json changed: got=%q err=%v want=%q", got, err, wantBytes)
				}
			}
			var n int
			if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, id.String()).Scan(&n); err != nil || n != 1 {
				t.Errorf("session count = %d (err=%v), want 1", n, err)
			}
			if _, err := os.Stat(filepath.Join(dataDir, "raw", "claude", "proj", "keep.jsonl")); err != nil {
				t.Errorf("raw file was deleted: %v", err)
			}
		})
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

func TestInFolderTable(t *testing.T) {
	ctx := context.Background()
	_, held, db := openFixture(t)
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}

	dirAB := filepath.Join(root, "a", "b")
	dirABSub := filepath.Join(dirAB, "sub")
	dirABC := filepath.Join(root, "a", "bc")
	dirReal := filepath.Join(root, "real-proj")
	dirLink := filepath.Join(root, "link-proj")
	dirRealTarget := filepath.Join(root, "real-target")
	dirLinkToReal := filepath.Join(root, "link-to-real")
	dirGone := filepath.Join(root, "deleted-proj")
	dirOther := filepath.Join(root, "other")
	for _, d := range []string{dirABSub, dirABC, dirReal, dirRealTarget, dirOther} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.Symlink(dirReal, dirLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.Symlink(dirRealTarget, dirLinkToReal); err != nil {
		t.Fatalf("symlink target: %v", err)
	}

	mainRepo := filepath.Join(root, "wt-main")
	wtDir := filepath.Join(root, "wt-linked")
	if err := os.MkdirAll(mainRepo, 0o700); err != nil {
		t.Fatalf("mkdir mainRepo: %v", err)
	}
	runGit(t, mainRepo, "init", "-b", "main")
	runGit(t, mainRepo, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "init")
	runGit(t, mainRepo, "worktree", "add", wtDir, "-b", "feat")

	addSess := func(source, native, parent string, kind core.Kind, worker bool, cwds ...string) core.SessionID {
		id := core.SessionID{Source: source, Native: native}
		if err := db.WriteSession(ctx, held, core.Session{
			ID: id, Engine: "claude", Parent: parent, Kind: kind, Worker: worker,
			Cwd: cwds[0], Cwds: cwds,
			Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "x"}},
		}); err != nil {
			t.Fatalf("WriteSession(%s): %v", id, err)
		}
		return id
	}

	sExact := addSess("claude", "exact", "", core.KindConversation, false, dirAB)
	sBelow := addSess("claude", "below", "", core.KindConversation, false, dirABSub)
	sSib := addSess("claude", "sib", "", core.KindConversation, false, dirABC)
	sLink := addSess("claude", "via-link", "", core.KindConversation, false, dirLink)
	sReal := addSess("claude", "via-real", "", core.KindConversation, false, dirRealTarget)
	sWT := addSess("claude", "wt", "", core.KindConversation, false, wtDir)
	sGone := addSess("claude", "gone", "", core.KindConversation, false, dirGone)
	sTwo := addSess("claude", "two", "", core.KindConversation, false, dirOther, dirABSub)
	sParent := addSess("claude", "parent", "", core.KindConversation, false, dirOther)
	_ = addSess("claude", "parent.sub", sParent.String(), core.KindSubagent, false, dirAB)
	sNonSubParent := addSess("claude", "nonsub-parent", "", core.KindConversation, false, dirOther)
	sNonSubChild := addSess("claude", "nonsub-child", sNonSubParent.String(), core.KindJob, false, dirAB)
	sWorker := addSess("worker", "job-1", "", core.KindJob, true, dirABSub)

	if _, err := InFolder(ctx, db, "relative/dir"); err == nil {
		t.Error("InFolder accepted relative dir, want error")
	}

	tests := []struct {
		name string
		dir  string
		want []core.SessionID
	}{
		{"ab_tree_excludes_abc_includes_subagent_parent_and_worker", dirAB, []core.SessionID{sBelow, sExact, sNonSubChild, sParent, sTwo, sWorker}},
		{"sibling_abc_only", dirABC, []core.SessionID{sSib}},
		{"real_dir_matches_symlink_session", dirReal, []core.SessionID{sLink}},
		{"symlink_dir_matches_symlink_session", dirLink, []core.SessionID{sLink}},
		{"symlink_dir_matches_real_session", dirLinkToReal, []core.SessionID{sReal}},
		{"real_dir_matches_real_session", dirRealTarget, []core.SessionID{sReal}},
		{"main_repo_matches_worktree_session", mainRepo, []core.SessionID{sWT}},
		{"worktree_dir_matches_worktree_session", wtDir, []core.SessionID{sWT}},
		{"deleted_folder_matches_by_name", dirGone, []core.SessionID{sGone}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := InFolder(ctx, db, tc.dir)
			if err != nil {
				t.Fatalf("InFolder(%s): %v", tc.dir, err)
			}
			slices.SortFunc(tc.want, compareID)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("InFolder(%s) = %v, want %v", tc.dir, got, tc.want)
			}
		})
	}
}

func TestListGuards(t *testing.T) {
	_, err := List(context.Background(), "")
	if err == nil {
		t.Fatal("List(empty dataDir) succeeded, want error")
	}
	if strings.Contains(err.Error(), "%!w") {
		t.Errorf("List(empty dataDir) error malformed: %q", err.Error())
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := List(canceled, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Errorf("List(canceled) = %v, want context.Canceled", err)
	}
}

func TestSessionCrossSourceParentAndSubagentWithoutSameSourceParent(t *testing.T) {
	ctx := context.Background()
	dataDir, held, db := openFixture(t)
	ts := time.Date(2026, 6, 4, 10, 0, 0, 0, time.UTC)
	otherDir := filepath.Join(t.TempDir(), "other")
	workerDir := filepath.Join(t.TempDir(), "worker")

	parentID := core.SessionID{Source: "claude", Native: "parent-1"}
	sameSubID := core.SessionID{Source: "claude", Native: "parent-1.sub"}
	crossChildID := core.SessionID{Source: "worker", Native: "job-9"}
	orphanSubID := core.SessionID{Source: "claude", Native: "orphan-sub"}
	crossFolderID := core.SessionID{Source: "worker", Native: "job-10"}

	seed := func(id core.SessionID, parent string, kind core.Kind, worker bool, cwd string, withRaw bool) {
		if withRaw {
			copyRaw(t, held, dataDir, id.Source, id.Native, ts, map[string][]byte{
				"p/" + id.Native + ".jsonl": []byte(`{"text":"` + id.Native + `"}` + "\n"),
			})
		}
		if err := db.WriteSession(ctx, held, core.Session{
			ID: id, Engine: "claude", Parent: parent, Kind: kind, Worker: worker,
			Cwd: cwd, Cwds: []string{cwd},
			Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: id.Native}},
		}); err != nil {
			t.Fatalf("WriteSession(%s): %v", id, err)
		}
	}

	seed(parentID, "", core.KindConversation, false, otherDir, true)
	seed(sameSubID, parentID.String(), core.KindSubagent, false, otherDir, false)
	sameNonSubID := core.SessionID{Source: "claude", Native: "parent-1-job"}
	seed(sameNonSubID, parentID.String(), core.KindJob, false, otherDir, true)
	seed(crossChildID, parentID.String(), core.KindJob, true, otherDir, true)
	seed(orphanSubID, "", core.KindSubagent, false, otherDir, true)
	seed(crossFolderID, "claude:parent-2", core.KindJob, true, workerDir, true)

	if err := Session(ctx, held, dataDir, db, parentID); err != nil {
		t.Fatalf("Session(parent): %v", err)
	}
	for _, gone := range []core.SessionID{parentID, sameSubID} {
		var n int
		if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, gone.String()).Scan(&n); err != nil || n != 0 {
			t.Errorf("expected %s deleted, count=%d err=%v", gone, n, err)
		}
	}
	// Same-source non-subagent and cross-source worker child stay intact after parent is forgotten.
	for _, kept := range []core.SessionID{sameNonSubID, crossChildID} {
		var n int
		if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, kept.String()).Scan(&n); err != nil || n != 1 {
			t.Fatalf("expected %s intact, count=%d err=%v", kept, n, err)
		}
		if _, err := os.Stat(stateFilePath(dataDir, kept)); err != nil {
			t.Fatalf("expected %s state intact: %v", kept, err)
		}
	}

	// Same-source non-subagent, cross-source child, and orphan subagent can each be forgotten by their own ID.
	if err := Session(ctx, held, dataDir, db, sameNonSubID); err != nil {
		t.Fatalf("Session(sameNonSub): %v", err)
	}
	if err := Session(ctx, held, dataDir, db, crossChildID); err != nil {
		t.Fatalf("Session(crossChild): %v", err)
	}
	if err := Session(ctx, held, dataDir, db, orphanSubID); err != nil {
		t.Fatalf("Session(orphanSub): %v", err)
	}
	for _, gone := range []core.SessionID{sameNonSubID, crossChildID, orphanSubID} {
		var c int
		if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, gone.String()).Scan(&c); err != nil || c != 0 {
			t.Errorf("expected %s deleted, count=%d err=%v", gone, c, err)
		}
		if _, err := os.Lstat(stateFilePath(dataDir, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s state deleted, err=%v", gone, err)
		}
	}
	listed, err := List(ctx, dataDir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, want := range []core.SessionID{parentID, crossChildID, orphanSubID} {
		if !slices.Contains(listed, want) {
			t.Errorf("forgotten list %v missing %s", listed, want)
		}
	}

	// Folder erases cross-source worker child cleanly.
	var n int
	erased, err := Folder(ctx, held, dataDir, db, workerDir)
	if err != nil || erased != 1 {
		t.Fatalf("Folder(workerDir) = (%d, %v), want (1, nil)", erased, err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, crossFolderID.String()).Scan(&n); err != nil || n != 0 {
		t.Errorf("expected %s deleted by Folder, count=%d err=%v", crossFolderID, n, err)
	}
}

func TestSessionRawOnly(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	t.Cleanup(func() { _ = held.Release() })
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}

	rawOnlyID := core.SessionID{Source: "claude", Native: "raw-only-1"}
	const secret = "RawOnlyEraseSecretToken"
	copyRaw(t, held, dataDir, rawOnlyID.Source, rawOnlyID.Native, time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC), map[string][]byte{
		"proj-raw-only/raw-only-1.jsonl": []byte(`{"text":"` + secret + `"}` + "\n"),
	})
	rawFile := filepath.Join(dataDir, "raw", "claude", "proj-raw-only", "raw-only-1.jsonl")
	statePath := stateFilePath(dataDir, rawOnlyID)
	for _, p := range []string{rawFile, statePath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s before Session: %v", p, err)
		}
	}

	if err := Session(ctx, held, dataDir, db, rawOnlyID); err != nil {
		t.Fatalf("Session(raw-only): %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}
	for _, absent := range []string{filepath.Join(dataDir, "raw", "claude", "proj-raw-only"), statePath} {
		if _, err := os.Lstat(absent); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s removed, err=%v", absent, err)
		}
	}
	listed, err := List(ctx, dataDir)
	if err != nil || !slices.Contains(listed, rawOnlyID) {
		t.Errorf("forgotten list = (%v, %v), want %s present", listed, err, rawOnlyID)
	}
	testkit.NoSecretIn(t, dataDir, secret)
}
