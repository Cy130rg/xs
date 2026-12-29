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
		cwds, placement, err := src.Cwds(ctx, it, open)
		if err != nil || placement != source.Placed {
			t.Fatalf("%s Cwds: cwds=%v placement=%v err=%v", src.Name(), cwds, placement, err)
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

func TestBuildSourcesSessionFormatMatchesWorker(t *testing.T) {
	ctx := context.Background()
	dropDir := t.TempDir()
	lines := `{"type":"session","version":1,"engine":"example-engine","project":"acme/p","cwd":"/a","title":"t","job":"j1","started":"2026-01-10T10:00:00Z"}` + "\n" +
		`{"type":"turn","time":"2026-01-10T10:00:01Z","role":"user","text":"hello"}` + "\n" +
		`{"type":"end","time":"2026-01-10T10:00:02Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(dropDir, "j1.jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, workerFlag := range []bool{true, false} {
		name := "attended"
		if workerFlag {
			name = "unattended"
		}
		t.Run(name, func(t *testing.T) {
			moved := []config.Move{{Old: "/a", New: "/b"}}
			oldSrcs, err := BuildSources(config.Config{
				Sources: []config.Source{{Name: "drop", Kind: "worker", Path: dropDir, Worker: workerFlag}},
				Moved:   moved,
			})
			if err != nil {
				t.Fatalf("BuildSources(worker): %v", err)
			}
			newSrcs, err := BuildSources(config.Config{
				Sources: []config.Source{{Name: "drop", Kind: "session-format", Path: dropDir, Worker: workerFlag}},
				Moved:   moved,
			})
			if err != nil {
				t.Fatalf("BuildSources(session-format): %v", err)
			}
			if len(oldSrcs) != 1 || len(newSrcs) != 1 {
				t.Fatalf("len old=%d new=%d, want 1 each", len(oldSrcs), len(newSrcs))
			}
			if reflect.TypeOf(oldSrcs[0]) != reflect.TypeOf(newSrcs[0]) {
				t.Fatalf("types differ: worker=%T session-format=%T", oldSrcs[0], newSrcs[0])
			}

			oldItems, err := oldSrcs[0].List(ctx)
			if err != nil || len(oldItems) != 1 {
				t.Fatalf("worker List: items=%v err=%v", oldItems, err)
			}
			newItems, err := newSrcs[0].List(ctx)
			if err != nil || len(newItems) != 1 {
				t.Fatalf("session-format List: items=%v err=%v", newItems, err)
			}
			if !reflect.DeepEqual(oldItems, newItems) {
				t.Fatalf("List mismatch: worker=%+v session-format=%+v", oldItems, newItems)
			}

			oldOpen := func(ctx context.Context, f source.File) (io.ReadCloser, error) {
				return oldSrcs[0].Open(ctx, oldItems[0], f)
			}
			newOpen := func(ctx context.Context, f source.File) (io.ReadCloser, error) {
				return newSrcs[0].Open(ctx, newItems[0], f)
			}

			oldCwds, oldPlace, err := oldSrcs[0].Cwds(ctx, oldItems[0], oldOpen)
			if err != nil {
				t.Fatalf("worker Cwds: %v", err)
			}
			newCwds, newPlace, err := newSrcs[0].Cwds(ctx, newItems[0], newOpen)
			if err != nil {
				t.Fatalf("session-format Cwds: %v", err)
			}
			if oldPlace != newPlace || !reflect.DeepEqual(oldCwds, newCwds) {
				t.Fatalf("Cwds mismatch: worker=(%v,%v) session-format=(%v,%v)", oldCwds, oldPlace, newCwds, newPlace)
			}

			oldSess, err := oldSrcs[0].Parse(ctx, oldItems[0], oldOpen)
			if err != nil || len(oldSess) != 1 {
				t.Fatalf("worker Parse: len=%d err=%v", len(oldSess), err)
			}
			newSess, err := newSrcs[0].Parse(ctx, newItems[0], newOpen)
			if err != nil || len(newSess) != 1 {
				t.Fatalf("session-format Parse: len=%d err=%v", len(newSess), err)
			}
			if !reflect.DeepEqual(oldSess, newSess) {
				t.Fatalf("Parse mismatch:\nworker:         %+v\nsession-format: %+v", oldSess, newSess)
			}
			if newSess[0].Worker != workerFlag {
				t.Errorf("Worker = %v, want %v", newSess[0].Worker, workerFlag)
			}
			wantCwds := []string{"/a", "/b"}
			if !reflect.DeepEqual(newSess[0].Cwds, wantCwds) {
				t.Errorf("Cwds = %v, want %v", newSess[0].Cwds, wantCwds)
			}
		})
	}
}
