package agy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/collect"
	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/rebuild"
	"xs/internal/search"
	"xs/internal/source"
	"xs/internal/testkit"
)

func fileURI(abs string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
}

func openTestDB(t *testing.T, dbPath string, stmts ...string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dbPath), err)
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath)}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatalf("sql.Open %s: %v", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	return db
}

func writeTranscript(t *testing.T, root, id, content string) string {
	t.Helper()
	p := filepath.Join(root, "brain", id, ".system_generated", "logs", transcriptFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func writeSummaries(t *testing.T, root string, schema string, rows ...func(*sql.DB)) string {
	t.Helper()
	dbPath := filepath.Join(root, summariesDBFile)
	db := openTestDB(t, dbPath, schema)
	for _, fn := range rows {
		fn(db)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	return dbPath
}

func insertSummary(t *testing.T, db *sql.DB, id, title string, urisJSON string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO conversation_summaries (conversation_id, title, workspace_uris) VALUES (?, ?, ?)`, id, title, urisJSON); err != nil {
		t.Fatalf("insert summary %s: %v", id, err)
	}
}

func urisJSON(t *testing.T, uris ...string) string {
	t.Helper()
	b, err := json.Marshal(uris)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustCollect(t *testing.T, dataDir string, cfg config.Config, srcs []source.Source) collect.Report {
	t.Helper()
	ctx := context.Background()
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	defer func() { _ = held.Release() }()
	rep, err := collect.Run(ctx, held, cfg, srcs, time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("collect.Run: %v (rep=%+v)", err, rep)
	}
	return rep
}

func indexedSessionIDs(t *testing.T, dataDir string) map[string]bool {
	t.Helper()
	ctx := context.Background()
	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.SQL().QueryContext(ctx, `SELECT id FROM sessions`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func findIDs(t *testing.T, dataDir, word string) []string {
	t.Helper()
	ctx := context.Background()
	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	res, err := search.Find(ctx, db, dataDir, word, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "agy"}}), 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("search.Find(%q): %v", word, err)
	}
	var ids []string
	for _, h := range res.Hits {
		if !slices.Contains(ids, h.Session.ID.String()) {
			ids = append(ids, h.Session.ID.String())
		}
	}
	return ids
}

func showSession(t *testing.T, dataDir, id string) *core.Session {
	t.Helper()
	ctx := context.Background()
	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	res, err := search.Show(ctx, db, dataDir, id, search.Filter{AllRooms: true}, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("search.Show(%q): %v", id, err)
	}
	return res.Session
}

func memOpener(files map[string]string) source.Opener {
	return func(_ context.Context, f source.File) (io.ReadCloser, error) {
		data, ok := files[f.Rel]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(data)), nil
	}
}

func TestParseAllTurnTypesAndStableSeq(t *testing.T) {
	ctx := context.Background()
	transcript := "" +
		`{"step_index":99,"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"prefix <USER_REQUEST>\nFirst </USER_REQUEST> real ask\n</USER_REQUEST>\n<ADDITIONAL_METADATA>ignored</ADDITIONAL_METADATA>"}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-06-01T10:00:01Z","model":"model-a","thinking":"secret reasoning","content":"Checking files","tool_calls":[{"name":"read_file","args":{"Path":"/a"}},{"name":"run_command","args":{"CommandLine":"ls"}},{"name":"edit_file","args":{"Path":"/b"}},{"name":"write_file","args":{"Path":"/c"}}]}` + "\n" +
		`{"step_index":50,"type":"GENERIC","status":"DONE","created_at":"2026-06-01T10:00:02Z","content":"file a content"}` + "\n" +
		`{"step_index":51,"type":"GENERIC","status":"DONE","exit_code":0,"created_at":"2026-06-01T10:00:03Z","content":"ok ls"}` + "\n" +
		`{"step_index":52,"type":"GENERIC","status":"ERROR","created_at":"2026-06-01T10:00:04Z","content":"edit failed"}` + "\n" +
		`{"step_index":53,"type":"GENERIC","status":"DONE","created_at":"2026-06-01T10:00:05Z","content":"write attempt","error":"disk full"}` + "\n" +
		`{"step_index":54,"type":"PLANNER_RESPONSE","created_at":"2026-06-01T10:00:06Z","model":"model-b","tool_calls":[{"name":"run_command","args":{"CommandLine":"false"}}]}` + "\n" +
		`{"step_index":55,"type":"GENERIC","status":"DONE","exit_code":2,"created_at":"2026-06-01T10:00:07Z","content":"cmd stderr"}` + "\n" +
		`{"step_index":56,"type":"SYSTEM_MESSAGE","created_at":"2026-06-01T10:00:08Z","content":"sys notice"}` + "\n" +
		`{"step_index":57,"type":"CHECKPOINT","created_at":"2026-06-01T10:00:09Z","content":"ckpt note"}` + "\n" +
		`{"step_index":58,"type":"ERROR_MESSAGE","created_at":"2026-06-01T10:00:10Z","content":"err msg","error":"boom"}` + "\n" +
		`{"step_index":59,"type":"USER_INPUT","created_at":"2026-06-01T10:00:11Z","content":"plain text without tags"}` + "\n" +
		`{"step_index":60,"type":"UNKNOWN_KIND","created_at":"2026-06-01T10:00:12Z","content":"skip me"}` + "\n" +
		`not valid json at all` + "\n" +
		`{"step_index":61,"type":"USER_INPUT","created_at":"2026-06-01T10:00:13Z","content":"half`

	meta := `{"folders":["/work/proj"],"title":"Test Session","typed":true}` + "\n"
	files := map[string]string{
		"s1/session.json":          meta,
		"s1/transcript_full.jsonl": transcript,
	}
	it := source.Item{
		ID: core.SessionID{Source: "agy", Native: "s1"},
		Files: []source.File{
			{Rel: "s1/session.json", Size: int64(len(meta))},
			{Rel: "s1/transcript_full.jsonl", Size: int64(len(transcript))},
		},
	}

	src := New("agy", "", false)
	sessions, err := src.Parse(ctx, it, memOpener(files))
	if err != nil || len(sessions) != 1 {
		t.Fatalf("Parse: len=%d err=%v", len(sessions), err)
	}
	s := sessions[0]
	if s.Engine != "agy" || s.Title != "Test Session" || s.Kind != core.KindConversation || s.Unplaced {
		t.Fatalf("unexpected session header: %+v", s)
	}
	if !reflect.DeepEqual(s.Cwds, []string{"/work/proj"}) || s.Cwd != "/work/proj" {
		t.Fatalf("unexpected cwds: cwd=%q cwds=%v", s.Cwd, s.Cwds)
	}
	// Unknown kind + broken JSON line = 2; half last line is NOT counted.
	if s.Skipped != 2 {
		t.Fatalf("Skipped = %d, want 2", s.Skipped)
	}

	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	want := []core.Turn{
		{Seq: 0, Time: t0, Role: core.RoleUser, Text: "First </USER_REQUEST> real ask"},
		{Seq: 100, Time: t0.Add(1 * time.Second), Role: core.RoleAssistant, Model: "model-a", Text: "Checking files"},
		{Seq: 101, Time: t0.Add(1 * time.Second), Role: core.RoleToolCall, Tool: "read_file", Model: "model-a", Text: `{"Path":"/a"}`},
		{Seq: 102, Time: t0.Add(1 * time.Second), Role: core.RoleToolCall, Tool: "run_command", Model: "model-a", Text: `{"CommandLine":"ls"}`},
		{Seq: 103, Time: t0.Add(1 * time.Second), Role: core.RoleToolCall, Tool: "edit_file", Model: "model-a", Text: `{"Path":"/b"}`},
		{Seq: 104, Time: t0.Add(1 * time.Second), Role: core.RoleToolCall, Tool: "write_file", Model: "model-a", Text: `{"Path":"/c"}`},
		{Seq: 200, Time: t0.Add(2 * time.Second), Role: core.RoleToolResult, Tool: "read_file", Text: "file a content", IsError: false},
		{Seq: 300, Time: t0.Add(3 * time.Second), Role: core.RoleToolResult, Tool: "run_command", Text: "ok ls", IsError: false},
		{Seq: 400, Time: t0.Add(4 * time.Second), Role: core.RoleToolResult, Tool: "edit_file", Text: "edit failed", IsError: true},
		{Seq: 500, Time: t0.Add(5 * time.Second), Role: core.RoleToolResult, Tool: "write_file", Text: "write attempt\ndisk full", IsError: true},
		{Seq: 601, Time: t0.Add(6 * time.Second), Role: core.RoleToolCall, Tool: "run_command", Model: "model-b", Text: `{"CommandLine":"false"}`},
		{Seq: 700, Time: t0.Add(7 * time.Second), Role: core.RoleToolResult, Tool: "run_command", Text: "cmd stderr", IsError: true},
		{Seq: 800, Time: t0.Add(8 * time.Second), Role: core.RoleSystem, Text: "sys notice"},
		{Seq: 900, Time: t0.Add(9 * time.Second), Role: core.RoleSystem, Text: "ckpt note"},
		{Seq: 1000, Time: t0.Add(10 * time.Second), Role: core.RoleSystem, Text: "err msg\nboom"},
		{Seq: 1100, Time: t0.Add(11 * time.Second), Role: core.RoleUser, Text: "plain text without tags"},
	}
	if !reflect.DeepEqual(s.Turns, want) {
		t.Fatalf("Turns mismatch:\ngot:  %+v\nwant: %+v", s.Turns, want)
	}
	if !s.Started.Equal(t0) || !s.Ended.Equal(t0.Add(12*time.Second)) {
		t.Fatalf("Started/Ended = %v / %v, want %v / %v", s.Started, s.Ended, t0, t0.Add(12*time.Second))
	}

	// Complete the half last line and add one more line: earlier Seq values must stay identical.
	extended := transcript + ` completed"}` + "\n" +
		`{"step_index":62,"type":"PLANNER_RESPONSE","created_at":"2026-06-01T10:00:14Z","model":"model-c","content":"done"}` + "\n"
	files2 := map[string]string{
		"s1/session.json":          meta,
		"s1/transcript_full.jsonl": extended,
	}
	it2 := it
	it2.Files[1].Size = int64(len(extended))
	sessions2, err := src.Parse(ctx, it2, memOpener(files2))
	if err != nil || len(sessions2) != 1 {
		t.Fatalf("Parse(extended): len=%d err=%v", len(sessions2), err)
	}
	s2 := sessions2[0]
	if len(s2.Turns) != len(want)+2 {
		t.Fatalf("extended len(Turns) = %d, want %d", len(s2.Turns), len(want)+2)
	}
	if !reflect.DeepEqual(s2.Turns[:len(want)], want) {
		t.Fatalf("earlier turns shifted after appending:\ngot:  %+v\nwant: %+v", s2.Turns[:len(want)], want)
	}
	if s2.Turns[len(want)].Seq != 1400 || s2.Turns[len(want)].Text != "half completed" {
		t.Errorf("completed half line = %+v, want seq 1400 'half completed'", s2.Turns[len(want)])
	}
	if s2.Turns[len(want)+1].Seq != 1500 || s2.Turns[len(want)+1].Text != "done" {
		t.Errorf("appended line = %+v, want seq 1500 'done'", s2.Turns[len(want)+1])
	}
	if s2.Skipped != 2 {
		t.Errorf("extended Skipped = %d, want 2", s2.Skipped)
	}
}

func TestTypedAndHistoryNeverCopied(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	plainDir := filepath.Join(home, "plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}

	writeTranscript(t, root, "typed-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"typedword"}`+"\n")
	writeTranscript(t, root, "job-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"jobword"}`+"\n")
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) {
			insertSummary(t, db, "typed-1", "Typed", urisJSON(t, fileURI(plainDir)))
			insertSummary(t, db, "job-1", "Job", urisJSON(t, fileURI(plainDir)))
		},
	)
	historyPhrase := "HISTORY_PROMPT_TEXT_NEVER_COPIED_7788"
	historyContent := "not json at all\n" +
		`{"conversationId":"typed-1","display":"` + historyPhrase + `"}` + "\n" +
		`{broken` + "\n"
	if err := os.WriteFile(filepath.Join(root, historyFile), []byte(historyContent), 0o600); err != nil {
		t.Fatal(err)
	}

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})

	sTyped := showSession(t, dataDir, "agy:typed-1")
	if sTyped == nil || sTyped.Kind != core.KindConversation {
		t.Fatalf("typed-1 session = %+v, want KindConversation", sTyped)
	}
	sJob := showSession(t, dataDir, "agy:job-1")
	if sJob == nil || sJob.Kind != core.KindJob {
		t.Fatalf("job-1 session = %+v, want KindJob", sJob)
	}
	testkit.NoSecretIn(t, dataDir, historyPhrase)

	// Missing history.jsonl is no error and defaults to job.
	if err := os.Remove(filepath.Join(root, historyFile)); err != nil {
		t.Fatal(err)
	}
	items, err := src.List(context.Background())
	if err != nil || len(items) != 2 {
		t.Fatalf("List without history.jsonl: items=%d err=%v", len(items), err)
	}
}

func TestRealSQLiteListURIValidation(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")

	plain1 := filepath.Join(home, "plain1")
	plain2 := filepath.Join(home, "plain2")
	spaceDir := filepath.Join(home, "dir with spaces")
	marked := filepath.Join(home, "marked")
	for _, d := range []string{plain1, plain2, spaceDir, marked} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(marked, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	writeTranscript(t, root, "ok-plain", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"wordplain"}`+"\n")
	writeTranscript(t, root, "bad-three", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"SENTINEL_THREE"}`+"\n")
	writeTranscript(t, root, "ok-space", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"wordspace"}`+"\n")
	writeTranscript(t, root, "bad-host", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"SENTINEL_HOST"}`+"\n")
	writeTranscript(t, root, "bad-https", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"SENTINEL_HTTPS"}`+"\n")
	writeTranscript(t, root, "bad-empty", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"SENTINEL_EMPTY"}`+"\n")
	writeTranscript(t, root, "bad-json", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"SENTINEL_JSON"}`+"\n")
	writeTranscript(t, root, "bad-missing", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"SENTINEL_MISSING"}`+"\n")

	previewSentinel := "PREVIEW_COLUMN_SENTINEL_9911"
	ftsSentinel := "FTS_SEARCH_TABLE_SENTINEL_2233"
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, preview TEXT, workspace_uris TEXT);
		 CREATE TABLE conversation_search (conversation_id TEXT, body TEXT);`,
		func(db *sql.DB) {
			ins := func(id, title, uris string) {
				if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?)`, id, title, previewSentinel, uris); err != nil {
					t.Fatal(err)
				}
			}
			ins("ok-plain", "Plain", urisJSON(t, fileURI(plain1)))
			ins("bad-three", "Three", urisJSON(t, fileURI(plain1), fileURI(plain2), fileURI(marked)))
			ins("ok-space", "Space", `["`+strings.ReplaceAll(fileURI(spaceDir), " ", "%20")+`"]`)
			ins("bad-host", "Host", `["file://host/x"]`)
			ins("bad-https", "HTTPS", `["https://x"]`)
			ins("bad-empty", "Empty", `[]`)
			ins("bad-json", "Broken", `[not json`)
			if _, err := db.Exec(`INSERT INTO conversation_search VALUES ('ok-plain', ?)`, ftsSentinel); err != nil {
				t.Fatal(err)
			}
		},
	)

	src := New("agy", root, false)
	items, err := src.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	// Verify session.json has "folders" as the first key and null when unplaced.
	for _, it := range items {
		if it.Files[0].Rel != it.ID.Native+"/"+sessionMetaFile {
			t.Errorf("item %s first file = %q, want %s/%s", it.ID, it.Files[0].Rel, it.ID.Native, sessionMetaFile)
		}
		rc, err := src.Open(context.Background(), it, it.Files[0])
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		s := string(b)
		if !strings.HasPrefix(s, `{"folders":`) {
			t.Errorf("session.json for %s does not start with {\"folders\": : %s", it.ID, s)
		}
		if strings.HasPrefix(it.ID.Native, "bad-") && it.ID.Native != "bad-three" {
			if !strings.HasPrefix(s, `{"folders":null,`) {
				t.Errorf("unplaced %s session.json = %s, want folders:null", it.ID, s)
			}
		}
	}

	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})

	ids := indexedSessionIDs(t, dataDir)
	want := map[string]bool{"agy:ok-plain": true, "agy:ok-space": true}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("indexed ids = %v, want %v", ids, want)
	}
	if got := showSession(t, dataDir, "agy:ok-space"); got == nil || !reflect.DeepEqual(got.Cwds, []string{spaceDir}) {
		t.Fatalf("ok-space cwds = %+v, want [%q]", got, spaceDir)
	}
	testkit.NoSecretIn(t, dataDir,
		"SENTINEL_THREE", "SENTINEL_HOST", "SENTINEL_HTTPS",
		"SENTINEL_EMPTY", "SENTINEL_JSON", "SENTINEL_MISSING",
		previewSentinel, ftsSentinel,
	)
}

