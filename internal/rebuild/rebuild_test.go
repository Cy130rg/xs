package rebuild

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/forget"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/scrub"
	"xs/internal/search"
	"xs/internal/source"
	"xs/internal/source/claude"
	"xs/internal/source/worker"
	"xs/internal/testkit"
)

func identityScrub(b []byte) ([]byte, error) { return b, nil }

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

func claudeLine(typ, sid, ts, cwd, role, text string) string {
	return fmt.Sprintf(`{"type":%q,"sessionId":%q,"timestamp":%q,"cwd":%q,"message":{"role":%q,"model":"example-model","content":[{"type":"text","text":%q}]}}`+"\n",
		typ, sid, ts, cwd, role, text)
}

func copyAll(t *testing.T, held *lock.Held, dataDir string, src source.Source) []source.Item {
	t.Helper()
	items, err := src.List(context.Background())
	if err != nil {
		t.Fatalf("src.List(%s): %v", src.Name(), err)
	}
	for _, it := range items {
		if _, err := raw.Copy(context.Background(), held, dataDir, src, it, identityScrub); err != nil {
			t.Fatalf("raw.Copy(%s): %v", it.ID, err)
		}
	}
	return items
}

func dumpDB(t *testing.T, path string) string {
	t.Helper()
	db, err := index.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	var b strings.Builder
	for _, q := range []string{
		`SELECT id, source, native_id, engine, room, cwd, title, parent, kind, worker, finished, started, ended, unplaced, skipped FROM sessions ORDER BY id`,
		`SELECT session_id, cwd FROM session_cwds ORDER BY session_id, cwd`,
		`SELECT session_id, seq, time, role, tool, model, cwd, branch, text, is_error FROM turns ORDER BY session_id, seq`,
	} {
		rows, err := db.SQL().Query(q)
		if err != nil {
			t.Fatalf("query %s: %v", q, err)
		}
		cols, _ := rows.Columns()
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				_ = rows.Close()
				t.Fatalf("scan: %v", err)
			}
			fmt.Fprintf(&b, "%v\n", vals)
		}
		_ = rows.Close()
	}
	return b.String()
}

func checkNoSecretInIndexFiles(t *testing.T, dataDir string, words ...string) {
	t.Helper()
	stage := t.TempDir()
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dataDir, err)
	}
	matched := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), index.FileName) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dataDir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		writeFile(t, filepath.Join(stage, e.Name()), string(data))
		matched++
	}
	if matched == 0 {
		t.Fatalf("no files matching %s* in %s", index.FileName, dataDir)
	}
	testkit.NoSecretIn(t, stage, words...)
}

func seedBasicClaude(t *testing.T, dataDir, projRoot, dir, sid, word string) (core.SessionID, source.Source) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	writeFile(t, filepath.Join(projRoot, "-proj-"+sid, sid+".jsonl"),
		claudeLine("user", sid, "2026-04-01T10:00:00Z", dir, "user", "note about "+word))
	src := claude.New("claude", projRoot, false)
	return core.SessionID{Source: "claude", Native: sid}, src
}

type hookSource struct {
	name    string
	cwdsFn  func(context.Context, source.Item, source.Opener) ([]string, source.Placement, error)
	parseFn func(context.Context, source.Item, source.Opener) ([]core.Session, error)
}

func (h *hookSource) Name() string                                { return h.name }
func (h *hookSource) List(context.Context) ([]source.Item, error) { return nil, nil }
func (h *hookSource) Open(context.Context, source.Item, source.File) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}
func (h *hookSource) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, source.Placement, error) {
	return h.cwdsFn(ctx, it, open)
}
func (h *hookSource) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	return h.parseFn(ctx, it, open)
}

func writeFakeRaw(t *testing.T, held *lock.Held, dataDir, srcName, native, rel string, content []byte) source.Item {
	t.Helper()
	src := &hookSource{name: srcName}
	it := source.Item{
		ID:       core.SessionID{Source: srcName, Native: native},
		Files:    []source.File{{Rel: rel, Size: int64(len(content))}},
		Modified: time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC),
	}
	srcCopy := rawTestSrc{name: srcName, data: map[string][]byte{rel: content}}
	if _, err := raw.Copy(context.Background(), held, dataDir, srcCopy, it, identityScrub); err != nil {
		t.Fatalf("raw.Copy(%s): %v", it.ID, err)
	}
	_ = src
	return it
}

type rawTestSrc struct {
	name string
	data map[string][]byte
}

