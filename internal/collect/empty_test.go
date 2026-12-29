package collect

import (
	"context"
	"encoding/json"
	"errors"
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
	"xs/internal/raw"
	"xs/internal/rebuild"
	"xs/internal/search"
	"xs/internal/source"
	"xs/internal/source/claude"
	"xs/internal/testkit"
)

func claudeNoTurnLine(sid, ts, cwd string) string {
	b, err := json.Marshal(map[string]any{
		"type":      "system",
		"sessionId": sid,
		"timestamp": ts,
		"cwd":       cwd,
	})
	if err != nil {
		return ""
	}
	return string(b) + "\n"
}

func findHits(t *testing.T, dataDir, word string) int {
	t.Helper()
	db, err := index.OpenRead(context.Background(), filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	res, err := search.Find(context.Background(), db, dataDir, word, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("search.Find(%q): %v", word, err)
	}
	return len(res.Hits)
}

func TestEmptySessionIndexedOnceUntilTurnAdded(t *testing.T) {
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

	baseTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	const (
		sid      = "s1"
		findWord = "lanternaddedturnword"
	)
	srcPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
	emptyContent := claudeNoTurnLine(sid, "2026-05-01T12:00:00Z", workDir)
	writeFileAt(t, srcPath, emptyContent, baseTime)

	src := &countingSource{Source: claude.New("claude", projRoot, false)}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)

	// Run 1: session without turns is parsed once and recorded in Empty.
	rep1, err := Run(ctx, held, cfg, []source.Source{src}, baseTime)
	if err != nil || len(rep1.Failed) != 0 {
		t.Fatalf("Run 1: err=%v failed=%v", err, rep1.Failed)
	}
	if src.parses != 1 {
		t.Fatalf("Run 1 parses = %d, want 1", src.parses)
	}
	if !readMemoryFile(t, dataDir).Empty["claude:s1"] {
		t.Fatalf("Run 1 Empty = %+v, want claude:s1", readMemoryFile(t, dataDir).Empty)
	}

	// Runs 2 and 3: not parsed again, stays in Empty.
	for runNum := 2; runNum <= 3; runNum++ {
		rep, err := Run(ctx, held, cfg, []source.Source{src}, baseTime)
		if err != nil || len(rep.Failed) != 0 || len(rep.Done) != 0 {
			t.Fatalf("Run %d: err=%v rep=%+v, want nothing done", runNum, err, rep)
		}
		if src.parses != 1 {
			t.Fatalf("Run %d parses = %d, want 1", runNum, src.parses)
		}
		if !readMemoryFile(t, dataDir).Empty["claude:s1"] {
			t.Fatalf("Run %d Empty = %+v, want claude:s1", runNum, readMemoryFile(t, dataDir).Empty)
		}
	}

	// Add a turn and bump mtime.
	grown := emptyContent + claudeTestLine(sid, "2026-05-01T12:01:00Z", workDir, "user", "hello "+findWord)
	writeFileAt(t, srcPath, grown, baseTime.Add(time.Minute))

	// Run 4: indexes the new turn, removes from Empty, omits "empty" from collect.json.
	rep4, err := Run(ctx, held, cfg, []source.Source{src}, baseTime.Add(time.Minute))
	if err != nil || len(rep4.Failed) != 0 {
		t.Fatalf("Run 4: err=%v failed=%v", err, rep4.Failed)
	}
	if src.parses != 2 {
		t.Fatalf("Run 4 parses = %d, want 2", src.parses)
	}
	if rep4.Done["claude: indexed"] != 1 {
		t.Fatalf("Run 4 Done = %+v, want claude: indexed = 1", rep4.Done)
	}
	if got := readMemoryFile(t, dataDir).Empty; got["claude:s1"] {
		t.Fatalf("Run 4 Empty = %+v, want claude:s1 removed", got)
	}
	rawMem, err := os.ReadFile(filepath.Join(dataDir, memoryFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMem), `"empty"`) {
		t.Fatalf("collect.json still contains empty field: %s", rawMem)
	}
	if hits := findHits(t, dataDir, findWord); hits != 1 {
		t.Fatalf("Find(%q) hits = %d, want 1", findWord, hits)
	}

	// Run 5: unchanged, not parsed again.
	rep5, err := Run(ctx, held, cfg, []source.Source{src}, baseTime.Add(time.Minute))
	if err != nil || len(rep5.Failed) != 0 || len(rep5.Done) != 0 {
		t.Fatalf("Run 5: err=%v rep=%+v, want nothing done", err, rep5)
	}
	if src.parses != 2 {
		t.Fatalf("Run 5 parses = %d, want 2", src.parses)
	}
}