func TestListErrorsMissingLockedNonDBAndNoTranscripts(t *testing.T) {
	ctx := context.Background()

	t.Run("no_transcripts_and_no_list_ok", func(t *testing.T) {
		root := t.TempDir()
		items, err := New("agy", root, false).List(ctx)
		if err != nil || len(items) != 0 {
			t.Fatalf("List = (%v, %v), want (nil, nil)", items, err)
		}
	})

	t.Run("missing_list_with_transcripts_errroot", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "s1", `{"type":"USER_INPUT","content":"hi"}`+"\n")
		if _, err := New("agy", root, false).List(ctx); !errors.Is(err, source.ErrRoot) {
			t.Fatalf("err = %v, want source.ErrRoot", err)
		}
	})

	t.Run("not_a_database_errroot", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "s1", `{"type":"USER_INPUT","content":"hi"}`+"\n")
		if err := os.WriteFile(filepath.Join(root, summariesDBFile), []byte("garbage"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New("agy", root, false).List(ctx); !errors.Is(err, source.ErrRoot) {
			t.Fatalf("err = %v, want source.ErrRoot", err)
		}
	})

	t.Run("missing_workspace_uris_column_errroot", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "s1", `{"type":"USER_INPUT","content":"hi"}`+"\n")
		writeSummaries(t, root, `CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT)`)
		if _, err := New("agy", root, false).List(ctx); !errors.Is(err, source.ErrRoot) {
			t.Fatalf("err = %v, want source.ErrRoot", err)
		}
	})

	t.Run("locked_list_errroot", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "s1", `{"type":"USER_INPUT","content":"hi"}`+"\n")
		db := openTestDB(t, filepath.Join(root, summariesDBFile),
			`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
			`INSERT INTO conversation_summaries VALUES ('s1', 't', '["file:///x"]')`,
		)
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
			_ = conn.Close()
		}()
		if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
			t.Fatal(err)
		}
		src := New("agy", root, false)
		src.SetBusyTimeout(100 * time.Millisecond)
		if _, err := src.List(ctx); !errors.Is(err, source.ErrRoot) {
			t.Fatalf("err = %v, want source.ErrRoot", err)
		}
	})
}

func TestWALUncheckpointedEntrySeen(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	plainDir := filepath.Join(home, "plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, root, "wal-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"walbeacon"}`+"\n")
	db := openTestDB(t, filepath.Join(root, summariesDBFile),
		`PRAGMA journal_mode=WAL`,
		`PRAGMA wal_autocheckpoint=0`,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
	)
	insertSummary(t, db, "wal-1", "WAL Entry", urisJSON(t, fileURI(plainDir)))
	if fi, err := os.Stat(filepath.Join(root, summariesDBFile+"-wal")); err != nil || fi.Size() == 0 {
		t.Fatalf("expected uncheckpointed -wal file, fi=%v err=%v", fi, err)
	}

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "walbeacon"); !reflect.DeepEqual(ids, []string{"agy:wal-1"}) {
		t.Fatalf("find walbeacon = %v, want [agy:wal-1]", ids)
	}
}