func (r rawTestSrc) Name() string                                { return r.name }
func (r rawTestSrc) List(context.Context) ([]source.Item, error) { return nil, nil }
func (r rawTestSrc) Open(_ context.Context, _ source.Item, f source.File) (io.ReadCloser, error) {
	b, ok := r.data[f.Rel]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (r rawTestSrc) Cwds(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
	return nil, source.Unplaced, nil
}
func (r rawTestSrc) Parse(context.Context, source.Item, source.Opener) ([]core.Session, error) {
	return nil, nil
}

func TestRunRealStoreAndIdempotent(t *testing.T) {
	ctx := context.Background()
	root := testkit.TempDir(t)
	dataDir := filepath.Join(root, "data")
	claudeRoot := filepath.Join(root, "claude-projects")
	goneRoot := filepath.Join(root, "gone-projects")
	workerRoot := filepath.Join(root, "worker-drop")
	roomRoot := filepath.Join(root, "rooms")
	roomAlpha := filepath.Join(roomRoot, "alpha")
	roomBeta := filepath.Join(root, "beta")
	writeFile(t, filepath.Join(roomAlpha, ".room"), "")
	if err := os.MkdirAll(filepath.Join(roomBeta, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(roomBeta, "sub")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Plain session with subagent.
	writeFile(t, filepath.Join(claudeRoot, "-alpha", "plain-1.jsonl"),
		claudeLine("user", "plain-1", "2026-04-01T10:00:00Z", roomAlpha, "user", "plainwordone"))
	writeFile(t, filepath.Join(claudeRoot, "-alpha", "plain-1", "subagents", "agent-1.jsonl"),
		claudeLine("assistant", "plain-1", "2026-04-01T10:01:00Z", roomAlpha, "assistant", "subagentwordtwo"))

	// Packed session.
	writeFile(t, filepath.Join(claudeRoot, "-beta", "packed-1.jsonl"),
		claudeLine("user", "packed-1", "2026-04-01T11:00:00Z", subDir, "user", "packedwordthree"))

	// Session whose source folder will be deleted after raw copy.
	writeFile(t, filepath.Join(goneRoot, "-beta", "gone-1.jsonl"),
		claudeLine("user", "gone-1", "2026-04-01T12:00:00Z", roomBeta, "user", "gonewordfour"))

	// Worker session.
	writeFile(t, filepath.Join(workerRoot, "job-1.jsonl"),
		`{"type":"session","version":1,"engine":"claude","project":"workerroom","cwd":"`+roomAlpha+`","title":"Worker Job","started":"2026-04-01T13:00:00Z"}`+"\n"+
			`{"type":"turn","time":"2026-04-01T13:00:01Z","role":"user","text":"workerwordfive"}`+"\n"+
			`{"type":"end","time":"2026-04-01T13:00:02Z"}`+"\n")

	held := takeLock(t, dataDir)
	claudeSrc := claude.New("claude", claudeRoot, false)
	goneSrc := claude.New("gone", goneRoot, false)
	workerSrc := worker.New("work", workerRoot, true)
	copyAll(t, held, dataDir, claudeSrc)
	copyAll(t, held, dataDir, goneSrc)
	copyAll(t, held, dataDir, workerSrc)
	if err := raw.Pack(ctx, held, dataDir, core.SessionID{Source: "claude", Native: "packed-1"}); err != nil {
		t.Fatalf("raw.Pack: %v", err)
	}
	if err := os.RemoveAll(goneRoot); err != nil {
		t.Fatalf("RemoveAll(goneRoot): %v", err)
	}

	cfg := config.Config{
		DataDir: dataDir,
		Sources: []config.Source{
			{Name: "claude", Kind: "claude", Path: claudeRoot, Worker: false},
			{Name: "gone", Kind: "claude", Path: goneRoot, Worker: false},
			{Name: "work", Kind: "worker", Path: workerRoot, Worker: true},
		},
		Rooms: []config.RoomRule{{Root: roomRoot, Marker: ".room"}},
	}
	sources := []source.Source{claudeSrc, goneSrc, workerSrc}
	if err := Run(ctx, held, cfg, sources); err != nil {
		t.Fatalf("Run #1: %v", err)
	}

	idxPath := filepath.Join(dataDir, index.FileName)
	db, err := index.OpenRead(ctx, idxPath)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	for _, tc := range []struct {
		word, room string
		worker     bool
	}{
		{"plainwordone", roomAlpha, false},
		{"subagentwordtwo", roomAlpha, false},
		{"packedwordthree", roomBeta, false},
		{"gonewordfour", roomBeta, false},
		{"workerwordfive", "workerroom", true},
	} {
		res, err := search.Find(ctx, db, dataDir, tc.word, (search.Filter{AllRooms: true, Workers: tc.worker}).WithSources([]config.Source{{Name: "claude"}, {Name: "gone"}, {Name: "work", Worker: true, Hidden: true}}), 5, leaveout.Markers(nil))
		if err != nil || len(res.Hits) != 1 {
			t.Errorf("Find(%q, worker=%v) = %d hits, err=%v; want 1", tc.word, tc.worker, len(res.Hits), err)
			continue
		}
		if res.Hits[0].Session.Room != tc.room || res.Hits[0].Session.Worker != tc.worker {
			t.Errorf("Find(%q) room=%q worker=%v, want room=%q worker=%v",
				tc.word, res.Hits[0].Session.Room, res.Hits[0].Session.Worker, tc.room, tc.worker)
		}
	}
	_ = db.Close()

	firstDump := dumpDB(t, idxPath)
	if err := Run(ctx, held, cfg, sources); err != nil {
		t.Fatalf("Run #2: %v", err)
	}
	if secondDump := dumpDB(t, idxPath); firstDump != secondDump {
		t.Fatalf("second Run changed rows:\nfirst:\n%s\nsecond:\n%s", firstDump, secondDump)
	}
}

func TestRunScrubsLateAddedSecretAndGuess(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	secretKey := "madeup-lantern-secret-94817263"
	titleGuessTok := "q7X9mK2pL4vN8wR3y" + "T6bF1hJ5cD0zS2gW9eA"
	turnGuessTok := "p4R8nW1xM6kQ9vB2t" + "Y5jH3fC7dG0zL8sK4uE"
	for _, tok := range []string{titleGuessTok, turnGuessTok} {
		if b, err := scrub.Known([]byte(tok)); err != nil || string(b) != tok {
			t.Fatalf("scrub.Known unexpectedly altered %q -> %q (err=%v)", tok, b, err)
		}
		if b, err := scrub.Secrets([]byte(tok), []string{secretKey}); err != nil || string(b) != tok {
			t.Fatalf("scrub.Secrets unexpectedly altered %q -> %q (err=%v)", tok, b, err)
		}
		if g, err := scrub.Guess(tok); err != nil || g == tok {
			t.Fatalf("scrub.Guess did not redact %q (got=%q err=%v)", tok, g, err)
		}
	}
	secretDir := filepath.Join(root, "proj-"+secretKey)
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}

	sid := "sec-1"
	lines := fmt.Sprintf(`{"type":"custom-title","sessionId":%q,"customTitle":"lanternnote %s %s"}`+"\n", sid, secretKey, titleGuessTok) +
		claudeLine("user", sid, "2026-04-01T10:00:00Z", secretDir, "user", "turnvisibleword "+secretKey+" "+turnGuessTok) +
		fmt.Sprintf(`{"type":"assistant","sessionId":%q,"timestamp":"2026-04-01T10:00:01Z","cwd":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"shell","input":{"cmd":"ls"}}]}}`+"\n", sid, secretDir) +
		fmt.Sprintf(`{"type":"user","sessionId":%q,"timestamp":"2026-04-01T10:00:02Z","cwd":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"toolresultword %s","is_error":false}]}}`+"\n", sid, secretDir, secretKey)
	writeFile(t, filepath.Join(projRoot, "-sec", sid+".jsonl"), lines)

	// Subagent in a separate raw dir to verify Sessions never scrubs ID or Parent.
	subParent := "parent-" + secretKey
	writeFile(t, filepath.Join(projRoot, "-sec", subParent+".jsonl"),
		claudeLine("user", subParent, "2026-04-01T10:00:00Z", secretDir, "user", "hello"))
	writeFile(t, filepath.Join(projRoot, "-sec", subParent, "subagents", "agent-1.jsonl"),
		claudeLine("assistant", subParent, "2026-04-01T10:00:01Z", secretDir, "assistant", "sub"))

	held := takeLock(t, dataDir)
	src := claude.New("claude", projRoot, false)
	items, err := src.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var subItem source.Item
	for _, it := range items {
		if it.ID.Native == sid {
			if _, err := raw.Copy(ctx, held, dataDir, src, it, identityScrub); err != nil {
				t.Fatal(err)
			}
		} else if it.ID.Native == subParent {
			subItem = it
		}
	}

	secretFile := filepath.Join(root, "secrets.txt")
	writeFile(t, secretFile, secretKey+"\n")

	cfg := config.Config{
		DataDir:     dataDir,
		SecretFiles: []string{secretFile},
		Sources:     []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
	}
	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	checkNoSecretInIndexFiles(t, dataDir, secretKey, titleGuessTok, turnGuessTok)

	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	var title string
	if err := db.SQL().QueryRow(`SELECT title FROM sessions WHERE id = ?`, "claude:"+sid).Scan(&title); err != nil {
		t.Fatalf("query title for %s: %v", sid, err)
	}
	for _, want := range []string{"lanternnote", "[REDACTED:known-secret]", "[REDACTED:high_entropy]"} {
		if !strings.Contains(title, want) {
			t.Errorf("title = %q, missing %q", title, want)
		}
	}
	rows, err := db.SQL().Query(`SELECT role, text FROM turns WHERE session_id = ? ORDER BY seq`, "claude:"+sid)
	if err != nil {
		t.Fatalf("query turns: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var sawUser, sawToolResult bool
	for rows.Next() {
		var role, text string
		if err := rows.Scan(&role, &text); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, "turnvisibleword") {
			sawUser = true
			for _, want := range []string{"[REDACTED:known-secret]", "[REDACTED:high_entropy]"} {
				if !strings.Contains(text, want) {
					t.Errorf("user turn = %q, missing %q", text, want)
				}
			}
		}
		if strings.Contains(text, "toolresultword") {
			sawToolResult = true
			if !strings.Contains(text, "[REDACTED:known-secret]") {
				t.Errorf("tool_result turn = %q, missing [REDACTED:known-secret]", text)
			}
		}
	}
	if !sawUser || !sawToolResult {
		t.Errorf("missing expected turns: sawUser=%v sawToolResult=%v", sawUser, sawToolResult)
	}

	// Verify Sessions leaves ID and Parent untouched.
	dataDir2 := filepath.Join(root, "data2")
	held2 := takeLock(t, dataDir2)
	if _, err := raw.Copy(ctx, held2, dataDir2, src, subItem, identityScrub); err != nil {
		t.Fatal(err)
	}
	cfg2 := cfg
	cfg2.DataDir = dataDir2
	got, err := Sessions(ctx, cfg2, []string{secretKey}, src, subItem)
	if err != nil || len(got) != 2 {
		t.Fatalf("Sessions: len=%d err=%v", len(got), err)
	}
	if got[0].ID.Native != subParent || got[1].Parent != "claude:"+subParent {
		t.Errorf("ID/Parent scrubbed: main=%q sub.Parent=%q", got[0].ID, got[1].Parent)
	}
}

func TestSessionsRoomWithoutCwd(t *testing.T) {
	ctx := context.Background()
	root := testkit.TempDir(t)
	dataDir := filepath.Join(root, "data")
	roomRoot := filepath.Join(root, "rooms")
	roomAlpha := filepath.Join(roomRoot, "alpha")
	writeFile(t, filepath.Join(roomAlpha, ".room"), "")

	cfg := config.Config{
		DataDir: dataDir,
		Rooms:   []config.RoomRule{{Root: roomRoot, Marker: ".room"}},
	}
	it := source.Item{ID: core.SessionID{Source: "custom", Native: "r1"}}

	t.Run("inherits_first_session_room", func(t *testing.T) {
		src := &hookSource{
			name: "custom",
			parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
				return []core.Session{
					{ID: it.ID, Kind: core.KindConversation, Cwd: roomAlpha},
					{ID: core.SessionID{Source: "custom", Native: "r1-sub"}, Kind: core.KindSubagent, Parent: it.ID.String()},
				}, nil
			},
		}
		got, err := Sessions(ctx, cfg, nil, src, it)
		if err != nil || len(got) != 2 {
			t.Fatalf("Sessions() len=%d err=%v", len(got), err)
		}
		if got[0].Room != roomAlpha || got[1].Room != roomAlpha {
			t.Fatalf("rooms = [%q, %q], want both %q", got[0].Room, got[1].Room, roomAlpha)
		}
	})

	t.Run("stays_without_room", func(t *testing.T) {
		src := &hookSource{
			name: "custom",
			parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
				return []core.Session{
					{ID: it.ID, Kind: core.KindConversation},
					{ID: core.SessionID{Source: "custom", Native: "r1-sub"}, Kind: core.KindSubagent, Parent: it.ID.String()},
				}, nil
			},
		}
		got, err := Sessions(ctx, cfg, nil, src, it)
		if err != nil || len(got) != 2 {
			t.Fatalf("Sessions() len=%d err=%v", len(got), err)
		}
		if got[0].Room != "" || got[1].Room != "" {
			t.Fatalf("rooms = [%q, %q], want both empty", got[0].Room, got[1].Room)
		}
	})
}

func TestRunMarkedFailureFailsClosed(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	goodDir := filepath.Join(root, "good")
	markedDir := filepath.Join(root, "marked-dir")
	lockedDir := filepath.Join(root, "locked-dir")
	for _, d := range []string{goodDir, markedDir, lockedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(markedDir, ".xs-leave-out"), "")
	writeFile(t, filepath.Join(projRoot, "-g", "good-1.jsonl"),
		claudeLine("user", "good-1", "2026-04-01T10:00:00Z", goodDir, "user", "goodkeptword"))
	writeFile(t, filepath.Join(projRoot, "-m", "markfail-1.jsonl"),
		claudeLine("user", "markfail-1", "2026-04-01T11:00:00Z", markedDir, "user", "markedsecretword")+
			claudeLine("user", "markfail-1", "2026-04-01T11:01:00Z", lockedDir, "user", "lockedsecretword"))

	held := takeLock(t, dataDir)
	src := claude.New("claude", projRoot, false)
	copyAll(t, held, dataDir, src)

	if err := os.Chmod(lockedDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o700) })

	cfg := config.Config{
		DataDir: dataDir,
		Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
	}
	err := Run(ctx, held, cfg, []source.Source{src})
	var se *SkippedError
	if !errors.As(err, &se) {
		t.Fatalf("Run() err = %v, want *SkippedError", err)
	}
	if len(se.IDs) != 0 || se.Unknown != 1 {
		t.Fatalf("SkippedError = %+v, want IDs=[] Unknown=1", se)
	}
	msg := se.Error()
	for _, leak := range []string{markedDir, lockedDir, "marked", "locked", "markfail-1"} {
		if strings.Contains(msg, leak) {
			t.Errorf("SkippedError.Error() leaked %q: %q", leak, msg)
		}
	}
	checkNoSecretInIndexFiles(t, dataDir, "markedsecretword", "lockedsecretword")

	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = 'claude:markfail-1'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("markfail-1 row count = %d (err=%v), want 0", n, err)
	}
	if r, err := search.Find(ctx, db, dataDir, "goodkeptword", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil)); err != nil || len(r.Hits) != 1 {
		t.Fatalf("goodkeptword hits = %d (err=%v), want 1", len(r.Hits), err)
	}
}

