package index

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/lock"
	"xs/internal/testkit"
)

func openTestDB(t *testing.T) (*DB, *lock.Held, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, FileName)
	held, err := lock.Take(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take(): %v", err)
	}
	t.Cleanup(func() { _ = held.Release() })
	db, err := Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, held, dir
}

func readSession(t *testing.T, db *DB, id core.SessionID) core.Session {
	t.Helper()
	var (
		gotID, source, native, kind, started, ended string
		worker, finished, unplaced                  int
		s                                           core.Session
	)
	err := db.SQL().QueryRow(`
		SELECT id, source, native_id, engine, room, cwd, title, parent, kind,
		       worker, finished, started, ended, unplaced, skipped
		FROM sessions WHERE id = ?`, id.String()).Scan(
		&gotID, &source, &native, &s.Engine, &s.Room, &s.Cwd, &s.Title, &s.Parent, &kind,
		&worker, &finished, &started, &ended, &unplaced, &s.Skipped,
	)
	if err != nil {
		t.Fatalf("query session %s: %v", id, err)
	}
	if gotID != id.String() {
		t.Fatalf("session id = %q, want %q", gotID, id.String())
	}
	s.ID = core.SessionID{Source: source, Native: native}
	s.Kind = core.Kind(kind)
	s.Worker = worker != 0
	s.Finished = finished != 0
	s.Unplaced = unplaced != 0
	if s.Started, err = ParseTime(started); err != nil {
		t.Fatalf("ParseTime(started=%q): %v", started, err)
	}
	if s.Ended, err = ParseTime(ended); err != nil {
		t.Fatalf("ParseTime(ended=%q): %v", ended, err)
	}

	cwdRows, err := db.SQL().Query(`SELECT cwd FROM session_cwds WHERE session_id = ? ORDER BY cwd`, id.String())
	if err != nil {
		t.Fatalf("query session_cwds: %v", err)
	}
	defer func() { _ = cwdRows.Close() }()
	for cwdRows.Next() {
		var cwd string
		if err := cwdRows.Scan(&cwd); err != nil {
			t.Fatalf("scan cwd: %v", err)
		}
		s.Cwds = append(s.Cwds, cwd)
	}
	if err := cwdRows.Err(); err != nil {
		t.Fatalf("cwd rows: %v", err)
	}

	turnRows, err := db.SQL().Query(`
		SELECT seq, time, role, tool, model, cwd, branch, text, is_error
		FROM turns WHERE session_id = ? ORDER BY seq`, id.String())
	if err != nil {
		t.Fatalf("query turns: %v", err)
	}
	defer func() { _ = turnRows.Close() }()
	for turnRows.Next() {
		var (
			tm, role string
			isErr    int
			turn     core.Turn
		)
		if err := turnRows.Scan(&turn.Seq, &tm, &role, &turn.Tool, &turn.Model, &turn.Cwd, &turn.Branch, &turn.Text, &isErr); err != nil {
			t.Fatalf("scan turn: %v", err)
		}
		if turn.Time, err = ParseTime(tm); err != nil {
			t.Fatalf("ParseTime(turn time=%q): %v", tm, err)
		}
		turn.Role = core.Role(role)
		turn.IsError = isErr != 0
		s.Turns = append(s.Turns, turn)
	}
	if err := turnRows.Err(); err != nil {
		t.Fatalf("turn rows: %v", err)
	}
	return s
}

func turnIDs(t *testing.T, db *DB, id core.SessionID) map[int]int64 {
	t.Helper()
	rows, err := db.SQL().Query(`SELECT seq, id FROM turns WHERE session_id = ?`, id.String())
	if err != nil {
		t.Fatalf("query turn ids: %v", err)
	}
	defer func() { _ = rows.Close() }()
	ids := make(map[int]int64)
	for rows.Next() {
		var seq int
		var rowID int64
		if err := rows.Scan(&seq, &rowID); err != nil {
			t.Fatalf("scan turn id: %v", err)
		}
		ids[seq] = rowID
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("turn id rows: %v", err)
	}
	return ids
}