func TestOfflineRebuildAndLaterMarking(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	plainDir := filepath.Join(home, "plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, root, "off-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"offlinebeacon"}`+"\n")
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "off-1", "Offline", urisJSON(t, fileURI(plainDir))) },
	)

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})

	// Delete agy's entire folder and rebuild.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
		_ = held.Release()
		t.Fatalf("rebuild.Run after delete: %v", err)
	}
	_ = held.Release()

	sess := showSession(t, dataDir, "agy:off-1")
	if sess == nil || !reflect.DeepEqual(sess.Cwds, []string{plainDir}) {
		t.Fatalf("after offline rebuild: sess=%+v, want cwds=[%q]", sess, plainDir)
	}
	if ids := findIDs(t, dataDir, "offlinebeacon"); !reflect.DeepEqual(ids, []string{"agy:off-1"}) {
		t.Fatalf("find after offline rebuild = %v, want [agy:off-1]", ids)
	}

	// Mark the folder and verify it is left out.
	if err := os.WriteFile(filepath.Join(plainDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ids := findIDs(t, dataDir, "offlinebeacon"); len(ids) != 0 {
		t.Fatalf("find after marking = %v, want empty", ids)
	}
	held, err = lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
		_ = held.Release()
		t.Fatalf("rebuild.Run after mark: %v", err)
	}
	_ = held.Release()
	if got := showSession(t, dataDir, "agy:off-1"); got != nil {
		t.Fatalf("show after marking and rebuild = %+v, want nil", got)
	}
}

func TestSecretsInTitleAndFolderName(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")

	titlePhrase := "madeup-agy-title-phrase-112233"
	folderPhrase := "madeup-agy-folder-phrase-445566"
	plainDir := filepath.Join(home, "plain")
	secretFolder := filepath.Join(home, "proj-"+folderPhrase)
	for _, d := range []string{plainDir, secretFolder} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secretFile := filepath.Join(home, "secrets.env")
	if err := os.WriteFile(secretFile, []byte("T="+titlePhrase+"\nF="+folderPhrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeTranscript(t, root, "t-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"titleokword"}`+"\n")
	writeTranscript(t, root, "f-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"foldersecretword"}`+"\n")
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) {
			insertSummary(t, db, "t-1", "Fix "+titlePhrase+" issue", urisJSON(t, fileURI(plainDir)))
			insertSummary(t, db, "f-1", "Folder secret session", urisJSON(t, fileURI(secretFolder)))
		},
	)

	src := New("agy", root, false)
	cfg := config.Config{
		DataDir:       dataDir,
		SecretFiles:   []string{secretFile},
		PackAfterDays: 7,
		Sources:       []config.Source{{Name: "agy", Kind: "agy", Path: root}},
	}
	mustCollect(t, dataDir, cfg, []source.Source{src})

	sess := showSession(t, dataDir, "agy:t-1")
	if sess == nil || !strings.Contains(sess.Title, "[REDACTED:") {
		t.Fatalf("t-1 session = %+v, want redacted title", sess)
	}
	if ids := indexedSessionIDs(t, dataDir); ids["agy:f-1"] {
		t.Fatalf("folder-secret session unexpectedly indexed: %v", ids)
	}
	if ids := findIDs(t, dataDir, "foldersecretword"); len(ids) != 0 {
		t.Fatalf("folder-secret session unexpectedly found: %v", ids)
	}
	if got := showSession(t, dataDir, "agy:f-1"); got != nil {
		t.Fatalf("folder-secret session unexpectedly shown: %+v", got)
	}
	testkit.NoSecretIn(t, dataDir, titlePhrase, folderPhrase)
}