func TestRunForgottenAndFourLeftOutCases(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	secretKey := "madeup-dirkey-77331199"
	secretFile := filepath.Join(root, "secrets.txt")
	writeFile(t, secretFile, secretKey+"\n")

	keptDir := filepath.Join(root, "kept")
	normalDir := filepath.Join(root, "normal")
	noscanDir := filepath.Join(root, "private")
	noscanSecretDir := filepath.Join(noscanDir, "key-"+secretKey)
	for _, d := range []string{keptDir, normalDir, noscanDir, noscanSecretDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(noscanDir, ".xs-leave-out"), "")

	// Kept session.
	writeFile(t, filepath.Join(projRoot, "-kept", "kept-1.jsonl"),
		claudeLine("user", "kept-1", "2026-04-01T09:00:00Z", keptDir, "user", "keptvisibletoken"))
	// Forgotten session (still in raw/).
	writeFile(t, filepath.Join(projRoot, "-f", "forgot-1.jsonl"),
		claudeLine("user", "forgot-1", "2026-04-01T10:00:00Z", keptDir, "user", "forgottensecretword"))
	// Left-out 1: in .xs-leave-out folder.
	writeFile(t, filepath.Join(projRoot, "-p1", "lo-dir.jsonl"),
		claudeLine("user", "lo-dir", "2026-04-01T11:00:00Z", noscanDir, "user", "leftoutwordone"))
	// Left-out 2: main in normal folder, subagent in .xs-leave-out folder.
	writeFile(t, filepath.Join(projRoot, "-p2", "lo-sub.jsonl"),
		claudeLine("user", "lo-sub", "2026-04-01T12:00:00Z", normalDir, "user", "leftoutwordtwo"))
	writeFile(t, filepath.Join(projRoot, "-p2", "lo-sub", "subagents", "agent-1.jsonl"),
		claudeLine("assistant", "lo-sub", "2026-04-01T12:01:00Z", noscanDir, "assistant", "leftoutwordsub"))
	// Left-out 3: unplaced (empty cwd).
	writeFile(t, filepath.Join(projRoot, "-p3", "lo-unplaced.jsonl"),
		claudeLine("user", "lo-unplaced", "2026-04-01T13:00:00Z", "", "user", "leftoutwordthree"))
	// Left-out 4: in .xs-leave-out folder with a secret key in its path.
	writeFile(t, filepath.Join(projRoot, "-p4", "lo-secret.jsonl"),
		claudeLine("user", "lo-secret", "2026-04-01T14:00:00Z", noscanSecretDir, "user", "leftoutwordfour"))

	held := takeLock(t, dataDir)
	src := claude.New("claude", projRoot, false)
	copyAll(t, held, dataDir, src)
	writeFile(t, filepath.Join(dataDir, "forgotten.json"), `["claude:forgot-1"]`+"\n")

	cfg := config.Config{
		DataDir:     dataDir,
		SecretFiles: []string{secretFile},
		Sources:     []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}},
	}
	forbidden := []string{"forgottensecretword", "leftoutwordone", "leftoutwordtwo", "leftoutwordsub", "leftoutwordthree", "leftoutwordfour", secretKey}
	verify := func(label string) {
		t.Helper()
		checkNoSecretInIndexFiles(t, dataDir, forbidden...)
		db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatalf("%s OpenRead: %v", label, err)
		}
		defer func() { _ = db.Close() }()
		rec, err := search.Recent(ctx, db, dataDir, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 20, leaveout.Markers(nil))
		if err != nil {
			t.Fatalf("%s Recent: %v", label, err)
		}
		if len(rec.Sessions) != 1 || rec.Sessions[0].ID.Native != "kept-1" {
			t.Fatalf("%s Recent = %+v, want only claude:kept-1", label, rec.Sessions)
		}
		inDir, err := forget.InFolder(ctx, db, noscanDir)
		if err != nil {
			t.Fatalf("%s InFolder: %v", label, err)
		}
		want := []core.SessionID{{Source: "claude", Native: "lo-dir"}, {Source: "claude", Native: "lo-sub"}}
		if !reflect.DeepEqual(inDir, want) {
			t.Fatalf("%s InFolder = %v, want %v", label, inDir, want)
		}
		for _, native := range []string{"lo-unplaced", "lo-secret"} {
			var n int
			if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, "claude:"+native).Scan(&n); err != nil || n != 0 {
				t.Errorf("%s row count for %s = %d (err=%v), want 0", label, native, n, err)
			}
		}
	}

	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run #1: %v", err)
	}
	verify("first")
	list, err := leaveout.List(ctx, dataDir)
	if err != nil || !slices.Contains(list, noscanDir) {
		t.Fatalf("leaveout.List = %v (err=%v), want %s", list, err, noscanDir)
	}

	// Delete the marker and run again: sessions must stay left out.
	if err := os.Remove(filepath.Join(noscanDir, ".xs-leave-out")); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run #2: %v", err)
	}
	verify("after-marker-delete")

	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	_, ferr := forget.Folder(ctx, held, dataDir, db, noscanDir)
	if ferr == nil || !strings.Contains(ferr.Error(), "claude:lo-unplaced") || !strings.Contains(ferr.Error(), "claude:lo-secret") {
		t.Fatalf("forget.Folder err = %v, want both claude:lo-unplaced and claude:lo-secret named", ferr)
	}
}

