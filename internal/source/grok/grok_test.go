package grok

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"xs/internal/collect"
	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/source"
	"xs/internal/testkit"
)

func memOpener(files map[string]string) source.Opener {
	return func(_ context.Context, f source.File) (io.ReadCloser, error) {
		body, ok := files[f.Rel]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(body)), nil
	}
}

func itemFromFiles(srcName, native string, files map[string]string) source.Item {
	it := source.Item{ID: core.SessionID{Source: srcName, Native: native}}
	for rel, body := range files {
		it.Files = append(it.Files, source.File{Rel: rel, Size: int64(len(body))})
	}
	return it
}

func writeSessionFiles(t *testing.T, root, cwd, id string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(root, url.PathEscape(cwd), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

func mustCollect(t *testing.T, dataDir string, cfg config.Config, srcs []source.Source) collect.Report {
	t.Helper()
	ctx := context.Background()
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	defer func() { _ = held.Release() }()
	rep, err := collect.Run(ctx, held, cfg, srcs, time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("collect.Run: %v (rep=%+v)", err, rep)
	}
	return rep
}

func indexedSessionIDs(t *testing.T, dataDir string) map[string]bool {
	t.Helper()
	db, err := index.OpenRead(context.Background(), filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.SQL().QueryContext(context.Background(), `SELECT id FROM sessions`)
	if err != nil {
		t.Fatalf("query sessions: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan id: %v", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}
	return out
}

func TestParseAllLineTypesAndStableSeq(t *testing.T) {
	enc := url.PathEscape("/workspace/jam")
	baseDir := enc + "/sess-1/"

	created := "2026-03-07T16:13:20.123456789Z"
	lastActive := "2026-03-07T16:15:00.5Z"
	summary := `{"info":{"id":"sess-1","cwd":"/workspace/jam"},"generated_title":"Jam Finder","session_summary":"Fallback summary","created_at":"` + created + `","last_active_at":"` + lastActive + `","updated_at":"2026-03-07T16:14:00Z","session_kind":"interactive"}` + "\n"

	updates := strings.Join([]string{
		// First user_message_chunk wins (1772900001000 ms), second ignored.
		`{"timestamp":1772900001,"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"promptIndex":0}},"_meta":{"agentTimestampMs":1772900001250}}}`,
		`{"timestamp":1772900099,"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"promptIndex":0}},"_meta":{"agentTimestampMs":1772900099000}}}`,
		// tool_call c1 uses agentTimestampMs.
		`{"timestamp":1772900002,"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"c1"},"_meta":{"agentTimestampMs":1772900002500}}}`,
		// tool_call c2 uses fallback timestamp (seconds) because agentTimestampMs is absent.
		`{"timestamp":1772900003,"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"c2"}}}`,
		// tool_call_update c1 completed.
		`{"timestamp":1772900004,"method":"session/update","params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed"},"_meta":{"agentTimestampMs":1772900004000}}}`,
		// tool_call_update c2 failed.
		`{"timestamp":1772900005,"method":"session/update","params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"failed"},"_meta":{"agentTimestampMs":1772900005000}}}`,
		// backend_tool_call b1 matches kind.id, NOT kind.call_id.
		`{"timestamp":1772900006,"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"b1"},"_meta":{"agentTimestampMs":1772900006000}}}`,
		`{"timestamp":1772900007,"method":"session/update","params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"b1","status":"completed"},"_meta":{"agentTimestampMs":1772900007000}}}`,
		// Unmatched call_id should not be picked up.
		`{"timestamp":1772900088,"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"x9"},"_meta":{"agentTimestampMs":1772900088000}}}`,
		// Ignored malformed line in updates.jsonl.
		`{not json`,
	}, "\n") + "\n"

	historyLines := []string{
		`{"type":"system","content":"system instructions"}`,                                                                           // line 0: no turn
		`{"type":"user","content":"harness without prompt index"}`,                                                                    // line 1: harness, inherits created_at
		`{"type":"user","content":[{"type":"text","text":"<user_query>\nWhich shelf has the jam?\n</user_query>"}],"prompt_index":0}`, // line 2: user, tags stripped, time from promptIndex 0
		`{"type":"user","content":"auto context","prompt_index":1,"synthetic_reason":"resume"}`,                                       // line 3: harness (synthetic_reason), inherits promptIndex 0 time
		`{"type":"reasoning","content":"thinking hard"}`,                                                                              // line 4: no turn
		`{"type":"assistant","content":"Checking now.","tool_calls":[{"id":"c1","name":"read_file","arguments":"{\"path\":\"shelves.txt\"}"},{"id":"c2","name":"run_cmd","arguments":{"cmd":"ls"}}],"model_id":"example-model-2"}`, // line 5: assistant + 2 tool_calls
		`{"type":"tool_result","tool_call_id":"c1","content":"shelf 4: jam"}`,                                                                               // line 6: tool_result read_file
		`{"type":"tool_result","tool_call_id":"c2","content":"permission denied"}`,                                                                          // line 7: tool_result run_cmd (failed)
		`{"type":"backend_tool_call","kind":{"tool_type":"web_search","action":{"type":"search","query":"jam recipe"},"id":"b1"}}`,                          // line 8: name=web_search, text=query
		`{"type":"backend_tool_call","kind":{"tool_type":"x_search","call_id":"x9","input":"{\"query\":\"berries\"}","name":"x_keyword_search","id":"b2"}}`, // line 9: name=x_keyword_search, text=input, ignores call_id x9
		`{"type":"backend_tool_call","kind":{"tool_type":"file_view","action":{"type":"open","line":7},"id":"b3"}}`,                                         // line 10: name=file_view, text=action JSON
		`{"type":"tool_result","tool_call_id":"b1","content":"three recipes"}`,                                                                              // line 11: tool_result web_search
		`{"type":"mystery_future_type","content":"skip me"}`,                                                                                                // line 12: skipped
		`{broken json line`, // line 13: skipped
	}
	halfLine := `{"type":"user","prompt_index":2,"content":"cut off`
	history := strings.Join(historyLines, "\n") + "\n" + halfLine

	files := map[string]string{
		baseDir + summaryFile:     summary,
		baseDir + updatesFile:     updates,
		baseDir + chatHistoryFile: history,
	}

	src := New("grok", "", false)
	sessions, err := src.Parse(context.Background(), itemFromFiles("grok", "sess-1", files), memOpener(files))
	if err != nil {
		t.Fatalf("Parse(): %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("len(sessions) = %d, want 1", len(sessions))
	}
	s := sessions[0]
	if s.Engine != "grok" || s.Title != "Jam Finder" || s.Kind != core.KindConversation {
		t.Errorf("meta mismatch: engine=%q title=%q kind=%q", s.Engine, s.Title, s.Kind)
	}
	wantStart, _ := time.Parse(time.RFC3339Nano, created)
	wantEnd, _ := time.Parse(time.RFC3339Nano, lastActive)
	if !s.Started.Equal(wantStart) || !s.Ended.Equal(wantEnd) {
		t.Errorf("times: started=%v ended=%v, want %v / %v", s.Started, s.Ended, wantStart, wantEnd)
	}
	if s.Unplaced || !reflect.DeepEqual(s.Cwds, []string{"/workspace/jam"}) {
		t.Errorf("placement: unplaced=%v cwds=%v", s.Unplaced, s.Cwds)
	}
	// Unknown type (line 12) + broken line with \n (line 13) = 2; half line has no \n.
	if s.Skipped != 2 {
		t.Errorf("Skipped = %d, want 2", s.Skipped)
	}

	tP0 := time.UnixMilli(1772900001250).UTC()
	tC1 := time.UnixMilli(1772900002500).UTC()
	tC2 := time.Unix(1772900003, 0).UTC()
	tR1 := time.UnixMilli(1772900004000).UTC()
	tR2 := time.UnixMilli(1772900005000).UTC()
	tB1 := time.UnixMilli(1772900006000).UTC()
	tB1R := time.UnixMilli(1772900007000).UTC()

	wantTurns := []core.Turn{
		{Seq: 100, Time: wantStart, Role: core.RoleSystem, Text: "harness without prompt index"},
		{Seq: 200, Time: tP0, Role: core.RoleUser, Text: "Which shelf has the jam?"},
		{Seq: 300, Time: tP0, Role: core.RoleSystem, Text: "auto context"},
		{Seq: 500, Time: tP0, Role: core.RoleAssistant, Model: "example-model-2", Text: "Checking now."},
		{Seq: 501, Time: tC1, Role: core.RoleToolCall, Tool: "read_file", Model: "example-model-2", Text: `{"path":"shelves.txt"}`},
		{Seq: 502, Time: tC2, Role: core.RoleToolCall, Tool: "run_cmd", Model: "example-model-2", Text: `{"cmd":"ls"}`},
		{Seq: 600, Time: tR1, Role: core.RoleToolResult, Tool: "read_file", Text: "shelf 4: jam"},
		{Seq: 700, Time: tR2, Role: core.RoleToolResult, Tool: "run_cmd", Text: "permission denied", IsError: true},
		{Seq: 800, Time: tB1, Role: core.RoleToolCall, Tool: "web_search", Text: "jam recipe"},
		{Seq: 900, Time: tB1, Role: core.RoleToolCall, Tool: "x_keyword_search", Text: `{"query":"berries"}`},
		{Seq: 1000, Time: tB1, Role: core.RoleToolCall, Tool: "file_view", Text: `{"type":"open","line":7}`},
		{Seq: 1100, Time: tB1R, Role: core.RoleToolResult, Tool: "web_search", Text: "three recipes"},
	}
	if !reflect.DeepEqual(s.Turns, wantTurns) {
		t.Fatalf("turns mismatch:\ngot:  %+v\nwant: %+v", s.Turns, wantTurns)
	}

	// Complete the half line and append a new assistant line: earlier turn Seq numbers must stay identical.
	files[baseDir+chatHistoryFile] = strings.Join(historyLines, "\n") + "\n" +
		`{"type":"user","prompt_index":2,"content":"<user_query>Thanks!</user_query>"}` + "\n" +
		`{"type":"assistant","content":"Enjoy the jam.","model_id":"example-model-2"}` + "\n"

	sessions2, err := src.Parse(context.Background(), itemFromFiles("grok", "sess-1", files), memOpener(files))
	if err != nil {
		t.Fatalf("second Parse(): %v", err)
	}
	s2 := sessions2[0]
	if len(s2.Turns) != len(wantTurns)+2 {
		t.Fatalf("len(s2.Turns) = %d, want %d", len(s2.Turns), len(wantTurns)+2)
	}
	for i := range wantTurns {
		if s2.Turns[i] != wantTurns[i] {
			t.Errorf("turn %d changed after append: got %+v want %+v", i, s2.Turns[i], wantTurns[i])
		}
	}
	if s2.Turns[len(wantTurns)].Seq != 1400 || s2.Turns[len(wantTurns)].Text != "Thanks!" {
		t.Errorf("completed line turn = %+v, want seq 1400 Thanks!", s2.Turns[len(wantTurns)])
	}
	if s2.Turns[len(wantTurns)+1].Seq != 1500 || s2.Turns[len(wantTurns)+1].Text != "Enjoy the jam." {
		t.Errorf("appended line turn = %+v, want seq 1500 Enjoy the jam.", s2.Turns[len(wantTurns)+1])
	}
}

func TestSummaryFallbacksMissingUpdatesLimitsAndPrev(t *testing.T) {
	enc := url.PathEscape("/workspace/app")
	baseDir := enc + "/s2/"
	longCall := strings.Repeat("a", maxToolCallRunes+50)
	longResult := strings.Repeat("b", maxToolResultRunes+50)
	files := map[string]string{
		baseDir + summaryFile: `{"info":{"id":"s2","cwd":"/workspace/app"},"session_summary":"Headless run","created_at":"not-a-date","updated_at":"2026-03-08T10:00:00Z","session_kind":"headless"}` + "\n",
		baseDir + chatHistoryFile: strings.Join([]string{
			`{"type":"assistant","content":"","tool_calls":[{"id":"t1","name":"write","arguments":"` + longCall + `"}],"model_id":"m1"}`,
			`{"type":"tool_result","tool_call_id":"t1","content":"` + longResult + `"}`,
		}, "\n") + "\n",
		baseDir + chatHistoryFile + ".prev-1": `{"type":"user","content":"ignored in parse"}` + "\n",
	}

	src := New("grok", "", false)
	it := itemFromFiles("grok", "s2", files)
	cwds, placement, err := src.Cwds(context.Background(), it, memOpener(files))
	if err != nil || placement != source.Placed || !reflect.DeepEqual(cwds, []string{"/workspace/app"}) {
		t.Fatalf("Cwds = (%v, %v, %v), want ([/workspace/app], placed, nil)", cwds, placement, err)
	}
	sessions, err := src.Parse(context.Background(), it, memOpener(files))
	if err != nil || len(sessions) != 1 {
		t.Fatalf("Parse = (%d, %v)", len(sessions), err)
	}
	s := sessions[0]
	if s.Title != "Headless run" || s.Kind != core.KindJob {
		t.Errorf("title=%q kind=%q", s.Title, s.Kind)
	}
	if !s.Started.IsZero() {
		t.Errorf("expected zero Started on unreadable created_at, got %v", s.Started)
	}
	wantEnd, _ := time.Parse(time.RFC3339, "2026-03-08T10:00:00Z")
	if !s.Ended.Equal(wantEnd) {
		t.Errorf("Ended = %v, want %v", s.Ended, wantEnd)
	}
	if len(s.Turns) != 2 {
		t.Fatalf("len(Turns) = %d, want 2", len(s.Turns))
	}
	if len(s.Turns[0].Text) != maxToolCallRunes || len(s.Turns[1].Text) != maxToolResultRunes {
		t.Errorf("truncation: call=%d result=%d", len(s.Turns[0].Text), len(s.Turns[1].Text))
	}

	// Prev-only history still satisfies Cwds placement check.
	prevOnly := map[string]string{
		baseDir + summaryFile:                 `{"info":{"id":"s2","cwd":"/workspace/app"}}` + "\n",
		baseDir + chatHistoryFile + ".prev-1": `{"type":"user","content":"old"}` + "\n",
	}
	cwds, placement, err = src.Cwds(context.Background(), itemFromFiles("grok", "s2", prevOnly), memOpener(prevOnly))
	if err != nil || placement != source.Placed || !reflect.DeepEqual(cwds, []string{"/workspace/app"}) {
		t.Fatalf("prev-only Cwds = (%v, %v, %v)", cwds, placement, err)
	}
}

func TestListAndOpenBoundaries(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if items, err := New("grok", missing, false).List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("missing root List = (%v, %v), want (nil, nil)", items, err)
	}

	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New("grok", blocked, false).List(ctx); !errors.Is(err, source.ErrRoot) {
		t.Fatalf("non-dir root List err = %v, want ErrRoot", err)
	}

	root := t.TempDir()
	// Folder without chat_history.jsonl is ignored.
	writeSessionFiles(t, root, "/workspace/nohist", "n1", map[string]string{
		summaryFile: `{"info":{"id":"n1","cwd":"/workspace/nohist"}}`,
		updatesFile: "",
	})
	// Symlinked encoded folder is ignored.
	target := filepath.Join(t.TempDir(), "target")
	writeSessionFiles(t, root, "/workspace/real", "r1", map[string]string{
		chatHistoryFile: `{"type":"user","prompt_index":0,"content":"hi"}` + "\n",
		summaryFile:     `{"info":{"id":"r1","cwd":"/workspace/real"}}`,
	})
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, url.PathEscape("/workspace/linkdir"))); err != nil {
		t.Fatal(err)
	}
	src := New("grok", root, false)
	items, err := src.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 1 || items[0].ID.Native != "r1" {
		t.Fatalf("List = %+v, want only r1", items)
	}

	enc := url.PathEscape("/workspace/real")
	for _, bad := range []string{
		enc + "/r1/auth.json",
		enc + "/r1/system_prompt.txt",
		enc + "/r1/events.jsonl",
		enc + "/r1/chat_history.jsonl.prev-1",
		"../auth.json",
		"auth.json",
	} {
		if rc, err := src.Open(ctx, items[0], source.File{Rel: bad}); err == nil {
			_ = rc.Close()
			t.Errorf("Open(%q) succeeded, want refusal", bad)
		}
	}
}

type recordingSource struct {
	inner source.Source
	mu    sync.Mutex
	opens []string
}

func (r *recordingSource) Name() string                                    { return r.inner.Name() }
func (r *recordingSource) List(ctx context.Context) ([]source.Item, error) { return r.inner.List(ctx) }
func (r *recordingSource) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, source.Placement, error) {
	return r.inner.Cwds(ctx, it, open)
}
func (r *recordingSource) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	return r.inner.Parse(ctx, it, open)
}
func (r *recordingSource) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	r.mu.Lock()
	r.opens = append(r.opens, f.Rel)
	r.mu.Unlock()
	return r.inner.Open(ctx, it, f)
}