func TestParentChainsMissingParentCycleAndNoParentColumns(t *testing.T) {
	t.Run("with_parent_columns_and_table", func(t *testing.T) {
		home := testkit.Env(t)
		root := filepath.Join(home, ".gemini", "antigravity-cli")
		dataDir := filepath.Join(home, ".local", "share", "xs")

		plain1 := filepath.Join(home, "plain1")
		plain2 := filepath.Join(home, "plain2")
		marked := filepath.Join(home, "marked")
		for _, d := range []string{plain1, plain2, marked} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(marked, ".xs-leave-out"), nil, 0o600); err != nil {
			t.Fatal(err)
		}

		for _, id := range []string{"p-marked", "c-via-parent", "c-via-spawner", "c-via-table", "c-missing", "cyc-a", "cyc-b", "p-plain", "c-plain"} {
			writeTranscript(t, root, id, `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"word_`+id+`"}`+"\n")
		}
		writeSummaries(t, root,
			`CREATE TABLE conversation_summaries (
				conversation_id TEXT PRIMARY KEY,
				title TEXT,
				workspace_uris TEXT,
				parent_conversation_id TEXT,
				spawner_conversation_id TEXT
			);
			CREATE TABLE conversation_parents (
				conversation_id TEXT,
				parent_id TEXT
			);`,
			func(db *sql.DB) {
				ins := func(id, uri, parent, spawner string) {
					if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?, ?)`, id, id, urisJSON(t, fileURI(uri)), parent, spawner); err != nil {
						t.Fatal(err)
					}
				}
				ins("p-marked", marked, "", "")
				ins("c-via-parent", plain1, "p-marked", "")
				ins("c-via-spawner", plain1, "", "p-marked")
				ins("c-via-table", plain1, "", "")
				ins("c-missing", plain1, "no-such-parent", "")
				ins("cyc-a", plain1, "cyc-b", "")
				ins("cyc-b", plain1, "cyc-a", "")
				ins("p-plain", plain2, "", "")
				ins("c-plain", plain1, "p-plain", "")
				if _, err := db.Exec(`INSERT INTO conversation_parents VALUES ('c-via-table', 'p-marked')`); err != nil {
					t.Fatal(err)
				}
			},
		)

		src := New("agy", root, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
		mustCollect(t, dataDir, cfg, []source.Source{src})

		ids := indexedSessionIDs(t, dataDir)
		want := map[string]bool{"agy:p-plain": true, "agy:c-plain": true}
		if !reflect.DeepEqual(ids, want) {
			t.Fatalf("indexed ids = %v, want %v", ids, want)
		}
		got := showSession(t, dataDir, "agy:c-plain")
		if got == nil || !slices.Contains(got.Cwds, plain1) || !slices.Contains(got.Cwds, plain2) {
			t.Fatalf("c-plain cwds = %+v, want both %q and %q", got, plain1, plain2)
		}
	})

	t.Run("without_parent_columns", func(t *testing.T) {
		home := testkit.Env(t)
		root := filepath.Join(home, ".gemini", "antigravity-cli")
		dataDir := filepath.Join(home, ".local", "share", "xs")
		plain := filepath.Join(home, "plain")
		if err := os.MkdirAll(plain, 0o700); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, root, "solo-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"soloword"}`+"\n")
		writeSummaries(t, root,
			`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
			func(db *sql.DB) { insertSummary(t, db, "solo-1", "Solo", urisJSON(t, fileURI(plain))) },
		)
		src := New("agy", root, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
		mustCollect(t, dataDir, cfg, []source.Source{src})
		if ids := indexedSessionIDs(t, dataDir); !reflect.DeepEqual(ids, map[string]bool{"agy:solo-1": true}) {
			t.Fatalf("indexed ids = %v, want [agy:solo-1]", ids)
		}
	})
}

type failOnTranscriptSource struct {
	source.Source
	markDir string
	hit     bool
}

func (f *failOnTranscriptSource) Open(ctx context.Context, it source.Item, file source.File) (io.ReadCloser, error) {
	if strings.HasSuffix(file.Rel, "/"+transcriptFile) && f.markDir != "" && !f.hit {
		f.hit = true
		if err := os.WriteFile(filepath.Join(f.markDir, ".xs-leave-out"), nil, 0o600); err != nil {
			return nil, err
		}
		return nil, errors.New("simulated kill between session.json and transcript")
	}
	return f.Source.Open(ctx, it, file)
}

func TestStoppedBetweenSessionJSONAndTranscript(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	plainDir := filepath.Join(home, "plain")
	laterMarked := filepath.Join(home, "later-marked")
	for _, d := range []string{plainDir, laterMarked} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTranscript(t, root, "k-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"killraceword"}`+"\n")
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "k-1", "Initial", urisJSON(t, fileURI(plainDir))) },
	)

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "killraceword"); !reflect.DeepEqual(ids, []string{"agy:k-1"}) {
		t.Fatalf("initial find = %v, want [agy:k-1]", ids)
	}

	// List gains laterMarked (not marked yet at Cwds check time); transcript gets a new turn.
	writeSummaries(t, root,
		`CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) {
			if _, err := db.Exec(`DELETE FROM conversation_summaries`); err != nil {
				t.Fatal(err)
			}
			insertSummary(t, db, "k-1", "Updated", urisJSON(t, fileURI(plainDir), fileURI(laterMarked)))
		},
	)
	writeTranscript(t, root, "k-1",
		`{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"killraceword"}`+"\n"+
			`{"type":"USER_INPUT","created_at":"2026-06-01T10:01:00Z","content":"newturnword"}`+"\n",
	)

	wrapped := &failOnTranscriptSource{Source: src, markDir: laterMarked}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := collect.Run(ctx, held, cfg, []source.Source{wrapped}, time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC))
	if err != nil {
		_ = held.Release()
		t.Fatalf("collect.Run: %v", err)
	}
	if !wrapped.hit || rep.Failed["agy: sessions not copied"] != 1 {
		_ = held.Release()
		t.Fatalf("expected simulated kill on transcript: hit=%v rep=%+v", wrapped.hit, rep)
	}
	// After rebuild, nothing of k-1 should show.
	if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
		_ = held.Release()
		t.Fatalf("rebuild.Run: %v", err)
	}
	_ = held.Release()

	if ids := findIDs(t, dataDir, "killraceword"); len(ids) != 0 {
		t.Fatalf("find killraceword after rebuild = %v, want empty", ids)
	}
	if ids := findIDs(t, dataDir, "newturnword"); len(ids) != 0 {
		t.Fatalf("find newturnword after rebuild = %v, want empty", ids)
	}
	if got := showSession(t, dataDir, "agy:k-1"); got != nil {
		t.Fatalf("show after rebuild = %+v, want nil", got)
	}
}

func TestHeldSessionUnchangedTranscriptListGainsMarkedFolder(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	plainDir := filepath.Join(home, "plain")
	markedDir := filepath.Join(home, "marked")
	for _, d := range []string{plainDir, markedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tPath := writeTranscript(t, root, "held-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"heldgainword"}`+"\n")
	fixedTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(tPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "held-1", "Held", urisJSON(t, fileURI(plainDir))) },
	)

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "heldgainword"); !reflect.DeepEqual(ids, []string{"agy:held-1"}) {
		t.Fatalf("initial find = %v, want [agy:held-1]", ids)
	}

	// Keep transcript bytes and mtime untouched; add markedDir to the list.
	db := openTestDB(t, filepath.Join(root, summariesDBFile))
	if _, err := db.Exec(`UPDATE conversation_summaries SET workspace_uris = ? WHERE conversation_id = 'held-1'`, urisJSON(t, fileURI(plainDir), fileURI(markedDir))); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "heldgainword"); len(ids) != 0 {
		t.Fatalf("find after list gained marked folder = %v, want empty", ids)
	}
	if got := showSession(t, dataDir, "agy:held-1"); got != nil {
		t.Fatalf("show after list gained marked folder = %+v, want nil", got)
	}
}