func TestRunStopAtEveryStep(t *testing.T) {
	ctx := context.Background()
	makeFixture := func() (string, *lock.Held, config.Config, []source.Source) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		projRoot := filepath.Join(root, "projects")
		dir := filepath.Join(root, "work")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(projRoot, "-w", "s1.jsonl"),
			claudeLine("user", "s1", "2026-04-01T10:00:00Z", dir, "user", "beaconsharedword freshone"))
		writeFile(t, filepath.Join(projRoot, "-w", "s2.jsonl"),
			claudeLine("user", "s2", "2026-04-01T11:00:00Z", dir, "user", "beaconsharedword freshtwo"))
		held := takeLock(t, dataDir)
		src := claude.New("claude", projRoot, false)
		copyAll(t, held, dataDir, src)

		oldDB, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
		if err != nil {
			t.Fatal(err)
		}
		if err := oldDB.WriteSession(ctx, held, core.Session{
			ID: core.SessionID{Source: "claude", Native: "old"}, Engine: "claude", Cwd: dir, Cwds: []string{dir},
			Kind: core.KindConversation, Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "beaconsharedword"}},
		}); err != nil {
			t.Fatal(err)
		}
		_ = oldDB.Close()
		writeFile(t, filepath.Join(dataDir, index.FileName+".stale"), "stale")
		writeFile(t, filepath.Join(dataDir, fsx.TempPrefix+"old"), "tmp")
		cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
		return dataDir, held, cfg, []source.Source{src}
	}

	var steps []string
	dDir, dHeld, dCfg, dSrcs := makeFixture()
	if err := run(ctx, dHeld, dCfg, dSrcs, func(s string) error { steps = append(steps, s); return nil }); err != nil {
		t.Fatalf("discover steps: %v", err)
	}
	_ = dDir
	for _, want := range []string{"settle", "clean-before", "item:0", "item:1", "close-new", "remove-sidecars", "rename", "clean-after"} {
		if !slices.Contains(steps, want) {
			t.Fatalf("missing step %q in %v", want, steps)
		}
	}

	stopErr := errors.New("stop")
	for _, stopAt := range steps {
		t.Run(stopAt, func(t *testing.T) {
			dataDir, held, cfg, srcs := makeFixture()
			if err := run(ctx, held, cfg, srcs, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			}); !errors.Is(err, stopErr) {
				t.Fatalf("run stop %q: err=%v, want %v", stopAt, err, stopErr)
			}
			db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
			if err != nil {
				t.Fatalf("OpenRead after stop %q: %v", stopAt, err)
			}
			res, err := search.Find(ctx, db, dataDir, "beaconsharedword", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil))
			_ = db.Close()
			if err != nil || len(res.Hits) == 0 {
				t.Fatalf("beaconsharedword not found after stop %q: hits=%d err=%v", stopAt, len(res.Hits), err)
			}
			if err := Run(ctx, held, cfg, srcs); err != nil {
				t.Fatalf("recovery Run after stop %q: %v", stopAt, err)
			}
			db, err = index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			for _, w := range []string{"freshone", "freshtwo"} {
				if r, err := search.Find(ctx, db, dataDir, w, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil)); err != nil || len(r.Hits) != 1 {
					t.Errorf("Find(%q) after recovery: hits=%d err=%v", w, len(r.Hits), err)
				}
			}
			entries, _ := os.ReadDir(dataDir)
			for _, e := range entries {
				n := e.Name()
				if strings.HasPrefix(n, index.FileName+".") || n == index.FileName+"-journal" || n == index.FileName+"-wal" || n == index.FileName+"-shm" {
					t.Errorf("extra index file left behind: %s", n)
				}
			}
			if left, err := fsx.Leftovers(dataDir); err != nil || len(left) != 0 {
				t.Errorf("leftovers = %v (err=%v)", left, err)
			}
		})
	}
}

func TestRebuildKilledWriterHelper(t *testing.T) {
	if os.Getenv("XS_REBUILD_KILL_HELPER") != "1" {
		return
	}
	db, err := index.Open(context.Background(), os.Getenv("XS_REBUILD_KILL_PATH"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_, _ = db.SQL().Exec(`PRAGMA cache_size = 5`)
	tx, err := db.SQL().Begin()
	if err != nil {
		os.Exit(1)
	}
	_, _ = tx.Exec(`INSERT INTO sessions(id, source, native_id, engine) VALUES('claude:dirty', 'claude', 'dirty', 'claude')`)
	payload := strings.Repeat("Z", 4096)
	for i := range 60 {
		_, _ = tx.Exec(`INSERT INTO turns(session_id, seq, role, text) VALUES('claude:dirty', ?, 'user', ?)`, i+1, payload)
	}
	fmt.Println("DIRTY")
	_, _ = io.ReadAll(os.Stdin)
	os.Exit(0)
}

func TestRunOldIndexStates(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []string{"missing", "older", "corrupt", "hot_journal"} {
		t.Run(tc, func(t *testing.T) {
			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			projRoot := filepath.Join(root, "projects")
			_, src := seedBasicClaude(t, dataDir, projRoot, filepath.Join(root, "work"), "s1", "rebuiltstateword")
			held := takeLock(t, dataDir)
			copyAll(t, held, dataDir, src)
			idxPath := filepath.Join(dataDir, index.FileName)

			switch tc {
			case "older":
				db, err := index.Open(ctx, idxPath)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.SQL().Exec(`UPDATE meta SET value = '0' WHERE key = 'schema_version'`); err != nil {
					t.Fatal(err)
				}
				_ = db.Close()
			case "corrupt":
				writeFile(t, idxPath, "not a sqlite database")
			case "hot_journal":
				db, err := index.Open(ctx, idxPath)
				if err != nil {
					t.Fatal(err)
				}
				_ = db.Close()
				cmd := exec.Command(os.Args[0], "-test.run=^TestRebuildKilledWriterHelper$")
				cmd.Env = append(os.Environ(), "XS_REBUILD_KILL_HELPER=1", "XS_REBUILD_KILL_PATH="+idxPath)
				stdin, _ := cmd.StdinPipe()
				stdout, _ := cmd.StdoutPipe()
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				line, err := bufio.NewReader(stdout).ReadString('\n')
				if err != nil || strings.TrimSpace(line) != "DIRTY" {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					t.Fatalf("helper failed: %q %v", line, err)
				}
				if fi, err := os.Stat(idxPath + "-journal"); err != nil || fi.Size() == 0 {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					t.Fatalf("expected non-empty journal, err=%v", err)
				}
				_ = stdin.Close()
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}

			cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
			if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
				t.Fatalf("Run(%s): %v", tc, err)
			}
			db, err := index.OpenRead(ctx, idxPath)
			if err != nil {
				t.Fatalf("OpenRead: %v", err)
			}
			defer func() { _ = db.Close() }()
			if r, err := search.Find(ctx, db, dataDir, "rebuiltstateword", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil)); err != nil || len(r.Hits) != 1 {
				t.Fatalf("Find = %d hits, err=%v", len(r.Hits), err)
			}
			var integrity string
			if err := db.SQL().QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
				t.Fatalf("integrity_check = %q (err=%v)", integrity, err)
			}
			for _, suffix := range []string{".new", "-journal", "-wal", "-shm"} {
				if _, err := os.Lstat(idxPath + suffix); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected leftover %s%s", index.FileName, suffix)
				}
			}
		})
	}
}

func TestRunSkippedErrorNoPathLeak(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	workDir := filepath.Join(root, "work")
	_, claudeSrc := seedBasicClaude(t, dataDir, projRoot, workDir, "good-1", "goodreadableword")
	writeFile(t, filepath.Join(projRoot, "-bad", "bad-zst.jsonl"),
		claudeLine("user", "bad-zst", "2026-04-01T11:00:00Z", workDir, "user", "corruptword"))

	held := takeLock(t, dataDir)
	copyAll(t, held, dataDir, claudeSrc)

	// Corrupt a packed .zst copy.
	badZstID := core.SessionID{Source: "claude", Native: "bad-zst"}
	if err := raw.Pack(ctx, held, dataDir, badZstID); err != nil {
		t.Fatal(err)
	}
	zstPath := filepath.Join(dataDir, "raw", "claude", "-bad", "bad-zst.jsonl.zst")
	if err := os.WriteFile(zstPath, []byte("not-zstd"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Session where Cwds succeeds and Parse fails with path/folder in its error.
	parseFailID := core.SessionID{Source: "custom", Native: "pf-1"}
	writeFakeRaw(t, held, dataDir, "custom", "pf-1", "secretdir/leak.jsonl", []byte("x\n"))
	customSrc := &hookSource{
		name: "custom",
		cwdsFn: func(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
			return []string{workDir}, source.Placed, nil
		},
		parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
			return nil, errors.New("cannot read /private/topsecret-dir/leakfile.jsonl")
		},
	}

	// Raw session with source missing from settings.
	writeFakeRaw(t, held, dataDir, "removedsrc", "rem-1", "p/rem-1.jsonl", []byte("x\n"))
	// Damaged state file alongside valid items.
	writeFile(t, filepath.Join(dataDir, "state", "corrupt-state.json"), "{not json")

	cfg := config.Config{
		DataDir: dataDir,
		Sources: []config.Source{
			{Name: "claude", Kind: "claude", Path: projRoot},
			{Name: "custom", Kind: "claude", Path: workDir},
		},
	}
	err := Run(ctx, held, cfg, []source.Source{claudeSrc, customSrc})
	var se *SkippedError
	if !errors.As(err, &se) {
		t.Fatalf("Run() err = %v, want *SkippedError", err)
	}
	if !reflect.DeepEqual(se.IDs, []core.SessionID{parseFailID}) || se.Unknown != 3 {
		t.Fatalf("SkippedError = %+v, want IDs=[%s] Unknown=3", se, parseFailID)
	}
	msg := se.Error()
	if !strings.Contains(msg, fmt.Sprintf("%q", parseFailID.String())) || !strings.Contains(msg, "3") {
		t.Errorf("SkippedError.Error() = %q, missing quoted ID or count", msg)
	}
	for _, leak := range []string{"topsecret-dir", "leakfile.jsonl", ".zst", "corrupt-state.json", "secretdir", "left out", "forgotten"} {
		if strings.Contains(strings.ToLower(msg), strings.ToLower(leak)) {
			t.Errorf("SkippedError.Error() leaked %q: %q", leak, msg)
		}
	}

	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if r, err := search.Find(ctx, db, dataDir, "goodreadableword", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil)); err != nil || len(r.Hits) != 1 {
		t.Errorf("good session missing: hits=%d err=%v", len(r.Hits), err)
	}
}