func TestOpenAllowlistAndSymlinkRefusal(t *testing.T) {
	home := testkit.Env(t)
	grokHome := filepath.Join(home, ".grok")
	root := filepath.Join(grokHome, "sessions")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	workDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(grokHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Sensitive sibling file in ~/.grok.
	if err := os.WriteFile(filepath.Join(grokHome, "auth.json"), []byte(`{"token":"GROK_AUTH_SENTINEL"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	writeSessionFiles(t, root, workDir, "real-1", map[string]string{
		chatHistoryFile:     `{"type":"user","prompt_index":0,"content":"hello allowlistword"}` + "\n",
		updatesFile:         `{"timestamp":1772900000,"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"promptIndex":0}}}}` + "\n",
		summaryFile:         `{"info":{"id":"real-1","cwd":"` + workDir + `"},"created_at":"2026-03-07T16:13:20Z"}` + "\n",
		"auth.json":         `{"token":"SESS_AUTH_SENTINEL"}`,
		"system_prompt.txt": "SYS_PROMPT_SENTINEL",
		"events.jsonl":      "EVENTS_SENTINEL\n",
	})

	// Symlink named chat_history.jsonl must not be listed or followed.
	linkTarget := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(linkTarget, []byte(`{"type":"user","prompt_index":0,"content":"SYMLINK_LEAK_SENTINEL"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symDir := writeSessionFiles(t, root, workDir, "sym-1", map[string]string{
		summaryFile: `{"info":{"id":"sym-1","cwd":"` + workDir + `"}}` + "\n",
	})
	if err := os.Symlink(linkTarget, filepath.Join(symDir, chatHistoryFile)); err != nil {
		t.Fatal(err)
	}

	rawSrc := New("grok", root, false)
	rec := &recordingSource{inner: rawSrc}
	cfg := config.Config{
		DataDir:       dataDir,
		PackAfterDays: 7,
		Sources:       []config.Source{{Name: "grok", Kind: "grok", Path: root}},
	}
	mustCollect(t, dataDir, cfg, []source.Source{rec})

	for _, rel := range rec.opens {
		base := rel[strings.LastIndexByte(rel, '/')+1:]
		if !isAllowedBase(base) {
			t.Errorf("unexpected Open(%q)", rel)
		}
	}
	if len(rec.opens) == 0 {
		t.Fatal("expected Open to be called for real-1")
	}
	// Direct Open on the symlinked chat_history.jsonl must also refuse.
	symRel := url.PathEscape(workDir) + "/sym-1/" + chatHistoryFile
	if rc, err := rawSrc.Open(context.Background(), source.Item{}, source.File{Rel: symRel}); err == nil {
		_ = rc.Close()
		t.Errorf("Open(%q) followed symlink, want error", symRel)
	}

	ids := indexedSessionIDs(t, dataDir)
	if !ids["grok:real-1"] || ids["grok:sym-1"] {
		t.Errorf("indexed IDs = %v, want only grok:real-1", ids)
	}
	testkit.NoSecretIn(t, dataDir, "GROK_AUTH_SENTINEL", "SESS_AUTH_SENTINEL", "SYS_PROMPT_SENTINEL", "EVENTS_SENTINEL", "SYMLINK_LEAK_SENTINEL")
}

func TestCollectLeaveOutByPathOrInfoCwd(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".grok", "sessions")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	marked := filepath.Join(home, "secret-dir")
	plain := filepath.Join(home, "plain-dir")
	for _, d := range []string{marked, plain} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(marked, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Marked by encoded folder path only; info.cwd points to plain.
	writeSessionFiles(t, root, marked, "by-path", map[string]string{
		chatHistoryFile: `{"type":"user","prompt_index":0,"content":"MARKED_BY_PATH_WORD"}` + "\n",
		summaryFile:     `{"info":{"id":"by-path","cwd":"` + plain + `"}}` + "\n",
	})
	// Marked by info.cwd only; encoded folder path points to plain.
	writeSessionFiles(t, root, plain, "by-cwd", map[string]string{
		chatHistoryFile: `{"type":"user","prompt_index":0,"content":"MARKED_BY_CWD_WORD"}` + "\n",
		summaryFile:     `{"info":{"id":"by-cwd","cwd":"` + marked + `"}}` + "\n",
	})
	// Control session in plain folder by both.
	writeSessionFiles(t, root, plain, "plain-ok", map[string]string{
		chatHistoryFile: `{"type":"user","prompt_index":0,"content":"PLAIN_ALLOWED_WORD"}` + "\n",
		summaryFile:     `{"info":{"id":"plain-ok","cwd":"` + plain + `"}}` + "\n",
	})

	cfg := config.Config{
		DataDir:       dataDir,
		PackAfterDays: 7,
		Sources:       []config.Source{{Name: "grok", Kind: "grok", Path: root}},
	}
	mustCollect(t, dataDir, cfg, []source.Source{New("grok", root, false)})

	ids := indexedSessionIDs(t, dataDir)
	if !ids["grok:plain-ok"] || ids["grok:by-path"] || ids["grok:by-cwd"] {
		t.Errorf("indexed IDs = %v, want only grok:plain-ok", ids)
	}
	testkit.NoSecretIn(t, dataDir, "MARKED_BY_PATH_WORD", "MARKED_BY_CWD_WORD")
}

func TestCollectMissingBrokenAndEmptyCwdSummary(t *testing.T) {
	cases := []struct {
		name    string
		summary *string
	}{
		{name: "missing", summary: nil},
		{name: "broken_json", summary: ptr("{not valid json")},
		{name: "no_info_cwd", summary: ptr(`{"info":{"id":"s1"}}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			root := filepath.Join(home, ".grok", "sessions")
			dataDir := filepath.Join(home, ".local", "share", "xs")
			workDir := filepath.Join(home, "work")
			if err := os.MkdirAll(workDir, 0o700); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				chatHistoryFile: `{"type":"user","prompt_index":0,"content":"RETRY_SUMMARY_WORD"}` + "\n",
			}
			if tc.summary != nil {
				files[summaryFile] = *tc.summary
			}
			dir := writeSessionFiles(t, root, workDir, "s1", files)

			cfg := config.Config{
				DataDir:       dataDir,
				PackAfterDays: 7,
				Sources:       []config.Source{{Name: "grok", Kind: "grok", Path: root}},
			}
			src := New("grok", root, false)
			rep := mustCollect(t, dataDir, cfg, []source.Source{src})
			if !rep.Complete {
				t.Fatalf("first collect not complete: %+v", rep)
			}
			if ids := indexedSessionIDs(t, dataDir); ids["grok:s1"] {
				t.Fatalf("session indexed before valid summary.json")
			}
			testkit.NoSecretIn(t, dataDir, "RETRY_SUMMARY_WORD")

			// Repair summary.json; next collect must take it.
			whole := `{"info":{"id":"s1","cwd":"` + workDir + `"},"created_at":"2026-03-07T10:00:00Z"}` + "\n"
			if err := os.WriteFile(filepath.Join(dir, summaryFile), []byte(whole), 0o600); err != nil {
				t.Fatal(err)
			}
			rep = mustCollect(t, dataDir, cfg, []source.Source{src})
			if !rep.Complete {
				t.Fatalf("second collect not complete: %+v", rep)
			}
			if ids := indexedSessionIDs(t, dataDir); !ids["grok:s1"] {
				t.Fatalf("session not indexed after repairing summary.json: %v", ids)
			}
		})
	}
}