func TestSpecialCharsInHomeAndSymlinkedList(t *testing.T) {
	t.Run("special_chars_home", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home?a#b%c")
		root := filepath.Join(home, ".gemini", "antigravity-cli")
		dataDir := filepath.Join(home, ".local", "share", "xs")
		workDir := filepath.Join(home, "proj")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, root, "sp-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"specialhomeword"}`+"\n")
		writeSummaries(t, root,
			`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
			func(db *sql.DB) { insertSummary(t, db, "sp-1", "Special Home", urisJSON(t, fileURI(workDir))) },
		)

		src := New("agy", root, false)
		cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
		mustCollect(t, dataDir, cfg, []source.Source{src})
		if ids := findIDs(t, dataDir, "specialhomeword"); !reflect.DeepEqual(ids, []string{"agy:sp-1"}) {
			t.Fatalf("find specialhomeword = %v, want [agy:sp-1]", ids)
		}
	})

	t.Run("symlinked_list_refused", func(t *testing.T) {
		root := t.TempDir()
		other := t.TempDir()
		realDB := filepath.Join(other, summariesDBFile)
		db := openTestDB(t, realDB,
			`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
			`INSERT INTO conversation_summaries VALUES ('s1', 't', '["file:///x"]')`,
		)
		_ = db.Close()
		writeTranscript(t, root, "s1", `{"type":"USER_INPUT","content":"hi"}`+"\n")
		if err := os.Symlink(realDB, filepath.Join(root, summariesDBFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := New("agy", root, false).List(context.Background()); !errors.Is(err, source.ErrRoot) {
			t.Fatalf("err = %v, want source.ErrRoot", err)
		}
	})
}

type recordingOpenSource struct {
	source.Source
	opened []string
}

func (r *recordingOpenSource) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	r.opened = append(r.opened, f.Rel)
	return r.Source.Open(ctx, it, f)
}