func TestRunFatalCasesLeaveOldIndexUntouched(t *testing.T) {
	cases := []string{
		"nil_lock",
		"canceled_ctx",
		"canceled_mid",
		"bad_secrets",
		"bad_forgotten",
		"bad_leftout",
		"list_err_no_items",
		"new_index_write_err",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			projRoot := filepath.Join(root, "projects")
			workDir := filepath.Join(root, "work")
			_, claudeSrc := seedBasicClaude(t, dataDir, projRoot, workDir, "s1", "keepoldword")
			held := takeLock(t, dataDir)
			ctx := context.Background()

			idxPath := filepath.Join(dataDir, index.FileName)
			db, err := index.Open(ctx, idxPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.WriteSession(ctx, held, core.Session{
				ID: core.SessionID{Source: "claude", Native: "old"}, Engine: "claude", Cwd: workDir, Cwds: []string{workDir},
				Kind: core.KindConversation, Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "keepoldword"}},
			}); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			before, err := os.ReadFile(idxPath)
			if err != nil {
				t.Fatal(err)
			}

			cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
			srcs := []source.Source{claudeSrc}
			runHeld := held
			runCtx := ctx
			var after func(string) error

			switch tc {
			case "nil_lock":
				runHeld = nil
			case "canceled_ctx":
				var cancel context.CancelFunc
				runCtx, cancel = context.WithCancel(ctx)
				cancel()
			case "canceled_mid":
				copyAll(t, held, dataDir, claudeSrc)
				var cancel context.CancelFunc
				runCtx, cancel = context.WithCancel(ctx)
				after = func(s string) error {
					if s == "item:0" {
						cancel()
					}
					return nil
				}
			case "bad_secrets":
				cfg.SecretFiles = []string{filepath.Join(root, "does-not-exist.txt")}
			case "bad_forgotten":
				writeFile(t, filepath.Join(dataDir, "forgotten.json"), "{bad")
			case "bad_leftout":
				writeFile(t, filepath.Join(dataDir, "left-out.json"), "{bad")
			case "list_err_no_items":
				writeFile(t, filepath.Join(dataDir, "state", "only-bad.json"), "{bad")
			case "new_index_write_err":
				writeFakeRaw(t, held, dataDir, "bad", "b1", "p/b1.jsonl", []byte("x\n"))
				badSrc := &hookSource{
					name: "bad",
					cwdsFn: func(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
						return []string{workDir}, source.Placed, nil
					},
					parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
						return []core.Session{{ID: core.SessionID{Source: "bad", Native: "b1"}, Kind: "bogus"}}, nil
					},
				}
				cfg.Sources = append(cfg.Sources, config.Source{Name: "bad", Kind: "claude", Path: workDir})
				srcs = append(srcs, badSrc)
			}

			err = run(runCtx, runHeld, cfg, srcs, after)
			if err == nil {
				t.Fatalf("%s: expected error, got nil", tc)
			}
			var se *SkippedError
			if errors.As(err, &se) {
				t.Fatalf("%s: got *SkippedError %v, want fatal error", tc, se)
			}
			afterBytes, rerr := os.ReadFile(idxPath)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if !bytes.Equal(before, afterBytes) {
				t.Fatalf("%s: old index bytes changed", tc)
			}
			if _, serr := os.Lstat(idxPath + ".new"); !errors.Is(serr, os.ErrNotExist) {
				t.Fatalf("%s: .new file still exists (err=%v)", tc, serr)
			}
		})
	}
}

func TestRunLeftOutNoteAndUndo(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	dirA := filepath.Join(root, "folder-a")
	dirB := filepath.Join(root, "folder-b")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	writeFile(t, filepath.Join(projRoot, "-a", "noted-dir.jsonl"),
		claudeLine("user", "noted-dir", "2026-04-01T10:00:00Z", dirA, "user", "alphaoneword"))
	writeFile(t, filepath.Join(projRoot, "-a", "noted-unplaced.jsonl"),
		claudeLine("user", "noted-unplaced", "2026-04-01T11:00:00Z", dirA, "user", "betatwoword"))
	writeFile(t, filepath.Join(projRoot, "-a", "plain-kept.jsonl"),
		claudeLine("user", "plain-kept", "2026-04-01T12:00:00Z", dirA, "user", "gammathreeword"))

	held := takeLock(t, dataDir)
	src := claude.New("claude", projRoot, false)
	copyAll(t, held, dataDir, src)
	if err := leaveout.Add(ctx, held, dataDir, dirB); err != nil {
		t.Fatal(err)
	}
	notedDirID := core.SessionID{Source: "claude", Native: "noted-dir"}
	notedUnplacedID := core.SessionID{Source: "claude", Native: "noted-unplaced"}
	if err := raw.Note(ctx, held, dataDir, notedDirID, &raw.Placement{Cwds: []string{dirB}}); err != nil {
		t.Fatal(err)
	}
	if err := raw.Note(ctx, held, dataDir, notedUnplacedID, &raw.Placement{Unplaced: true}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
	idxPath := filepath.Join(dataDir, index.FileName)
	verify := func(label string) {
		t.Helper()
		checkNoSecretInIndexFiles(t, dataDir, "alphaoneword", "betatwoword")
		db, err := index.OpenRead(ctx, idxPath)
		if err != nil {
			t.Fatalf("%s OpenRead: %v", label, err)
		}
		defer func() { _ = db.Close() }()
		rec, err := search.Recent(ctx, db, dataDir, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 10, leaveout.Markers(nil))
		if err != nil {
			t.Fatalf("%s Recent: %v", label, err)
		}
		if len(rec.Sessions) != 1 || rec.Sessions[0].ID.Native != "plain-kept" {
			t.Fatalf("%s Recent = %+v, want only claude:plain-kept", label, rec.Sessions)
		}
		var nSess, nTurns int
		if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, notedDirID.String()).Scan(&nSess); err != nil || nSess != 1 {
			t.Fatalf("%s noted-dir sessions = %d (err=%v), want 1", label, nSess, err)
		}
		if err := db.SQL().QueryRow(`SELECT count(*) FROM turns WHERE session_id = ?`, notedDirID.String()).Scan(&nTurns); err != nil || nTurns != 0 {
			t.Fatalf("%s noted-dir turns = %d (err=%v), want 0", label, nTurns, err)
		}
		rows, err := db.SQL().Query(`SELECT cwd FROM session_cwds WHERE session_id = ? ORDER BY cwd`, notedDirID.String())
		if err != nil {
			t.Fatal(err)
		}
		var cwds []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			cwds = append(cwds, c)
		}
		_ = rows.Close()
		wantCwds := []string{dirA, dirB}
		slices.Sort(wantCwds)
		if !reflect.DeepEqual(cwds, wantCwds) {
			t.Fatalf("%s noted-dir cwds = %v, want %v", label, cwds, wantCwds)
		}
		for _, q := range []string{
			`SELECT count(*) FROM sessions WHERE id = ?`,
			`SELECT count(*) FROM session_cwds WHERE session_id = ?`,
			`SELECT count(*) FROM turns WHERE session_id = ?`,
		} {
			var n int
			if err := db.SQL().QueryRow(q, notedUnplacedID.String()).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%s noted-unplaced query %q = %d (err=%v), want 0", label, q, n, err)
			}
		}
	}

	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run #1: %v", err)
	}
	verify("first")

	if err := os.Remove(idxPath); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run #2 after delete: %v", err)
	}
	verify("after-delete")

	if err := leaveout.Undo(ctx, held, dataDir, dirB); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run #3 after undo: %v", err)
	}
	checkNoSecretInIndexFiles(t, dataDir, "betatwoword")
	db, err := index.OpenRead(ctx, idxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rec, err := search.Recent(ctx, db, dataDir, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatal(err)
	}
	var gotIDs []string
	for _, s := range rec.Sessions {
		gotIDs = append(gotIDs, s.ID.Native)
	}
	slices.Sort(gotIDs)
	if !reflect.DeepEqual(gotIDs, []string{"noted-dir", "plain-kept"}) {
		t.Fatalf("Recent after undo = %v, want [noted-dir plain-kept]", gotIDs)
	}
	res, err := search.Find(ctx, db, dataDir, "alphaoneword", (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil))
	if err != nil || len(res.Hits) != 1 || res.Hits[0].Session.ID != notedDirID {
		t.Fatalf("Find(alphaoneword) after undo = %+v (err=%v)", res.Hits, err)
	}
	shown, err := search.Show(ctx, db, dataDir, notedDirID.String(), search.Filter{AllRooms: true}, leaveout.Markers(nil))
	if err != nil || shown.Session == nil || len(shown.Session.Turns) != 1 || !strings.Contains(shown.Session.Turns[0].Text, "alphaoneword") {
		t.Fatalf("Show(noted-dir) after undo = %+v (err=%v)", shown.Session, err)
	}
}