func TestCollectSubagentStaysOut(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".grok", "sessions")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	workDir := filepath.Join(home, "plain")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeSessionFiles(t, root, workDir, "sub-1", map[string]string{
		chatHistoryFile: `{"type":"user","prompt_index":0,"content":"SUBAGENT_SECRET_WORD"}` + "\n",
		summaryFile:     `{"info":{"id":"sub-1","cwd":"` + workDir + `"},"session_kind":"subagent"}` + "\n",
	})
	cfg := config.Config{
		DataDir:       dataDir,
		PackAfterDays: 7,
		Sources:       []config.Source{{Name: "grok", Kind: "grok", Path: root}},
	}
	mustCollect(t, dataDir, cfg, []source.Source{New("grok", root, false)})
	if ids := indexedSessionIDs(t, dataDir); ids["grok:sub-1"] {
		t.Fatalf("subagent session unexpectedly indexed: %v", ids)
	}
	testkit.NoSecretIn(t, dataDir, "SUBAGENT_SECRET_WORD")
}

func TestCollectScrubsUpdatesAndTitle(t *testing.T) {
	home := testkit.Env(t)
	root := filepath.Join(home, ".grok", "sessions")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	workDir := filepath.Join(home, "plain")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	knownKey := "ghp_MadeUpGrokUpdatesKey0123456789abc"
	titlePhrase := "madeup-grok-title-phrase-556677"
	secretFile := filepath.Join(home, "secrets.env")
	if err := os.WriteFile(secretFile, []byte("TITLE_TOKEN="+titlePhrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSessionFiles(t, root, workDir, "scrub-1", map[string]string{
		chatHistoryFile: `{"type":"user","prompt_index":0,"content":"normal prompt"}` + "\n",
		updatesFile:     `{"timestamp":1772900000,"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"` + knownKey + `"},"_meta":{"promptIndex":0}}}}` + "\n",
		summaryFile:     `{"info":{"id":"scrub-1","cwd":"` + workDir + `"},"generated_title":"Fix ` + titlePhrase + ` bug","created_at":"2026-03-07T10:00:00Z"}` + "\n",
	})
	cfg := config.Config{
		DataDir:       dataDir,
		SecretFiles:   []string{secretFile},
		PackAfterDays: 7,
		Sources:       []config.Source{{Name: "grok", Kind: "grok", Path: root}},
	}
	mustCollect(t, dataDir, cfg, []source.Source{New("grok", root, false)})
	if ids := indexedSessionIDs(t, dataDir); !ids["grok:scrub-1"] {
		t.Fatalf("expected grok:scrub-1 to be indexed, got %v", ids)
	}
	testkit.NoSecretIn(t, dataDir, knownKey, titlePhrase)
	for _, name := range []string{updatesFile, summaryFile} {
		rawBytes, err := os.ReadFile(filepath.Join(dataDir, "raw", "grok", url.PathEscape(workDir), "scrub-1", name))
		if err != nil {
			t.Fatalf("read raw %s: %v", name, err)
		}
		if !bytes.Contains(rawBytes, []byte("[REDACTED:")) {
			t.Errorf("expected redacted marker in raw %s, got %q", name, string(rawBytes))
		}
	}
}

func ptr(s string) *string { return &s }