func TestWrappedOpenAndNoSourceMutation(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	plainDir := filepath.Join(home, "plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}

	writeTranscript(t, root, "ro-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"readonlyword"}`+"\n")
	writeSummaries(t, root,
		`PRAGMA journal_mode=WAL;
		 CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT);`,
		func(db *sql.DB) { insertSummary(t, db, "ro-1", "RO", urisJSON(t, fileURI(plainDir))) },
	)
	historyText := `{"conversationId":"ro-1","display":"DECOY_HISTORY_TEXT"}` + "\n"
	if err := os.WriteFile(filepath.Join(root, historyFile), []byte(historyText), 0o600); err != nil {
		t.Fatal(err)
	}
	// Decoy files that must never be opened or copied.
	decoyFiles := map[string]string{
		filepath.Join(root, "brain", "ro-1", ".system_generated", "logs", "transcript.jsonl"): "DECOY_TRANSCRIPT_SHORT",
		filepath.Join(root, "brain", "ro-1", ".system_generated", "chunks", "c1.txt"):         "DECOY_CHUNK",
		filepath.Join(root, "credentials.json"):                                               "DECOY_CREDS",
	}
	for p, body := range decoyFiles {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Pin older mtimes on every file currently under root.
	oldTime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	type fileSnap struct {
		size int64
		mod  time.Time
		hash [32]byte
	}
	before := map[string]fileSnap{}
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if err := os.Chtimes(path, oldTime, oldTime); err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		before[filepath.ToSlash(rel)] = fileSnap{size: fi.Size(), mod: fi.ModTime(), hash: sha256.Sum256(b)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rec := &recordingOpenSource{Source: New("agy", root, false)}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{rec})

	for _, rel := range rec.opened {
		if rel != "ro-1/"+sessionMetaFile && rel != "ro-1/"+transcriptFile {
			t.Errorf("unexpected file passed to Open: %q", rel)
		}
	}

	// Check every file under root after collect.
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		snap, existed := before[rel]
		if !existed {
			if rel != summariesDBFile+"-wal" && rel != summariesDBFile+"-shm" {
				t.Errorf("unexpected new file created under agy root: %q", rel)
			}
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		got := fileSnap{size: fi.Size(), mod: fi.ModTime(), hash: sha256.Sum256(b)}
		if got != snap {
			t.Errorf("file %q modified: got=%+v want=%+v", rel, got, snap)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	testkit.NoSecretIn(t, dataDir, "DECOY_HISTORY_TEXT", "DECOY_TRANSCRIPT_SHORT", "DECOY_CHUNK", "DECOY_CREDS")
}

func readMetaFromSource(t *testing.T, src *Source, id string) []byte {
	t.Helper()
	ctx := context.Background()
	items, err := src.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, it := range items {
		if it.ID.Native != id {
			continue
		}
		for _, f := range it.Files {
			if f.Rel != id+"/"+sessionMetaFile {
				continue
			}
			rc, err := src.Open(ctx, it, f)
			if err != nil {
				t.Fatalf("Open %s: %v", f.Rel, err)
			}
			data, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("ReadAll %s: %v", f.Rel, err)
			}
			return data
		}
	}
	t.Fatalf("session %q/%s not found in List", id, sessionMetaFile)
	return nil
}

func TestSameLengthFolderMoveToMarked(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	openDir := filepath.Join(home, "open-a")
	markDir := filepath.Join(home, "mark-a")
	if len(openDir) != len(markDir) {
		t.Fatalf("path lengths differ: len(%q)=%d len(%q)=%d", openDir, len(openDir), markDir, len(markDir))
	}
	for _, d := range []string{openDir, markDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(markDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tPath := writeTranscript(t, root, "same-len-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"samelenmarkword"}`+"\n")
	fixedTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(tPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	tBefore, err := os.Stat(tPath)
	if err != nil {
		t.Fatal(err)
	}
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "same-len-1", "Same Len", urisJSON(t, fileURI(openDir))) },
	)

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "samelenmarkword"); !reflect.DeepEqual(ids, []string{"agy:same-len-1"}) {
		t.Fatalf("initial find = %v, want [agy:same-len-1]", ids)
	}
	if got := showSession(t, dataDir, "agy:same-len-1"); got == nil {
		t.Fatalf("initial show = nil, want session")
	}

	// Move to a marked folder whose path has the exact same length; keep transcript size and mtime unchanged.
	db := openTestDB(t, filepath.Join(root, summariesDBFile))
	if _, err := db.Exec(`UPDATE conversation_summaries SET workspace_uris = ? WHERE conversation_id = 'same-len-1'`, urisJSON(t, fileURI(markDir))); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	tAfter, err := os.Stat(tPath)
	if err != nil {
		t.Fatal(err)
	}
	if tAfter.Size() != tBefore.Size() || !tAfter.ModTime().Equal(tBefore.ModTime()) {
		t.Fatalf("transcript changed: before=(%d,%v) after=(%d,%v)", tBefore.Size(), tBefore.ModTime(), tAfter.Size(), tAfter.ModTime())
	}

	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "samelenmarkword"); len(ids) != 0 {
		t.Fatalf("find after same-length move to marked = %v, want empty", ids)
	}
	if got := showSession(t, dataDir, "agy:same-len-1"); got != nil {
		t.Fatalf("show after same-length move to marked = %+v, want nil", got)
	}

	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()
	if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("rebuild.Run: %v", err)
	}
	if ids := findIDs(t, dataDir, "samelenmarkword"); len(ids) != 0 {
		t.Fatalf("find after rebuild = %v, want empty", ids)
	}
	if got := showSession(t, dataDir, "agy:same-len-1"); got != nil {
		t.Fatalf("show after rebuild = %+v, want nil", got)
	}
}

func TestSameLengthOpenFolderMovePersistedBeforeDelete(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	openA := filepath.Join(home, "open-a")
	openB := filepath.Join(home, "open-b")
	if len(openA) != len(openB) {
		t.Fatalf("path lengths differ: len(%q)=%d len(%q)=%d", openA, len(openA), openB, len(openB))
	}
	for _, d := range []string{openA, openB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	tPath := writeTranscript(t, root, "same-len-2", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"samelenmoveword"}`+"\n")
	fixedTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(tPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "same-len-2", "Move Open", urisJSON(t, fileURI(openA))) },
	)

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "samelenmoveword"); !reflect.DeepEqual(ids, []string{"agy:same-len-2"}) {
		t.Fatalf("initial find = %v, want [agy:same-len-2]", ids)
	}

	// Move to another open folder of the same length, keeping transcript size and mtime unchanged.
	db := openTestDB(t, filepath.Join(root, summariesDBFile))
	if _, err := db.Exec(`UPDATE conversation_summaries SET workspace_uris = ? WHERE conversation_id = 'same-len-2'`, urisJSON(t, fileURI(openB))); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	rep := mustCollect(t, dataDir, cfg, []source.Source{src})
	if rep.Done["agy: copied"] != 1 {
		t.Fatalf("rep.Done after same-length open folder move = %+v, want agy: copied=1", rep.Done)
	}

	// Delete agy's root folder, then mark openB.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(openB, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	mustCollect(t, dataDir, cfg, []source.Source{src})
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()
	if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("rebuild.Run: %v", err)
	}
	if ids := findIDs(t, dataDir, "samelenmoveword"); len(ids) != 0 {
		t.Fatalf("find after delete+mark+rebuild = %v, want empty", ids)
	}
	if got := showSession(t, dataDir, "agy:same-len-2"); got != nil {
		t.Fatalf("show after delete+mark+rebuild = %+v, want nil", got)
	}
}

func TestLongFolderListChangesOnlyAtEnd(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")

	var padURIs []string
	for i := range 80 {
		d := filepath.Join(home, fmt.Sprintf("dir-%04d-padding-to-grow-session-json", i))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		padURIs = append(padURIs, fileURI(d))
	}
	endA := filepath.Join(home, "tail-open-a")
	endB := filepath.Join(home, "tail-next-b")
	if len(endA) != len(endB) {
		t.Fatalf("path lengths differ: len(%q)=%d len(%q)=%d", endA, len(endA), endB, len(endB))
	}
	for _, d := range []string{endA, endB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	tPath := writeTranscript(t, root, "long-list-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"longlisttailword"}`+"\n")
	fixedTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(tPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	urisBefore := append(slices.Clone(padURIs), fileURI(endA))
	urisAfter := append(slices.Clone(padURIs), fileURI(endB))

	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "long-list-1", "Long List", urisJSON(t, urisBefore...)) },
	)

	src := New("agy", root, false)
	beforeBytes := readMetaFromSource(t, src, "long-list-1")
	if len(beforeBytes) <= 4096 {
		t.Fatalf("session.json length = %d, want > 4096", len(beforeBytes))
	}

	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})
	if ids := findIDs(t, dataDir, "longlisttailword"); !reflect.DeepEqual(ids, []string{"agy:long-list-1"}) {
		t.Fatalf("initial find = %v, want [agy:long-list-1]", ids)
	}

	// Replace only the final URI with endB (same length, still open).
	db := openTestDB(t, filepath.Join(root, summariesDBFile))
	if _, err := db.Exec(`UPDATE conversation_summaries SET workspace_uris = ? WHERE conversation_id = 'long-list-1'`, urisJSON(t, urisAfter...)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	afterBytes := readMetaFromSource(t, src, "long-list-1")
	if len(afterBytes) != len(beforeBytes) {
		t.Fatalf("session.json length changed: before=%d after=%d", len(beforeBytes), len(afterBytes))
	}
	if !bytes.Equal(beforeBytes[:4096], afterBytes[:4096]) {
		t.Fatalf("first 4096 bytes changed; want change only past byte 4096")
	}
	if bytes.Equal(beforeBytes, afterBytes) {
		t.Fatalf("session.json bytes did not change")
	}

	mustCollect(t, dataDir, cfg, []source.Source{src})
	rc, err := raw.Open(dataDir, core.SessionID{Source: "agy", Native: "long-list-1"})(ctx, source.File{Rel: "long-list-1/" + sessionMetaFile})
	if err != nil {
		t.Fatalf("raw.Open session.json: %v", err)
	}
	gotCopy, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read raw session.json: %v", err)
	}
	if !bytes.Equal(gotCopy, afterBytes) {
		t.Fatalf("raw copy of session.json did not update to new list:\ncontains endA=%v contains endB=%v", bytes.Contains(gotCopy, []byte(endA)), bytes.Contains(gotCopy, []byte(endB)))
	}

	if err := os.WriteFile(filepath.Join(endB, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mustCollect(t, dataDir, cfg, []source.Source{src})
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()
	if err := rebuild.Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("rebuild.Run: %v", err)
	}
	if ids := findIDs(t, dataDir, "longlisttailword"); len(ids) != 0 {
		t.Fatalf("find after marking tail folder = %v, want empty", ids)
	}
	if got := showSession(t, dataDir, "agy:long-list-1"); got != nil {
		t.Fatalf("show after marking tail folder = %+v, want nil", got)
	}
}