func TestRunOlderIndexWithLeftOutNote(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	dirA := filepath.Join(root, "folder-a")
	dirB := filepath.Join(root, "folder-b")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(projRoot, "-a", "noted-old.jsonl"),
		claudeLine("user", "noted-old", "2026-04-01T10:00:00Z", dirA, "user", "oldersecretword"))
	writeFile(t, filepath.Join(projRoot, "-a", "kept-old.jsonl"),
		claudeLine("user", "kept-old", "2026-04-01T11:00:00Z", dirA, "user", "olderkeptword"))

	held := takeLock(t, dataDir)
	src := claude.New("claude", projRoot, false)
	copyAll(t, held, dataDir, src)
	if err := leaveout.Add(ctx, held, dataDir, dirB); err != nil {
		t.Fatal(err)
	}
	if err := raw.Note(ctx, held, dataDir, core.SessionID{Source: "claude", Native: "noted-old"}, &raw.Placement{Cwds: []string{dirB}}); err != nil {
		t.Fatal(err)
	}

	idxPath := filepath.Join(dataDir, index.FileName)
	oldDB, err := index.Open(ctx, idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.SQL().Exec(`UPDATE meta SET value = '0' WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	_ = oldDB.Close()
	if _, err := index.Open(ctx, idxPath); !errors.Is(err, index.ErrOldIndex) {
		t.Fatalf("index.Open on old schema = %v, want ErrOldIndex", err)
	}

	cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	checkNoSecretInIndexFiles(t, dataDir, "oldersecretword")
	db, err := index.OpenRead(ctx, idxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rec, err := search.Recent(ctx, db, dataDir, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Sessions) != 1 || rec.Sessions[0].ID.Native != "kept-old" {
		t.Fatalf("Recent = %+v, want only claude:kept-old", rec.Sessions)
	}
}

func TestNoteSurvivesRawOpsAndGoneAfterForget(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	dirA := filepath.Join(root, "folder-a")
	dirB := filepath.Join(root, "folder-b")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sid := "note-life"
	srcFile := filepath.Join(projRoot, "-a", sid+".jsonl")
	line1 := claudeLine("user", sid, "2026-04-01T10:00:00Z", dirA, "user", "first secretword")
	writeFile(t, srcFile, line1)

	held := takeLock(t, dataDir)
	src := claude.New("claude", projRoot, false)
	items := copyAll(t, held, dataDir, src)
	if len(items) != 1 {
		t.Fatalf("items = %v", items)
	}
	id := items[0].ID
	want := &raw.Placement{Cwds: []string{dirB}}
	if err := raw.Note(ctx, held, dataDir, id, want); err != nil {
		t.Fatal(err)
	}
	check := func(step string) {
		t.Helper()
		st, err := raw.LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatalf("%s LoadState: %v", step, err)
		}
		if !reflect.DeepEqual(st.LeftOut, want) {
			t.Fatalf("%s LeftOut = %+v, want %+v", step, st.LeftOut, want)
		}
	}

	writeFile(t, srcFile, line1+claudeLine("assistant", sid, "2026-04-01T10:01:00Z", dirA, "assistant", "second line"))
	items, err := src.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := raw.Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("raw.Copy longer: changed=%v err=%v", changed, err)
	}
	check("Copy")
	if err := raw.Pack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("raw.Pack: %v", err)
	}
	check("Pack")
	if err := raw.Unpack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("raw.Unpack: %v", err)
	}
	check("Unpack")
	scrubWord := func(b []byte) ([]byte, error) { return bytes.ReplaceAll(b, []byte("secretword"), []byte("[RED]")), nil }
	if err := raw.Rewrite(ctx, held, dataDir, id, scrubWord); err != nil {
		t.Fatalf("raw.Rewrite: %v", err)
	}
	check("Rewrite")

	cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := forget.Session(ctx, held, dataDir, db, id); err != nil {
		t.Fatalf("forget.Session: %v", err)
	}
	st, err := raw.LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState after forget: %v", err)
	}
	if st.LeftOut != nil || len(st.Files) != 0 {
		t.Fatalf("state after forget = %+v, want empty", st)
	}
}

func TestItemLeftOutRemovesSessionAndSubagentTurns(t *testing.T) {
	for _, tc := range []struct {
		name     string
		unplaced bool
	}{
		{"folder_note", false},
		{"unplaced_note", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			projRoot := filepath.Join(root, "projects")
			dirA := filepath.Join(root, "folder-a")
			dirB := filepath.Join(root, "folder-b")
			for _, d := range []string{dirA, dirB} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			sid := "parent-1"
			writeFile(t, filepath.Join(projRoot, "-a", sid+".jsonl"),
				claudeLine("user", sid, "2026-04-01T10:00:00Z", dirA, "user", "mainsecretword"))
			writeFile(t, filepath.Join(projRoot, "-a", sid, "subagents", "agent-1.jsonl"),
				claudeLine("assistant", sid, "2026-04-01T10:01:00Z", dirA, "assistant", "subsecretword"))

			held := takeLock(t, dataDir)
			src := claude.New("claude", projRoot, false)
			copyAll(t, held, dataDir, src)
			items, err := raw.List(ctx, dataDir)
			if err != nil || len(items) != 1 {
				t.Fatalf("raw.List: %v %v", items, err)
			}
			it := items[0]
			cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
			db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()

			if outcome, err := Item(ctx, held, cfg, nil, db, src, it); err != nil || outcome != ItemIndexed {
				t.Fatalf("Item initial: outcome=%v err=%v", outcome, err)
			}
			var initTurns int
			if err := db.SQL().QueryRow(`SELECT count(*) FROM turns`).Scan(&initTurns); err != nil || initTurns != 2 {
				t.Fatalf("initial turns = %d (err=%v), want 2", initTurns, err)
			}

			var note *raw.Placement
			if tc.unplaced {
				note = &raw.Placement{Unplaced: true}
			} else {
				if err := leaveout.Add(ctx, held, dataDir, dirB); err != nil {
					t.Fatal(err)
				}
				note = &raw.Placement{Cwds: []string{dirB}}
			}
			if err := raw.Note(ctx, held, dataDir, it.ID, note); err != nil {
				t.Fatal(err)
			}
			if outcome, err := Item(ctx, held, cfg, nil, db, src, it); err != nil || outcome != ItemLeftOut {
				t.Fatalf("Item after note: outcome=%v err=%v, want ItemLeftOut, nil", outcome, err)
			}

			var turns, subs, sess int
			if err := db.SQL().QueryRow(`SELECT count(*) FROM turns`).Scan(&turns); err != nil || turns != 0 {
				t.Fatalf("turns after left out = %d (err=%v), want 0", turns, err)
			}
			if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE parent = ?`, it.ID.String()).Scan(&subs); err != nil || subs != 0 {
				t.Fatalf("subagent rows after left out = %d (err=%v), want 0", subs, err)
			}
			if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sess); err != nil {
				t.Fatal(err)
			}
			if tc.unplaced && sess != 0 {
				t.Fatalf("sessions after unplaced = %d, want 0", sess)
			}
			if !tc.unplaced && sess != 1 {
				t.Fatalf("sessions after folder note = %d, want 1", sess)
			}
			if !tc.unplaced {
				rows, err := db.SQL().Query(`SELECT cwd FROM session_cwds WHERE session_id = ? ORDER BY cwd`, it.ID.String())
				if err != nil {
					t.Fatal(err)
				}
				var cwds []string
				for rows.Next() {
					var c string
					if err := rows.Scan(&c); err != nil {
						_ = rows.Close()
						t.Fatal(err)
					}
					cwds = append(cwds, c)
				}
				_ = rows.Close()
				wantCwds := []string{dirA, dirB}
				slices.Sort(wantCwds)
				if !reflect.DeepEqual(cwds, wantCwds) {
					t.Fatalf("session_cwds = %v, want %v", cwds, wantCwds)
				}
			}
			for _, w := range []string{"mainsecretword", "subsecretword"} {
				if res, err := search.Find(ctx, db, dataDir, w, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 5, leaveout.Markers(nil)); err != nil || len(res.Hits) != 0 {
					t.Fatalf("Find(%q) = %d hits (err=%v), want 0", w, len(res.Hits), err)
				}
			}
			checkNoSecretInIndexFiles(t, dataDir, "mainsecretword", "subsecretword")
		})
	}
}