func TestLeftOutSessionReturnsAfterUndo(t *testing.T) {
	t.Run("after_rebuild", func(t *testing.T) {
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

		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		const (
			sid      = "s1"
			findWord = "rebuiltleftouttoken"
		)
		s1ID := core.SessionID{Source: "claude", Native: sid}
		srcPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
		writeFileAt(t, srcPath, claudeTestLine(sid, "2026-05-01T12:00:00Z", workDir, "user", "note "+findWord), now)

		src := claude.New("claude", projRoot, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		if rep, err := Run(ctx, held, cfg, []source.Source{src}, now); err != nil || len(rep.Failed) != 0 {
			t.Fatalf("Run 1: err=%v failed=%v", err, rep.Failed)
		}
		if hits := findHits(t, dataDir, findWord); hits != 1 {
			t.Fatalf("initial Find(%q) hits = %d, want 1", findWord, hits)
		}

		if err := os.Remove(srcPath); err != nil {
			t.Fatal(err)
		}
		if err := leaveout.Add(ctx, held, dataDir, workDir); err != nil {
			t.Fatal(err)
		}
		if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
			t.Fatalf("rebuild.Run: %v", err)
		}

		// Verify placeholder session exists with no turns, no search hits, and st.LeftOut == nil.
		db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		var sessCount, turnCount int
		if err := db.SQL().QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id = ?`, s1ID.String()).Scan(&sessCount); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.SQL().QueryRowContext(ctx, `SELECT count(*) FROM turns WHERE session_id = ?`, s1ID.String()).Scan(&turnCount); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		_ = db.Close()
		if sessCount != 1 || turnCount != 0 {
			t.Fatalf("after rebuild: sessions=%d turns=%d, want 1, 0", sessCount, turnCount)
		}
		if hits := findHits(t, dataDir, findWord); hits != 0 {
			t.Fatalf("after rebuild Find(%q) hits = %d, want 0", findWord, hits)
		}
		if st, err := raw.LoadState(ctx, dataDir, s1ID); err != nil || st.LeftOut != nil {
			t.Fatalf("LoadState = %+v (err=%v), want LeftOut == nil", st.LeftOut, err)
		}

		// Two collects must keep the session out of Empty and out of search results.
		for runNum := 2; runNum <= 3; runNum++ {
			rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
			if err != nil || len(rep.Failed) != 0 {
				t.Fatalf("Run %d: err=%v failed=%v", runNum, err, rep.Failed)
			}
			if readMemoryFile(t, dataDir).Empty[s1ID.String()] {
				t.Fatalf("Run %d added left-out session to Empty: %+v", runNum, readMemoryFile(t, dataDir).Empty)
			}
			if hits := findHits(t, dataDir, findWord); hits != 0 {
				t.Fatalf("Run %d Find(%q) hits = %d, want 0", runNum, findWord, hits)
			}
		}

		if err := leaveout.Undo(ctx, held, dataDir, workDir); err != nil {
			t.Fatal(err)
		}
		rep4, err := Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil || len(rep4.Failed) != 0 {
			t.Fatalf("Run 4: err=%v failed=%v", err, rep4.Failed)
		}
		if hits := findHits(t, dataDir, findWord); hits != 1 {
			t.Fatalf("after undo Find(%q) hits = %d, want 1", findWord, hits)
		}
	})

	t.Run("stopped_after_copy", func(t *testing.T) {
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

		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		const (
			sid      = "s1"
			findWord = "stoppedleftouttoken"
		)
		s1ID := core.SessionID{Source: "claude", Native: sid}
		srcPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
		writeFileAt(t, srcPath, claudeTestLine(sid, "2026-05-01T12:00:00Z", workDir, "user", "note "+findWord), now)

		src := claude.New("claude", projRoot, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
		held := takeLock(t, dataDir)

		stopErr := errors.New("stopped after copy")
		r := &run{held: held, cfg: cfg, sources: []source.Source{src}, after: func(stage string) error {
			if stage == "copy" {
				return stopErr
			}
			return nil
		}}
		if _, err := r.all(ctx, now); !errors.Is(err, stopErr) {
			t.Fatalf("r.all err = %v, want %v", err, stopErr)
		}
		if st, err := raw.LoadState(ctx, dataDir, s1ID); err != nil || st.LeftOut != nil {
			t.Fatalf("LoadState = %+v (err=%v), want LeftOut == nil", st.LeftOut, err)
		}

		if err := os.Remove(srcPath); err != nil {
			t.Fatal(err)
		}
		if err := leaveout.Add(ctx, held, dataDir, workDir); err != nil {
			t.Fatal(err)
		}

		for runNum := 2; runNum <= 3; runNum++ {
			rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
			if err != nil || len(rep.Failed) != 0 {
				t.Fatalf("Run %d: err=%v failed=%v", runNum, err, rep.Failed)
			}
			if readMemoryFile(t, dataDir).Empty[s1ID.String()] {
				t.Fatalf("Run %d added left-out session to Empty: %+v", runNum, readMemoryFile(t, dataDir).Empty)
			}
			if hits := findHits(t, dataDir, findWord); hits != 0 {
				t.Fatalf("Run %d Find(%q) hits = %d, want 0", runNum, findWord, hits)
			}
		}

		if err := leaveout.Undo(ctx, held, dataDir, workDir); err != nil {
			t.Fatal(err)
		}
		rep4, err := Run(ctx, held, cfg, []source.Source{src}, now)
		if err != nil || len(rep4.Failed) != 0 {
			t.Fatalf("Run 4: err=%v failed=%v", err, rep4.Failed)
		}
		if hits := findHits(t, dataDir, findWord); hits != 1 {
			t.Fatalf("after undo Find(%q) hits = %d, want 1", findWord, hits)
		}
	})
}

func TestEmptySessionForgottenDropsFromMemory(t *testing.T) {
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

	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for _, sid := range []string{"s1", "s2"} {
		writeFileAt(t, filepath.Join(projRoot, "-proj", sid+".jsonl"), claudeNoTurnLine(sid, "2026-05-01T12:00:00Z", workDir), now)
	}

	src := &countingSource{Source: claude.New("claude", projRoot, false)}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)

	rep1, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil || len(rep1.Failed) != 0 {
		t.Fatalf("Run 1: err=%v failed=%v", err, rep1.Failed)
	}
	if src.parses != 2 {
		t.Fatalf("Run 1 parses = %d, want 2", src.parses)
	}
	m1 := readMemoryFile(t, dataDir)
	if !m1.Empty["claude:s1"] || !m1.Empty["claude:s2"] {
		t.Fatalf("Run 1 Empty = %+v, want claude:s1 and claude:s2", m1.Empty)
	}

	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := forget.Session(ctx, held, dataDir, db, core.SessionID{Source: "claude", Native: "s1"}); err != nil {
		_ = db.Close()
		t.Fatalf("forget.Session(s1): %v", err)
	}
	_ = db.Close()

	rep2, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil || len(rep2.Failed) != 0 {
		t.Fatalf("Run 2: err=%v failed=%v", err, rep2.Failed)
	}
	if src.parses != 2 {
		t.Fatalf("Run 2 parses = %d, want 2", src.parses)
	}
	m2 := readMemoryFile(t, dataDir)
	if m2.Empty["claude:s1"] || !m2.Empty["claude:s2"] {
		t.Fatalf("Run 2 Empty = %+v, want only claude:s2", m2.Empty)
	}
	raw2, err := os.ReadFile(filepath.Join(dataDir, memoryFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw2), "claude:s1") {
		t.Fatalf("collect.json after forget(s1) still contains claude:s1: %s", raw2)
	}

	db, err = index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := forget.Session(ctx, held, dataDir, db, core.SessionID{Source: "claude", Native: "s2"}); err != nil {
		_ = db.Close()
		t.Fatalf("forget.Session(s2): %v", err)
	}
	_ = db.Close()

	rep3, err := Run(ctx, held, cfg, []source.Source{src}, now)
	if err != nil || len(rep3.Failed) != 0 {
		t.Fatalf("Run 3: err=%v failed=%v", err, rep3.Failed)
	}
	raw3, err := os.ReadFile(filepath.Join(dataDir, memoryFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw3), "claude:s2") || strings.Contains(string(raw3), `"empty"`) {
		t.Fatalf("collect.json after forget(s2) unexpected: %s", raw3)
	}
}