func ftsCount(t *testing.T, db *DB, query string) int {
	t.Helper()
	var count int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`, query).Scan(&count); err != nil {
		t.Fatalf("fts query %q: %v", query, err)
	}
	return count
}

func TestFormatAndParseTime(t *testing.T) {
	if got := FormatTime(time.Time{}); got != "" {
		t.Fatalf("FormatTime(zero) = %q, want empty", got)
	}
	if got, err := ParseTime(""); err != nil || !got.IsZero() {
		t.Fatalf("ParseTime(\"\") = (%v, %v), want zero, nil", got, err)
	}

	plus5 := time.FixedZone("UTC+5", 5*3600)
	minus7 := time.FixedZone("UTC-7", -7*3600)
	ordered := []time.Time{
		time.Date(2026, 3, 14, 16, 59, 59, 999_123_000, minus7), // 23:59:59.999Z
		time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC),            // +1ms across midnight
		time.Date(2026, 3, 15, 5, 0, 0, 1_900_000, plus5),       // +1ms
		time.Date(2026, 3, 15, 0, 0, 1, 1_000_000, time.UTC),    // +1s
	}

	formatted := make([]string, len(ordered))
	for i, tm := range ordered {
		s := FormatTime(tm)
		if len(s) != len(timeLayout) || !strings.HasSuffix(s, "Z") {
			t.Fatalf("FormatTime(%v) = %q, want %d chars ending in Z", tm, s, len(timeLayout))
		}
		formatted[i] = s
		parsed, err := ParseTime(s)
		if err != nil {
			t.Fatalf("ParseTime(%q): %v", s, err)
		}
		want := tm.UTC().Truncate(time.Millisecond)
		if !parsed.Equal(want) || parsed.Location() != time.UTC {
			t.Fatalf("ParseTime(%q) = %v (%v), want %v (UTC)", s, parsed, parsed.Location(), want)
		}
	}

	sorted := append([]string(nil), formatted...)
	sort.Strings(sorted)
	if !reflect.DeepEqual(formatted, sorted) {
		t.Fatalf("formatted order mismatch:\ngot:  %v\nwant: %v", formatted, sorted)
	}

	for _, bad := range []string{
		"2026-03-15T00:00:00Z",
		"2026-03-15T00:00:00.1Z",
		"2026-03-15T00:00:00.1234Z",
		"2026-03-15T00:00:00.123+00:00",
		"2026-13-40T00:00:00.000Z",
		"not-a-timestamp",
	} {
		if _, err := ParseTime(bad); err == nil {
			t.Errorf("ParseTime(%q) succeeded, want error", bad)
		}
	}
}

func TestWriteSessionValidationAndGuards(t *testing.T) {
	db, held, _ := openTestDB(t)
	valid := core.Session{
		ID:     core.SessionID{Source: "claude", Native: "s1"},
		Engine: "claude",
		Kind:   core.KindConversation,
		Turns:  []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "hello"}},
	}

	var nilDB *DB
	if err := nilDB.WriteSession(context.Background(), held, valid); err == nil {
		t.Error("nil DB WriteSession succeeded, want error")
	}
	var zeroDB DB
	if err := zeroDB.WriteSession(context.Background(), held, valid); err == nil {
		t.Error("zero DB WriteSession succeeded, want error")
	}
	if err := db.WriteSession(context.Background(), nil, valid); err == nil {
		t.Error("nil lock WriteSession succeeded, want error")
	}

	badIDs := []core.SessionID{
		{},
		{Source: "", Native: "s1"},
		{Source: "claude", Native: ""},
		{Source: "a:b", Native: "s1"},
		{Source: "claude", Native: "a/b"},
		{Source: "claude", Native: ".."},
		{Source: "claude", Native: "has space"},
	}
	for _, id := range badIDs {
		s := valid
		s.ID = id
		if err := db.WriteSession(context.Background(), held, s); err == nil {
			t.Errorf("WriteSession with invalid id %+v succeeded, want error", id)
		}
	}

	for _, kind := range []core.Kind{"", "unknown"} {
		s := valid
		s.Kind = kind
		if err := db.WriteSession(context.Background(), held, s); err == nil {
			t.Errorf("WriteSession with invalid kind %q succeeded, want error", kind)
		}
	}

	for _, role := range []core.Role{"", "unknown", core.RoleLegacyHarness} {
		s := valid
		s.Turns = []core.Turn{{Seq: 1, Role: role, Text: "x"}}
		if err := db.WriteSession(context.Background(), held, s); err == nil {
			t.Errorf("WriteSession with invalid role %q succeeded, want error", role)
		}
	}

	dup := valid
	dup.Turns = []core.Turn{
		{Seq: 2, Role: core.RoleUser, Text: "first"},
		{Seq: 2, Role: core.RoleAssistant, Text: "second"},
	}
	if err := db.WriteSession(context.Background(), held, dup); err == nil {
		t.Error("WriteSession with duplicate seq succeeded, want error")
	}

	for _, table := range []string{"sessions", "session_cwds", "turns", "turns_fts"} {
		var count int
		if err := db.SQL().QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Errorf("%s count = %d, want 0", table, count)
		}
	}
}

func TestWriteSessionRoundTripAndUpdate(t *testing.T) {
	db, held, _ := openTestDB(t)
	ctx := context.Background()

	zone := time.FixedZone("UTC+2", 2*3600)
	started := time.Date(2026, 2, 1, 10, 0, 0, 123_000_000, zone)
	ended := time.Date(2026, 2, 1, 11, 30, 45, 678_000_000, zone)

	first := core.Session{
		ID:       core.SessionID{Source: "claude", Native: "main-1"},
		Engine:   "claude",
		Room:     "alpha",
		Cwd:      "/workspace/alpha",
		Title:    "Initial title",
		Parent:   "",
		Kind:     core.KindConversation,
		Worker:   true,
		Finished: false,
		Started:  started,
		Ended:    ended,
		Cwds:     []string{"/workspace/beta", "", "/workspace/alpha", "/workspace/beta"},
		Unplaced: true,
		Skipped:  3,
		Turns: []core.Turn{
			{Seq: 1, Time: started, Role: core.RoleUser, Cwd: "/workspace/alpha", Branch: "main", Text: "ask"},
			{Seq: 2, Time: time.Time{}, Role: core.RoleAssistant, Model: "example-model-1", Text: "plan"},
			{Seq: 3, Time: started.Add(time.Second), Role: core.RoleToolCall, Tool: "shell", Text: "ls"},
			{Seq: 4, Time: started.Add(2 * time.Second), Role: core.RoleToolResult, Tool: "shell", Text: "boom", IsError: true},
			{Seq: 5, Time: ended, Role: core.RoleSystem, Text: "system note"},
		},
	}

	if err := db.WriteSession(ctx, held, first); err != nil {
		t.Fatalf("WriteSession(first): %v", err)
	}
	got := readSession(t, db, first.ID)
	want := first
	want.Started = started.UTC()
	want.Ended = ended.UTC()
	want.Cwds = []string{"/workspace/alpha", "/workspace/beta"}
	want.Turns = append([]core.Turn(nil), first.Turns...)
	want.Turns[0].Time = started.UTC()
	want.Turns[2].Time = started.Add(time.Second).UTC()
	want.Turns[3].Time = started.Add(2 * time.Second).UTC()
	want.Turns[4].Time = ended.UTC()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}

	// Store a subagent whose parent session does not exist yet, with zero times.
	sub := core.Session{
		ID:       core.SessionID{Source: "claude", Native: "sub-1"},
		Engine:   "claude",
		Cwd:      "/workspace/sub",
		Parent:   "claude:missing-parent",
		Kind:     core.KindSubagent,
		Finished: true,
		Turns:    []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "subagent task"}},
	}
	if err := db.WriteSession(ctx, held, sub); err != nil {
		t.Fatalf("WriteSession(sub): %v", err)
	}
	gotSub := readSession(t, db, sub.ID)
	wantSub := sub
	wantSub.Cwds = []string{"/workspace/sub"}
	if !reflect.DeepEqual(gotSub, wantSub) {
		t.Fatalf("subagent mismatch:\ngot:  %+v\nwant: %+v", gotSub, wantSub)
	}

	// Update every field of the first session.
	updatedStart := started.Add(time.Hour).UTC()
	updatedEnd := ended.Add(time.Hour).UTC()
	updated := core.Session{
		ID:       first.ID,
		Engine:   "other-engine",
		Room:     "gamma",
		Cwd:      "/workspace/gamma",
		Title:    "Updated title",
		Parent:   "claude:parent-2",
		Kind:     core.KindJob,
		Worker:   false,
		Finished: true,
		Started:  updatedStart,
		Ended:    updatedEnd,
		Cwds:     []string{"/workspace/delta"},
		Unplaced: false,
		Skipped:  7,
		Turns:    first.Turns,
	}
	if err := db.WriteSession(ctx, held, updated); err != nil {
		t.Fatalf("WriteSession(updated): %v", err)
	}
	gotUpdated := readSession(t, db, updated.ID)
	wantUpdated := updated
	wantUpdated.Cwds = []string{"/workspace/delta", "/workspace/gamma"}
	wantUpdated.Turns = want.Turns
	if !reflect.DeepEqual(gotUpdated, wantUpdated) {
		t.Fatalf("updated session mismatch:\ngot:  %+v\nwant: %+v", gotUpdated, wantUpdated)
	}
}

func TestWriteSessionGrowKeepsTurnIDs(t *testing.T) {
	db, held, _ := openTestDB(t)
	ctx := context.Background()

	s := core.Session{
		ID:     core.SessionID{Source: "claude", Native: "grow-1"},
		Engine: "claude",
		Kind:   core.KindConversation,
		Turns: []core.Turn{
			{Seq: 1, Role: core.RoleUser, Text: "mapleword"},
			{Seq: 2, Role: core.RoleAssistant, Text: "cedarword"},
		},
	}
	if err := db.WriteSession(ctx, held, s); err != nil {
		t.Fatalf("WriteSession(initial): %v", err)
	}
	beforeIDs := turnIDs(t, db, s.ID)

	s.Turns = append(s.Turns,
		core.Turn{Seq: 3, Role: core.RoleUser, Text: "birchword"},
		core.Turn{Seq: 4, Role: core.RoleAssistant, Text: "alderword"},
	)
	if err := db.WriteSession(ctx, held, s); err != nil {
		t.Fatalf("WriteSession(grown): %v", err)
	}

	var sessions int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if sessions != 1 {
		t.Fatalf("sessions count = %d, want 1", sessions)
	}
	afterIDs := turnIDs(t, db, s.ID)
	for _, seq := range []int{1, 2} {
		if afterIDs[seq] != beforeIDs[seq] {
			t.Errorf("turn seq %d row id changed: got %d, want %d", seq, afterIDs[seq], beforeIDs[seq])
		}
	}
	for _, seq := range []int{3, 4} {
		if afterIDs[seq] <= 0 {
			t.Errorf("turn seq %d row id = %d, want > 0", seq, afterIDs[seq])
		}
	}
	for _, word := range []string{"mapleword", "cedarword", "birchword", "alderword"} {
		if got := ftsCount(t, db, word); got != 1 {
			t.Errorf("ftsCount(%q) = %d, want 1", word, got)
		}
	}

	// Re-store identical session: all row ids stay the same and counts stay 1.
	if err := db.WriteSession(ctx, held, s); err != nil {
		t.Fatalf("WriteSession(repeat): %v", err)
	}
	if repeatIDs := turnIDs(t, db, s.ID); !reflect.DeepEqual(repeatIDs, afterIDs) {
		t.Fatalf("repeat write changed turn ids: got %v, want %v", repeatIDs, afterIDs)
	}
	for _, word := range []string{"mapleword", "cedarword", "birchword", "alderword"} {
		if got := ftsCount(t, db, word); got != 1 {
			t.Errorf("after repeat ftsCount(%q) = %d, want 1", word, got)
		}
	}
}

func TestWriteSessionUpdateAndDeleteScrubsOldText(t *testing.T) {
	db, held, dir := openTestDB(t)
	ctx := context.Background()

	const changedOld = "ZXQ-CHANGED-TOKEN-88412"
	const removedOld = "ZXQ-REMOVED-TOKEN-99523"

	s := core.Session{
		ID:     core.SessionID{Source: "claude", Native: "scrub-1"},
		Engine: "claude",
		Kind:   core.KindConversation,
		Turns: []core.Turn{
			{Seq: 1, Role: core.RoleUser, Text: "stablekeepword"},
			{Seq: 2, Role: core.RoleAssistant, Text: "old payload " + changedOld},
			{Seq: 3, Role: core.RoleUser, Text: "delete me " + removedOld},
		},
	}
	if err := db.WriteSession(ctx, held, s); err != nil {
		t.Fatalf("WriteSession(initial): %v", err)
	}
	beforeIDs := turnIDs(t, db, s.ID)

	s.Turns = []core.Turn{
		{Seq: 1, Role: core.RoleUser, Text: "stablekeepword"},
		{Seq: 2, Role: core.RoleAssistant, Text: "freshreplaceword"},
	}
	if err := db.WriteSession(ctx, held, s); err != nil {
		t.Fatalf("WriteSession(updated): %v", err)
	}
	afterIDs := turnIDs(t, db, s.ID)
	if afterIDs[1] != beforeIDs[1] {
		t.Errorf("unchanged turn 1 id = %d, want %d", afterIDs[1], beforeIDs[1])
	}
	if afterIDs[2] != beforeIDs[2] {
		t.Errorf("updated turn 2 id = %d, want %d", afterIDs[2], beforeIDs[2])
	}
	if _, exists := afterIDs[3]; exists {
		t.Errorf("deleted turn 3 still present with id %d", afterIDs[3])
	}

	if got := ftsCount(t, db, `"`+changedOld+`"`); got != 0 {
		t.Errorf("changedOld FTS count = %d, want 0", got)
	}
	if got := ftsCount(t, db, `"`+removedOld+`"`); got != 0 {
		t.Errorf("removedOld FTS count = %d, want 0", got)
	}
	if got := ftsCount(t, db, "stablekeepword"); got != 1 {
		t.Errorf("stablekeepword FTS count = %d, want 1", got)
	}
	if got := ftsCount(t, db, "freshreplaceword"); got != 1 {
		t.Errorf("freshreplaceword FTS count = %d, want 1", got)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	testkit.NoSecretIn(t, dir, changedOld, removedOld)
}

func TestWriteSessionSecondStoreFailureRollsBack(t *testing.T) {
	db, held, _ := openTestDB(t)
	ctx := context.Background()

	orig := core.Session{
		ID:     core.SessionID{Source: "claude", Native: "rollback-1"},
		Engine: "claude",
		Room:   "alpha",
		Cwd:    "/workspace/alpha",
		Title:  "Original title",
		Kind:   core.KindConversation,
		Cwds:   []string{"/workspace/alpha"},
		Turns: []core.Turn{
			{Seq: 1, Role: core.RoleUser, Text: "origfirstword"},
			{Seq: 2, Role: core.RoleAssistant, Text: "origsecondword"},
		},
	}
	if err := db.WriteSession(ctx, held, orig); err != nil {
		t.Fatalf("WriteSession(orig): %v", err)
	}
	origIDs := turnIDs(t, db, orig.ID)

	checkUnchanged := func(label string) {
		t.Helper()
		if got := readSession(t, db, orig.ID); !reflect.DeepEqual(got, orig) {
			t.Fatalf("%s: session changed:\ngot:  %+v\nwant: %+v", label, got, orig)
		}
		if ids := turnIDs(t, db, orig.ID); !reflect.DeepEqual(ids, origIDs) {
			t.Fatalf("%s: turn ids changed: got %v, want %v", label, ids, origIDs)
		}
		if ftsCount(t, db, "origfirstword") != 1 || ftsCount(t, db, "origsecondword") != 1 {
			t.Fatalf("%s: original FTS words missing", label)
		}
		if ftsCount(t, db, "rolledbackword") != 0 {
			t.Fatalf("%s: rolled-back word leaked into FTS", label)
		}
	}

	dup := orig
	dup.Title = "Should not stick"
	dup.Turns = []core.Turn{
		{Seq: 1, Role: core.RoleUser, Text: "rolledbackword"},
		{Seq: 1, Role: core.RoleAssistant, Text: "duplicate"},
	}
	if err := db.WriteSession(ctx, held, dup); err == nil {
		t.Fatal("duplicate seq write succeeded, want error")
	}
	checkUnchanged("duplicate seq")

	preCanceled, cancelPre := context.WithCancel(ctx)
	cancelPre()
	attempt := orig
	attempt.Title = "Canceled before start"
	attempt.Cwd = "/workspace/other"
	attempt.Cwds = []string{"/workspace/other"}
	attempt.Turns = []core.Turn{
		{Seq: 1, Role: core.RoleUser, Text: "rolledbackword"},
		{Seq: 3, Role: core.RoleAssistant, Text: "rolledbackword"},
	}
	if err := db.WriteSession(preCanceled, held, attempt); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled error = %v, want context.Canceled", err)
	}
	checkUnchanged("pre-canceled")

	midCtx, cancelMid := context.WithCancel(ctx)
	beforeCommitHook = cancelMid
	t.Cleanup(func() { beforeCommitHook = nil })
	if err := db.WriteSession(midCtx, held, attempt); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-tx cancel error = %v, want context.Canceled", err)
	}
	beforeCommitHook = nil
	checkUnchanged("mid-transaction cancel")
}

func TestWriteSessionConcurrentHelper(t *testing.T) {
	if os.Getenv("XS_INDEX_CONCURRENT_HELPER") != "1" {
		return
	}
	dbPath := os.Getenv("XS_INDEX_CONCURRENT_DB")
	lockDir := os.Getenv("XS_INDEX_CONCURRENT_LOCK_DIR")
	ctx := context.Background()

	held, err := lock.Take(ctx, lockDir, 5*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper lock failed: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = held.Release() }()

	db, err := Open(ctx, dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper open failed: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = db.Close() }()

	for i := 0; i < 200; i++ {
		s := core.Session{
			ID:     core.SessionID{Source: "claude", Native: fmt.Sprintf("conc-%03d", i)},
			Engine: "claude",
			Room:   "alpha",
			Cwd:    "/workspace/alpha",
			Kind:   core.KindConversation,
			Turns: []core.Turn{
				{
					Seq:  1,
					Time: time.Date(2026, 4, 1, 12, 0, 0, i*1_000_000, time.UTC),
					Role: core.RoleUser,
					Text: fmt.Sprintf("sharedbeacon concurrentword%03d", i),
				},
			},
		}
		if err := db.WriteSession(ctx, held, s); err != nil {
			fmt.Fprintf(os.Stderr, "helper write %d failed: %v\n", i, err)
			os.Exit(1)
		}
		if i == 0 {
			fmt.Println("READY")
		}
	}
	if err := db.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "helper close failed: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestWriteSessionConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, FileName)

	db, err := Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestWriteSessionConcurrentHelper$")
	cmd.Env = append(os.Environ(),
		"XS_INDEX_CONCURRENT_HELPER=1",
		"XS_INDEX_CONCURRENT_DB="+dbPath,
		"XS_INDEX_CONCURRENT_LOCK_DIR="+dir,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "READY" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("helper failed to signal READY: line=%q err=%v", line, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var searches int
	for {
		select {
		case waitErr := <-done:
			if waitErr != nil {
				t.Fatalf("helper exited with error: %v", waitErr)
			}
			goto verify
		default:
			ro, err := OpenRead(context.Background(), dbPath)
			if err != nil {
				t.Fatalf("concurrent OpenRead failed on search %d: %v", searches, err)
			}
			var hits int
			qErr := ro.SQL().QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH 'sharedbeacon'`).Scan(&hits)
			cErr := ro.Close()
			if qErr != nil {
				t.Fatalf("concurrent search %d failed: %v", searches, qErr)
			}
			if cErr != nil {
				t.Fatalf("concurrent Close %d failed: %v", searches, cErr)
			}
			if hits < 1 {
				t.Fatalf("concurrent search %d returned %d hits, want >= 1", searches, hits)
			}
			searches++
		}
	}

verify:
	if searches == 0 {
		t.Fatal("expected at least one concurrent search while writer ran")
	}
	ro, err := OpenRead(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("final OpenRead: %v", err)
	}
	defer func() { _ = ro.Close() }()

	var sessions int
	if err := ro.SQL().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if sessions != 200 {
		t.Fatalf("sessions = %d, want 200", sessions)
	}
	if got := ftsCount(t, ro, "sharedbeacon"); got != 200 {
		t.Fatalf("sharedbeacon count = %d, want 200", got)
	}
	for i := 0; i < 200; i++ {
		word := fmt.Sprintf("concurrentword%03d", i)
		if got := ftsCount(t, ro, word); got != 1 {
			t.Fatalf("ftsCount(%q) = %d, want 1", word, got)
		}
	}
}