func TestItemValidationAndErrorClassification(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	held := takeLock(t, dataDir)
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := config.Config{DataDir: dataDir}
	okSrc := &hookSource{
		name: "custom",
		cwdsFn: func(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
			return []string{workDir}, source.Placed, nil
		},
		parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) { return nil, nil },
	}
	it := source.Item{ID: core.SessionID{Source: "custom", Native: "s1"}}

	// Validation refusals match neither sentinel.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, tc := range []struct {
		name string
		run  func() (ItemOutcome, error)
	}{
		{"nil_lock", func() (ItemOutcome, error) { return Item(ctx, nil, cfg, nil, db, okSrc, it) }},
		{"canceled", func() (ItemOutcome, error) { return Item(canceled, held, cfg, nil, db, okSrc, it) }},
		{"empty_dir", func() (ItemOutcome, error) { return Item(ctx, held, config.Config{}, nil, db, okSrc, it) }},
		{"nil_db", func() (ItemOutcome, error) { return Item(ctx, held, cfg, nil, nil, okSrc, it) }},
		{"closed_db", func() (ItemOutcome, error) { return Item(ctx, held, cfg, nil, &index.DB{}, okSrc, it) }},
		{"nil_src", func() (ItemOutcome, error) { return Item(ctx, held, cfg, nil, db, nil, it) }},
		{"invalid_id", func() (ItemOutcome, error) { return Item(ctx, held, cfg, nil, db, okSrc, source.Item{}) }},
	} {
		outcome, err := tc.run()
		if err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		} else if outcome != ItemIndexed || errors.Is(err, errFolders) || errors.Is(err, errSessions) {
			t.Errorf("%s: unexpected outcome=%v or sentinel in %v", tc.name, outcome, err)
		}
	}

	// Folder read failure -> errFolders (not errSessions).
	cwdsFail := &hookSource{
		name: "custom",
		cwdsFn: func(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
			return nil, source.Unplaced, errors.New("boom")
		},
		parseFn: okSrc.parseFn,
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, cwdsFail, it); outcome != ItemIndexed || !errors.Is(err, errFolders) || errors.Is(err, errSessions) {
		t.Errorf("cwds fail = (%v, %v), want ItemIndexed, errFolders only", outcome, err)
	}

	// Sessions parse failure -> errSessions (not errFolders).
	parseFail := &hookSource{
		name:   "custom",
		cwdsFn: okSrc.cwdsFn,
		parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
			return nil, errors.New("parse boom")
		},
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, parseFail, it); outcome != ItemIndexed || !errors.Is(err, errSessions) || errors.Is(err, errFolders) {
		t.Errorf("parse fail = (%v, %v), want ItemIndexed, errSessions only", outcome, err)
	}

	// Damaged state file -> errFolders (fails closed).
	badDir := filepath.Join(root, "bad-data")
	badHeld := takeLock(t, badDir)
	badDB, err := index.Open(ctx, filepath.Join(badDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = badDB.Close() }()
	writeFile(t, filepath.Join(badDir, "state", "corrupt.json"), "{bad")
	badIt := writeFakeRaw(t, badHeld, badDir, "custom", "s2", "p/s2.jsonl", []byte("x\n"))
	// Replace its actual state file with invalid JSON.
	stateEntries, err := os.ReadDir(filepath.Join(badDir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range stateEntries {
		if e.Name() != "corrupt.json" {
			writeFile(t, filepath.Join(badDir, "state", e.Name()), "{bad")
		}
	}
	if outcome, err := Item(ctx, badHeld, config.Config{DataDir: badDir}, nil, badDB, okSrc, badIt); outcome != ItemIndexed || !errors.Is(err, errFolders) || errors.Is(err, errSessions) {
		t.Errorf("bad state = (%v, %v), want ItemIndexed, errFolders only", outcome, err)
	}

	// leaveout.Marked failure via note with unreadable dir -> errFolders.
	markedIt := writeFakeRaw(t, held, dataDir, "custom", "s3", "p/s3.jsonl", []byte("x\n"))
	lockedDir := filepath.Join(root, "locked-dir")
	if err := os.MkdirAll(lockedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lockedDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o700) })
	if err := raw.Note(ctx, held, dataDir, markedIt.ID, &raw.Placement{Cwds: []string{lockedDir}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, okSrc, markedIt); outcome != ItemIndexed || !errors.Is(err, errFolders) || errors.Is(err, errSessions) {
		t.Errorf("marked fail = (%v, %v), want ItemIndexed, errFolders only", outcome, err)
	}

	// Note naming a .xs-leave-out folder records it in left-out.json; secret in cwd omits row after RemoveSession.
	noscanDir := filepath.Join(root, "marked-noscan")
	secretKey := "madeup-itemkey-445566"
	noscanSecret := filepath.Join(noscanDir, "k-"+secretKey)
	if err := os.MkdirAll(noscanSecret, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(noscanDir, ".xs-leave-out"), "")
	nsIt := writeFakeRaw(t, held, dataDir, "custom", "s4", "p/s4.jsonl", []byte("x\n"))
	if err := db.WriteSession(ctx, held, core.Session{
		ID: nsIt.ID, Kind: core.KindConversation, Cwd: workDir, Cwds: []string{workDir},
		Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "oldturn"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := raw.Note(ctx, held, dataDir, nsIt.ID, &raw.Placement{Cwds: []string{noscanSecret}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := Item(ctx, held, cfg, []string{secretKey}, db, okSrc, nsIt); err != nil || outcome != ItemLeftOut {
		t.Fatalf("Item noscan secret: outcome=%v err=%v, want ItemLeftOut, nil", outcome, err)
	}
	list, err := leaveout.List(ctx, dataDir)
	if err != nil || !slices.Contains(list, noscanDir) {
		t.Fatalf("leaveout.List = %v (err=%v), want %s", list, err, noscanDir)
	}
	var n int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, nsIt.ID.String()).Scan(&n); err != nil || n != 0 {
		t.Fatalf("secret-cwd session count = %d (err=%v), want 0", n, err)
	}
}

func TestItemLeftOutReturn(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	held := takeLock(t, dataDir)
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := config.Config{DataDir: dataDir}

	emptyIt := writeFakeRaw(t, held, dataDir, "custom", "empty", "p/empty.jsonl", []byte("x\n"))
	emptySrc := &hookSource{
		name: "custom",
		cwdsFn: func(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
			return []string{workDir}, source.Placed, nil
		},
		parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
			return []core.Session{{ID: emptyIt.ID, Kind: core.KindConversation, Cwd: workDir, Cwds: []string{workDir}}}, nil
		},
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, emptySrc, emptyIt); err != nil || outcome != ItemIndexed {
		t.Fatalf("Item(empty) = (%v, %v), want (ItemIndexed, nil)", outcome, err)
	}

	turnIt := writeFakeRaw(t, held, dataDir, "custom", "with-turn", "p/with-turn.jsonl", []byte("x\n"))
	turnSrc := &hookSource{
		name:   "custom",
		cwdsFn: emptySrc.cwdsFn,
		parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
			return []core.Session{{
				ID: turnIt.ID, Kind: core.KindConversation, Cwd: workDir, Cwds: []string{workDir},
				Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "hello"}},
			}}, nil
		},
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, turnSrc, turnIt); err != nil || outcome != ItemIndexed {
		t.Fatalf("Item(with turns) = (%v, %v), want (ItemIndexed, nil)", outcome, err)
	}

	// Left out via left-out.json while state file has LeftOut == nil.
	if err := leaveout.Add(ctx, held, dataDir, workDir); err != nil {
		t.Fatal(err)
	}
	if st, err := raw.LoadState(ctx, dataDir, turnIt.ID); err != nil || st.LeftOut != nil {
		t.Fatalf("LoadState = %+v (err=%v), want LeftOut == nil", st.LeftOut, err)
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, turnSrc, turnIt); err != nil || outcome != ItemLeftOut {
		t.Fatalf("Item(left out folder) = (%v, %v), want (ItemLeftOut, nil)", outcome, err)
	}
}

