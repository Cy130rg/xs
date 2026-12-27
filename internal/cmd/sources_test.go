package cmd

import (
	"context"
	"database/sql"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"xs/internal/config"
	"xs/internal/source"
)

func TestBuildSources(t *testing.T) {
	cfg := config.Config{
		Sources: []config.Source{
			{Name: "main", Kind: "claude", Path: "/example/claude", Worker: false},
			{Name: "agy", Kind: "agy", Path: "/example/agy", Worker: false},
			{Name: "grok", Kind: "grok", Path: "/example/grok", Worker: false},
			{Name: "drop", Kind: "worker", Path: "/example/drop", Worker: true},
		},
	}
	got, err := BuildSources(cfg)
	if err != nil {
		t.Fatalf("BuildSources(): %v", err)
	}
	if len(got) != 4 || got[0].Name() != "main" || got[1].Name() != "agy" || got[2].Name() != "grok" || got[3].Name() != "drop" {
		t.Fatalf("unexpected sources: %+v", got)
	}

	if _, err := BuildSources(config.Config{
		Sources: []config.Source{{Name: "bad", Kind: "unknown", Path: "/x"}},
	}); err == nil {
		t.Fatal("expected error for unknown source kind")
	}
}

func TestBuildSourcesWrapsMoved(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	claudeDir := filepath.Join(root, "claude")
	projDir := filepath.Join(claudeDir, "-a")
	agyDir := filepath.Join(root, "agy")
	agyLogsDir := filepath.Join(agyDir, "brain", "a1", ".system_generated", "logs")
	grokDir := filepath.Join(root, "grok")
	grokSessDir := filepath.Join(grokDir, "%2Fa", "g1")
	dropDir := filepath.Join(root, "drop")
	for _, d := range []string{projDir, agyLogsDir, grokSessDir, dropDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	agyLine := `{"type":"USER_INPUT","created_at":"2026-01-10T10:00:00Z","content":"hi"}` + "\n"
	if err := os.WriteFile(filepath.Join(agyLogsDir, "transcript_full.jsonl"), []byte(agyLine), 0o600); err != nil {
		t.Fatal(err)
	}
	agyDSN := (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(agyDir, "conversation_summaries.db"))}).String()
	agyDB, err := sql.Open("sqlite", agyDSN)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agyDB.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`); err != nil {
		_ = agyDB.Close()
		t.Fatal(err)
	}
	if _, err := agyDB.Exec(`INSERT INTO conversation_summaries VALUES ('a1', 'agy test', '["file:///a"]')`); err != nil {
		_ = agyDB.Close()
		t.Fatal(err)
	}
	if err := agyDB.Close(); err != nil {
		t.Fatal(err)
	}
	claudeLine := `{"type":"user","sessionId":"s1","timestamp":"2026-01-10T10:00:00Z","cwd":"/a","message":{"role":"user","content":"hi"}}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "s1.jsonl"), []byte(claudeLine), 0o600); err != nil {
		t.Fatal(err)
	}
	grokHistory := `{"type":"user","content":[{"type":"text","text":"<user_query>\nhi\n</user_query>"}],"prompt_index":0}` + "\n"
	grokSummary := `{"info":{"id":"g1","cwd":"/a"},"created_at":"2026-01-10T10:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(grokSessDir, "chat_history.jsonl"), []byte(grokHistory), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(grokSessDir, "summary.json"), []byte(grokSummary), 0o600); err != nil {
		t.Fatal(err)
	}
	workerLines := `{"type":"session","version":1,"engine":"eng","project":"acme/p","cwd":"/a","title":"t","job":"j1","started":"2026-01-10T10:00:00Z"}` + "\n" +
		`{"type":"turn","time":"2026-01-10T10:00:01Z","role":"user","text":"hi"}` + "\n"
	if err := os.WriteFile(filepath.Join(dropDir, "j1.jsonl"), []byte(workerLines), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Sources: []config.Source{
			{Name: "claude", Kind: "claude", Path: claudeDir, Worker: false},
			{Name: "agy", Kind: "agy", Path: agyDir, Worker: false},
			{Name: "grok", Kind: "grok", Path: grokDir, Worker: false},
			{Name: "worker", Kind: "worker", Path: dropDir, Worker: true},
		},
		Moved: []config.Move{{Old: "/a", New: "/b"}},
	}
	srcs, err := BuildSources(cfg)
	if err != nil {
		t.Fatalf("BuildSources(): %v", err)
	}
	want := []string{"/a", "/b"}
	for _, src := range srcs {
		items, err := src.List(ctx)
		if err != nil || len(items) != 1 {
			t.Fatalf("%s List: items=%v err=%v", src.Name(), items, err)
		}
		it := items[0]
		open := func(ctx context.Context, f source.File) (io.ReadCloser, error) {
			return src.Open(ctx, it, f)
		}
		cwds, unplaced, err := src.Cwds(ctx, it, open)
		if err != nil || unplaced {
			t.Fatalf("%s Cwds: cwds=%v unplaced=%v err=%v", src.Name(), cwds, unplaced, err)
		}
		if !reflect.DeepEqual(cwds, want) {
			t.Errorf("%s Cwds = %v, want %v", src.Name(), cwds, want)
		}
		sessions, err := src.Parse(ctx, it, open)
		if err != nil || len(sessions) != 1 {
			t.Fatalf("%s Parse: len=%d err=%v", src.Name(), len(sessions), err)
		}
		if !reflect.DeepEqual(sessions[0].Cwds, want) {
			t.Errorf("%s Parse Cwds = %v, want %v", src.Name(), sessions[0].Cwds, want)
		}
		if sessions[0].Cwd != "/a" {
			t.Errorf("%s Parse Cwd = %q, want /a", src.Name(), sessions[0].Cwd)
		}
	}
}
