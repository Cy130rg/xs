package search

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/leaveout"
)

func TestRecent(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	room := filepath.Join(base, "alpha")
	marked := filepath.Join(base, "marked")
	for _, d := range []string{room, marked} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(marked, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatalf("write .xs-leave-out: %v", err)
	}

	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	mk := func(native string, kind core.Kind, cwd string, worker bool, started, ended time.Time, turnCount int) core.Session {
		turns := make([]core.Turn, turnCount)
		for i := range turnCount {
			turns[i] = core.Turn{Seq: i + 1, Role: core.RoleUser, Text: "hi"}
		}
		src := "claude"
		if worker {
			src = "worker"
		}
		return core.Session{
			ID:       core.SessionID{Source: src, Native: native},
			Engine:   "claude",
			Room:     room,
			Cwd:      cwd,
			Cwds:     []string{cwd},
			Kind:     kind,
			Worker:   worker,
			Finished: true,
			Started:  started,
			Ended:    ended,
			Turns:    turns,
		}
	}

	db := openTestIndex(t, []core.Session{
		mk("s-newest", core.KindConversation, room, false, t0, t0.Add(5*time.Hour), 2),
		mk("s-hidden-1", core.KindConversation, marked, false, t0, t0.Add(4*time.Hour), 1),
		mk("s-tie-b", core.KindConversation, room, false, t0, t0.Add(3*time.Hour), 0),
		mk("s-tie-a", core.KindSubagent, room, false, t0, t0.Add(3*time.Hour), 3),
		mk("s-hidden-2", core.KindConversation, marked, false, t0, t0.Add(2*time.Hour), 1),
		mk("s-started-only", core.KindConversation, room, false, t0.Add(1*time.Hour), time.Time{}, 1),
		mk("s-no-time", core.KindConversation, room, false, time.Time{}, time.Time{}, 0),
		mk("w-job", core.KindJob, room, true, t0, t0.Add(6*time.Hour), 4),
	})

	// Validation errors.
	if _, err := Recent(ctx, db, dataDir, withSrc(Filter{AllRooms: true}), 0, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for limit < 1")
	}
	if _, err := Recent(ctx, nil, dataDir, withSrc(Filter{AllRooms: true}), 5, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for nil db")
	}
	if _, err := Recent(ctx, db, "", withSrc(Filter{AllRooms: true}), 5, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for empty dataDir")
	}

	// Full ordering without workers; left-out sessions skipped; subagent included.
	res, err := Recent(ctx, db, dataDir, withSrc(Filter{Room: room}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Recent() error = %v", err)
	}
	if res.Notice != core.Notice {
		t.Errorf("Notice = %q, want %q", res.Notice, core.Notice)
	}
	var gotIDs []string
	turnsByID := make(map[string]int)
	for _, s := range res.Sessions {
		gotIDs = append(gotIDs, s.ID.String())
		turnsByID[s.ID.String()] = s.TurnCount
	}
	wantIDs := []string{
		"claude:s-newest",
		"claude:s-tie-a",
		"claude:s-tie-b",
		"claude:s-started-only",
		"claude:s-no-time",
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("got IDs %v, want %v", gotIDs, wantIDs)
	}
	if turnsByID["claude:s-tie-a"] != 3 || turnsByID["claude:s-tie-b"] != 0 || turnsByID["claude:s-newest"] != 2 {
		t.Errorf("unexpected turn counts: %v", turnsByID)
	}

	// Limit counts only allowed sessions when left-out ones lie between them.
	lim, err := Recent(ctx, db, dataDir, withSrc(Filter{Room: room}), 3, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Recent(limit=3) error = %v", err)
	}
	var limIDs []string
	for _, s := range lim.Sessions {
		limIDs = append(limIDs, s.ID.String())
	}
	if !slices.Equal(limIDs, wantIDs[:3]) {
		t.Errorf("limit=3 got %v, want %v", limIDs, wantIDs[:3])
	}

	// Workers only with Workers: true, marked Untrusted.
	wRes, err := Recent(ctx, db, dataDir, withSrc(Filter{AllRooms: true, Workers: true}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Recent(workers) error = %v", err)
	}
	if len(wRes.Sessions) != 1 || wRes.Sessions[0].ID.String() != "worker:w-job" || !wRes.Sessions[0].Untrusted || wRes.Sessions[0].TurnCount != 4 {
		t.Fatalf("unexpected worker results: %+v", wRes.Sessions)
	}

	// Empty result has Notice and non-nil Sessions marshaling as [].
	empty, err := Recent(ctx, db, dataDir, withSrc(Filter{Room: filepath.Join(base, "none")}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Recent(empty) error = %v", err)
	}
	if empty.Notice != core.Notice || empty.Sessions == nil {
		t.Fatalf("empty result invalid: %+v", empty)
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty: %v", err)
	}
	if !strings.Contains(string(raw), `"sessions":[]`) {
		t.Errorf("empty JSON = %s, want sessions:[]", raw)
	}
}