func TestItemMainGone(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "claude")
	helperDir := filepath.Join(root, "helper")
	otherDir := filepath.Join(root, "other")
	for _, d := range []string{helperDir, otherDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(projRoot, "-proj", "s1", "subagents", "agent-a.jsonl"),
		claudeLine("user", "s1", "2026-04-01T10:00:00Z", helperDir, "user", "orphanhelperword"))
	src := claude.New("claude", projRoot, false)
	held := takeLock(t, dataDir)
	items := copyAll(t, held, dataDir, src)
	if len(items) != 1 {
		t.Fatalf("copyAll len = %d, want 1", len(items))
	}
	it := items[0]
	cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "claude", Kind: "claude", Path: projRoot}}}
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	// Empty list: indexed.
	if outcome, err := Item(ctx, held, cfg, nil, db, src, it); err != nil || outcome != ItemIndexed {
		t.Fatalf("empty list Item = (%v, %v), want (ItemIndexed, nil)", outcome, err)
	}
	var sessCount int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessCount); err != nil || sessCount != 1 {
		t.Fatalf("sessions after empty list = %d (err=%v), want 1", sessCount, err)
	}

	// Unrelated folder left out: ItemMainGoneLeftOut, NO placeholder row.
	if err := leaveout.Add(ctx, held, dataDir, otherDir); err != nil {
		t.Fatal(err)
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, src, it); err != nil || outcome != ItemMainGoneLeftOut {
		t.Fatalf("other left out Item = (%v, %v), want (ItemMainGoneLeftOut, nil)", outcome, err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessCount); err != nil || sessCount != 0 {
		t.Fatalf("sessions after main-gone left out = %d (err=%v), want 0 (no placeholder row)", sessCount, err)
	}

	// Helper's own folder also left out: ItemLeftOut (not ItemMainGoneLeftOut).
	if err := leaveout.Add(ctx, held, dataDir, helperDir); err != nil {
		t.Fatal(err)
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, src, it); err != nil || outcome != ItemLeftOut {
		t.Fatalf("helper left out Item = (%v, %v), want (ItemLeftOut, nil)", outcome, err)
	}

	// Undo both and attach a non-unplaced LeftOut note: recovers cleanly.
	if err := leaveout.Undo(ctx, held, dataDir, helperDir); err != nil {
		t.Fatal(err)
	}
	if err := leaveout.Undo(ctx, held, dataDir, otherDir); err != nil {
		t.Fatal(err)
	}
	if err := raw.Note(ctx, held, dataDir, it.ID, &raw.Placement{Cwds: []string{helperDir}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, src, it); err != nil || outcome != ItemIndexed {
		t.Fatalf("after undo with note Item = (%v, %v), want (ItemIndexed, nil)", outcome, err)
	}
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessCount); err != nil || sessCount != 1 {
		t.Fatalf("sessions after undo = %d (err=%v), want 1", sessCount, err)
	}

	// Unplaced note still keeps it out even when the list is empty.
	if err := raw.Note(ctx, held, dataDir, it.ID, &raw.Placement{Unplaced: true}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := Item(ctx, held, cfg, nil, db, src, it); err != nil || outcome != ItemLeftOut {
		t.Fatalf("unplaced note Item = (%v, %v), want (ItemLeftOut, nil)", outcome, err)
	}
}

func TestSessionsFollowsMovedFoldersForEmptyRoom(t *testing.T) {
	ctx := context.Background()
	root := testkit.TempDir(t)
	dataDir := filepath.Join(root, "data")
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	c := filepath.Join(root, "c")
	stay := filepath.Join(root, "stay")
	for _, d := range []string{filepath.Join(c, ".git"), filepath.Join(stay, ".git")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	held := takeLock(t, dataDir)
	it := writeFakeRaw(t, held, dataDir, "custom", "m1", "p/m1.jsonl", []byte("x\n"))
	aSub := filepath.Join(a, "sub")
	staySub := filepath.Join(stay, "sub")
	src := &hookSource{
		name: "custom",
		parseFn: func(context.Context, source.Item, source.Opener) ([]core.Session, error) {
			return []core.Session{
				{ID: core.SessionID{Source: "custom", Native: "m1"}, Kind: core.KindConversation, Cwd: aSub},
				{ID: core.SessionID{Source: "custom", Native: "m1.sub"}, Kind: core.KindSubagent, Parent: "custom:m1"},
				{ID: core.SessionID{Source: "custom", Native: "m1.named"}, Kind: core.KindSubagent, Parent: "custom:m1", Room: "acme/widgets", Cwd: aSub},
				{ID: core.SessionID{Source: "custom", Native: "m1.stay"}, Kind: core.KindSubagent, Parent: "custom:m1", Cwd: staySub},
			}, nil
		},
	}
	cfg := config.Config{
		DataDir: dataDir,
		Moved:   []config.Move{{Old: a, New: b}, {Old: b, New: c}},
	}
	got, err := Sessions(ctx, cfg, nil, src, it)
	if err != nil {
		t.Fatalf("Sessions(): %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("len(got) = %d, want 4", len(got))
	}
	if got[0].Room != c || got[0].Cwd != aSub {
		t.Errorf("main = (room=%q, cwd=%q), want (%q, %q)", got[0].Room, got[0].Cwd, c, aSub)
	}
	if got[1].Room != c {
		t.Errorf("subagent with empty cwd room = %q, want %q", got[1].Room, c)
	}
	if got[2].Room != "acme/widgets" {
		t.Errorf("named room = %q, want acme/widgets", got[2].Room)
	}
	if got[3].Room != stay {
		t.Errorf("unmoved room = %q, want %q", got[3].Room, stay)
	}
}

func TestClean(t *testing.T) {
	t.Run("deletes_new_and_leftovers_keeps_others", func(t *testing.T) {
		dataDir := t.TempDir()
		toRemove := []string{
			filepath.Join(dataDir, index.FileName+".new"),
			filepath.Join(dataDir, index.FileName+".new-journal"),
			filepath.Join(dataDir, index.FileName+".new-wal"),
			filepath.Join(dataDir, index.FileName+".new-shm"),
			filepath.Join(dataDir, fsx.TempPrefix+"top"),
			filepath.Join(dataDir, "raw", "claude", fsx.TempPrefix+"nested"),
		}
		toKeep := []string{
			filepath.Join(dataDir, index.FileName),
			filepath.Join(dataDir, index.FileName+"-journal"),
			filepath.Join(dataDir, index.FileName+".mine"),
			filepath.Join(dataDir, "raw", "claude", "keep.jsonl"),
		}
		for _, p := range append(slices.Clone(toRemove), toKeep...) {
			writeFile(t, p, "content")
		}
		if err := Clean(dataDir); err != nil {
			t.Fatalf("Clean: %v", err)
		}
		for _, p := range toRemove {
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s still exists (err=%v)", p, err)
			}
		}
		for _, p := range toKeep {
			if _, err := os.Lstat(p); err != nil {
				t.Errorf("%s missing: %v", p, err)
			}
		}
	})

	t.Run("leaves_symlinks_untouched", func(t *testing.T) {
		dataDir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "target")
		writeFile(t, outside, "secret")
		newLink := filepath.Join(dataDir, index.FileName+".new")
		tmpLink := filepath.Join(dataDir, fsx.TempPrefix+"link")
		if err := os.Symlink(outside, newLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, tmpLink); err != nil {
			t.Fatal(err)
		}
		if err := Clean(dataDir); err != nil {
			t.Fatalf("Clean: %v", err)
		}
		for _, p := range []string{newLink, tmpLink, outside} {
			if _, err := os.Lstat(p); err != nil {
				t.Errorf("%s missing after Clean: %v", p, err)
			}
		}
	})

	t.Run("leaves_directory_untouched", func(t *testing.T) {
		dataDir := t.TempDir()
		dirPath := filepath.Join(dataDir, index.FileName+".new")
		if err := os.Mkdir(dirPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := Clean(dataDir); err != nil {
			t.Fatalf("Clean: %v", err)
		}
		if fi, err := os.Lstat(dirPath); err != nil || !fi.IsDir() {
			t.Errorf("%s dir missing or changed (err=%v)", dirPath, err)
		}
	})

	t.Run("missing_and_empty_datadir", func(t *testing.T) {
		if err := Clean(filepath.Join(t.TempDir(), "missing")); err != nil {
			t.Fatalf("Clean(missing) = %v, want nil", err)
		}
		if err := Clean(""); err == nil {
			t.Fatal("Clean(\"\") = nil, want error")
		}
	})

	t.Run("undeletable_file_joins_error_and_cleans_rest", func(t *testing.T) {
		dataDir := t.TempDir()
		lockedDir := filepath.Join(dataDir, "locked")
		stuck := filepath.Join(lockedDir, fsx.TempPrefix+"stuck")
		writeFile(t, stuck, "x")
		if err := os.Chmod(lockedDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o700) })

		deletableNew := filepath.Join(dataDir, index.FileName+".new")
		deletableTmp := filepath.Join(dataDir, fsx.TempPrefix+"ok")
		writeFile(t, deletableNew, "new")
		writeFile(t, deletableTmp, "tmp")

		if err := Clean(dataDir); err == nil {
			t.Fatal("Clean with undeletable file returned nil, want error")
		}
		for _, p := range []string{deletableNew, deletableTmp} {
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s still exists (err=%v)", p, err)
			}
		}
	})
}

func TestRebuildSessionFormatFolderResolution(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	repo := filepath.Join(base, "myrepo")
	subDir := filepath.Join(repo, "sub")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	drop := filepath.Join(base, "drop")
	cases := []struct {
		native   string
		header   string
		wantRoom string
	}{
		{"folder-only", `{"type":"session","version":1,"engine":"e","folder":"acme/f","cwd":"` + subDir + `"}`, "acme/f"},
		{"project-only", `{"type":"session","version":1,"engine":"e","project":"acme/p","cwd":"` + subDir + `"}`, "acme/p"},
		{"both", `{"type":"session","version":1,"engine":"e","folder":"acme/f","project":"acme/p","cwd":"` + subDir + `"}`, "acme/f"},
		{"neither", `{"type":"session","version":1,"engine":"e","cwd":"` + subDir + `"}`, wantRepo},
	}
	for _, tc := range cases {
		writeFile(t, filepath.Join(drop, tc.native+".jsonl"), tc.header+"\n"+`{"type":"turn","role":"user","text":"hi"}`+"\n")
	}

	src := worker.New("runs", drop, false)
	items, err := src.List(ctx)
	if err != nil || len(items) != len(cases) {
		t.Fatalf("List: len=%d err=%v", len(items), err)
	}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()
	for _, it := range items {
		if _, err := raw.Copy(ctx, held, dataDir, src, it, identityScrub); err != nil {
			t.Fatalf("raw.Copy(%s): %v", it.ID, err)
		}
	}
	cfg := config.Config{DataDir: dataDir, Sources: []config.Source{{Name: "runs", Kind: "session-format", Path: drop}}}
	if err := Run(ctx, held, cfg, []source.Source{src}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, tc := range cases {
		var got string
		if err := db.SQL().QueryRow(`SELECT room FROM sessions WHERE id = ?`, "runs:"+tc.native).Scan(&got); err != nil {
			t.Fatalf("query %s: %v", tc.native, err)
		}
		if got != tc.wantRoom {
			t.Errorf("%s: room = %q, want %q", tc.native, got, tc.wantRoom)
		}
	}
}
