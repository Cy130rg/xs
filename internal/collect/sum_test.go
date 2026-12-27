package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/raw"
	"xs/internal/source"
	"xs/internal/source/agy"
	"xs/internal/source/claude"
	"xs/internal/source/grok"
	"xs/internal/testkit"
)

type openCountingSource struct {
	source.Source
	opens int
}

func (s *openCountingSource) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	s.opens++
	return s.Source.Open(ctx, it, f)
}

func TestUpToDateChecksSumBeforeSeenAndSizes(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeLock(t, dataDir)
	id := core.SessionID{Source: "agy", Native: "s1"}
	mod := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	st := raw.State{
		ID: id,
		Files: []raw.FileProgress{
			{Rel: "s1/session.json", SourceOffset: 100, CopyLength: 100, Sum: "aaa"},
			{Rel: "s1/transcript_full.jsonl", SourceOffset: 200, CopyLength: 200},
		},
		Seen:    map[string]int64{"s1/session.json": 100},
		Updated: mod,
	}
	if err := raw.SaveState(ctx, held, dataDir, st); err != nil {
		t.Fatal(err)
	}
	r := &run{cfg: config.Config{DataDir: dataDir}}

	// Matching Sum and matching size: up to date.
	itSame := source.Item{
		ID: id,
		Files: []source.File{
			{Rel: "s1/session.json", Size: 100, Sum: "aaa"},
			{Rel: "s1/transcript_full.jsonl", Size: 200},
		},
		Modified: mod,
	}
	if !r.upToDate(ctx, itSame) {
		t.Fatalf("expected matching Sum and size to be up to date")
	}

	// Differing Sum must return false even when Seen and SourceOffset both match Size.
	itDiffSum := source.Item{
		ID: id,
		Files: []source.File{
			{Rel: "s1/session.json", Size: 100, Sum: "bbb"},
			{Rel: "s1/transcript_full.jsonl", Size: 200},
		},
		Modified: mod,
	}
	if r.upToDate(ctx, itDiffSum) {
		t.Fatalf("expected differing Sum to be out of date despite matching Seen and SourceOffset")
	}

	// State lacking Sum must return false when item supplies Sum, even with matching Seen and SourceOffset.
	st.Files[0].Sum = ""
	if err := raw.SaveState(ctx, held, dataDir, st); err != nil {
		t.Fatal(err)
	}
	if r.upToDate(ctx, itSame) {
		t.Fatalf("expected empty stored Sum to be out of date when item supplies Sum")
	}

	// Files without Sum continue to compare via Seen / SourceOffset.
	itNoSum := source.Item{
		ID: id,
		Files: []source.File{
			{Rel: "s1/session.json", Size: 100},
			{Rel: "s1/transcript_full.jsonl", Size: 200},
		},
		Modified: mod,
	}
	if !r.upToDate(ctx, itNoSum) {
		t.Fatalf("expected file without Sum to stay up to date when Seen/SourceOffset match")
	}
}

func TestSecondCollectCopiesNothingAllSources(t *testing.T) {
	home := testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	dataDir := filepath.Join(home, "data")
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	modTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	// 1. agy source (transcript + synthesized session.json).
	agyRoot := filepath.Join(home, "agy-root")
	agyTx := filepath.Join(agyRoot, "brain", "a-1", ".system_generated", "logs", "transcript_full.jsonl")
	writeFileAt(t, agyTx, `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"agyhello"}`+"\n", modTime)
	dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
	dbURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath)}).String()
	db, err := sql.Open("sqlite", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	uris, _ := json.Marshal([]string{(&url.URL{Scheme: "file", Path: filepath.ToSlash(workDir)}).String()})
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES ('a-1', 'Agy', ?)`, string(uris)); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	agySrc := agy.New("agy", agyRoot, false)

	// 2. claude source (jsonl + side file).
	claudeRoot := filepath.Join(home, "claude-root")
	writeFileAt(t, filepath.Join(claudeRoot, "-proj", "c-1.jsonl"), claudeLine("user", workDir, "claudehello"), modTime)
	writeFileAt(t, filepath.Join(claudeRoot, "-proj", "c-1", "tool-results", "out.txt"), "side output", modTime)
	claudeSrc := claude.New("claude", claudeRoot, false)

	// 3. grok source (chat_history.jsonl + summary.json).
	grokRoot := filepath.Join(home, "grok-root")
	grokDir := filepath.Join(grokRoot, url.PathEscape(workDir), "g-1")
	grokSummary, _ := json.Marshal(map[string]any{
		"info":            map[string]any{"id": "g-1", "cwd": workDir},
		"generated_title": "Grok",
		"session_kind":    "interactive",
	})
	writeFileAt(t, filepath.Join(grokDir, "summary.json"), string(grokSummary)+"\n", modTime)
	writeFileAt(t, filepath.Join(grokDir, "chat_history.jsonl"), `{"role":"user","content":"grokhello"}`+"\n", modTime)
	grokSrc := grok.New("grok", grokRoot, false)

	// Confirm only agy's session.json carries Sum.
	for name, src := range map[string]source.Source{"agy": agySrc, "claude": claudeSrc, "grok": grokSrc} {
		items, err := src.List(ctx)
		if err != nil || len(items) != 1 {
			t.Fatalf("%s List = (%d items, %v), want (1, nil)", name, len(items), err)
		}
		for _, f := range items[0].Files {
			if name == "agy" && f.Rel == "a-1/session.json" {
				if f.Sum == "" {
					t.Fatalf("agy session.json Sum is empty")
				}
			} else if f.Sum != "" {
				t.Fatalf("%s file %s set Sum=%q, want empty", name, f.Rel, f.Sum)
			}
		}
	}

	cAgy := &openCountingSource{Source: agySrc}
	cClaude := &openCountingSource{Source: claudeSrc}
	cGrok := &openCountingSource{Source: grokSrc}
	srcs := []source.Source{cAgy, cClaude, cGrok}
	cfg := config.Config{
		DataDir:       dataDir,
		PackAfterDays: 7,
		Sources: []config.Source{
			{Name: "agy", Kind: "agy", Path: agyRoot},
			{Name: "claude", Kind: "claude", Path: claudeRoot},
			{Name: "grok", Kind: "grok", Path: grokRoot},
		},
	}
	held := takeLock(t, dataDir)

	rep1, err := Run(ctx, held, cfg, srcs, modTime.Add(time.Hour))
	if err != nil || len(rep1.Failed) != 0 {
		t.Fatalf("Run #1: err=%v rep=%+v", err, rep1)
	}
	for _, wantKey := range []string{"agy: copied", "claude: copied", "grok: copied"} {
		if rep1.Done[wantKey] != 1 {
			t.Fatalf("Run #1 Done = %+v, want %s=1", rep1.Done, wantKey)
		}
	}

	// Second collect without any changes must copy nothing and open no source files.
	cAgy.opens, cClaude.opens, cGrok.opens = 0, 0, 0
	rep2, err := Run(ctx, held, cfg, srcs, modTime.Add(time.Hour))
	if err != nil || len(rep2.Failed) != 0 || len(rep2.Done) != 0 {
		t.Fatalf("Run #2: err=%v rep=%+v, want empty Done/Failed", err, rep2)
	}
	if cAgy.opens != 0 || cClaude.opens != 0 || cGrok.opens != 0 {
		t.Fatalf("Run #2 opened files: agy=%d claude=%d grok=%d, want 0", cAgy.opens, cClaude.opens, cGrok.opens)
	}
}