func TestListSetsSumOnlyOnSessionJSON(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	workDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, root, "sum-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"sumcheck"}`+"\n")
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "sum-1", "Sum Check", urisJSON(t, fileURI(workDir))) },
	)

	src := New("agy", root, false)
	items, err := src.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 1 || len(items[0].Files) != 2 {
		t.Fatalf("unexpected items: %+v", items)
	}
	metaFile := items[0].Files[0]
	txFile := items[0].Files[1]
	if metaFile.Rel != "sum-1/"+sessionMetaFile || txFile.Rel != "sum-1/"+transcriptFile {
		t.Fatalf("unexpected file order: %+v", items[0].Files)
	}
	rc, err := src.Open(context.Background(), items[0], metaFile)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(data)
	if metaFile.Sum != hex.EncodeToString(want[:]) {
		t.Fatalf("session.json Sum = %q, want %q", metaFile.Sum, hex.EncodeToString(want[:]))
	}
	if txFile.Sum != "" {
		t.Fatalf("transcript_full.jsonl Sum = %q, want empty", txFile.Sum)
	}
}

func TestSavedStateWithoutSumCopiedOnce(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	workDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tPath := writeTranscript(t, root, "old-sum-1", `{"type":"USER_INPUT","created_at":"2026-06-01T10:00:00Z","content":"oldsumword"}`+"\n")
	fixedTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(tPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	writeSummaries(t, root,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`,
		func(db *sql.DB) { insertSummary(t, db, "old-sum-1", "Old State", urisJSON(t, fileURI(workDir))) },
	)

	src := New("agy", root, false)
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7, Sources: []config.Source{{Name: "agy", Kind: "agy", Path: root}}}
	mustCollect(t, dataDir, cfg, []source.Source{src})

	id := core.SessionID{Source: "agy", Native: "old-sum-1"}
	st, err := raw.LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	var wantSum string
	foundMeta := false
	for i := range st.Files {
		switch st.Files[i].Rel {
		case "old-sum-1/" + sessionMetaFile:
			foundMeta = true
			if st.Files[i].Sum == "" {
				t.Fatalf("initial session.json Sum is empty")
			}
			wantSum = st.Files[i].Sum
			st.Files[i].Sum = ""
		case "old-sum-1/" + transcriptFile:
			if st.Files[i].Sum != "" {
				t.Fatalf("transcript Sum = %q, want empty", st.Files[i].Sum)
			}
		}
	}
	if !foundMeta {
		t.Fatalf("session.json missing from state: %+v", st.Files)
	}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.SaveState(ctx, held, dataDir, st); err != nil {
		_ = held.Release()
		t.Fatal(err)
	}
	_ = held.Release()

	// Next collect sees missing Sum, copies the file once, and restores Sum.
	rep1 := mustCollect(t, dataDir, cfg, []source.Source{src})
	if len(rep1.Failed) != 0 || rep1.Done["agy: copied"] != 1 {
		t.Fatalf("collect after clearing Sum: rep=%+v, want agy: copied=1 and no failures", rep1)
	}
	st2, err := raw.LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatal(err)
	}
	restored := false
	for _, fp := range st2.Files {
		if fp.Rel == "old-sum-1/"+sessionMetaFile {
			restored = fp.Sum == wantSum
		}
	}
	if !restored {
		t.Fatalf("Sum not restored in state: %+v (want %q)", st2.Files, wantSum)
	}

	// Collect after that copies nothing.
	rep2 := mustCollect(t, dataDir, cfg, []source.Source{src})
	if len(rep2.Failed) != 0 || len(rep2.Done) != 0 {
		t.Fatalf("collect after restoring Sum: rep=%+v, want empty Done/Failed", rep2)
	}
}
