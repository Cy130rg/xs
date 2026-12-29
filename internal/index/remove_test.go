package index

import (
	"context"
	"errors"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/testkit"
)

func TestRemoveSessionGuards(t *testing.T) {
	db, held, _ := openTestDB(t)
	ctx := context.Background()
	id := core.SessionID{Source: "claude", Native: "s1"}

	var nilDB *DB
	if err := nilDB.RemoveSession(ctx, held, id); err == nil {
		t.Error("nil DB RemoveSession succeeded, want error")
	}
	var zeroDB DB
	if err := zeroDB.RemoveSession(ctx, held, id); err == nil {
		t.Error("zero DB RemoveSession succeeded, want error")
	}
	if err := db.RemoveSession(ctx, nil, id); err == nil {
		t.Error("nil lock RemoveSession succeeded, want error")
	}
	for _, bad := range []core.SessionID{{}, {Source: "claude", Native: ""}, {Source: "a/b", Native: "s1"}} {
		if err := db.RemoveSession(ctx, held, bad); err == nil {
			t.Errorf("RemoveSession(%+v) succeeded, want error", bad)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.RemoveSession(canceled, held, id); !errors.Is(err, context.Canceled) {
		t.Errorf("RemoveSession(canceled) = %v, want context.Canceled", err)
	}
	if err := db.RemoveSession(ctx, held, core.SessionID{Source: "claude", Native: "absent"}); err != nil {
		t.Errorf("RemoveSession(absent) = %v, want nil", err)
	}
}

func TestRemoveSessionCascadeAndIsolation(t *testing.T) {
	db, held, dir := openTestDB(t)
	ctx := context.Background()
	ts := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	target := core.Session{
		ID:      core.SessionID{Source: "claude", Native: "parent-1"},
		Engine:  "claude",
		Room:    "alpha",
		Cwd:     "/workspace/alpha",
		Title:   "TitleRemoveSecret",
		Kind:    core.KindConversation,
		Started: ts,
		Ended:   ts.Add(time.Minute),
		Cwds:    []string{"/workspace/alpha", "/workspace/alpha/sub"},
		Turns: []core.Turn{
			{Seq: 1, Time: ts, Role: core.RoleUser, Text: "MainRemoveToken one"},
			{Seq: 2, Time: ts.Add(time.Second), Role: core.RoleToolResult, Tool: "shell", Text: "ToolRemoveToken two"},
		},
	}
	subSameSource := core.Session{
		ID:     core.SessionID{Source: "claude", Native: "parent-1.subagents.agent-1"},
		Engine: "claude",
		Cwd:    "/workspace/alpha",
		Title:  "SubRemoveTitle",
		Parent: target.ID.String(),
		Kind:   core.KindSubagent,
		Cwds:   []string{"/workspace/alpha"},
		Turns:  []core.Turn{{Seq: 1, Time: ts, Role: core.RoleAssistant, Text: "SubRemoveToken three"}},
	}
	otherSourceSameParent := core.Session{
		ID:     core.SessionID{Source: "worker", Native: "job-9"},
		Engine: "claude",
		Cwd:    "/workspace/other",
		Title:  "CrossSourceKeep",
		Parent: target.ID.String(),
		Kind:   core.KindJob,
		Worker: true,
		Cwds:   []string{"/workspace/other"},
		Turns:  []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "CrossSourceKeepToken"}},
	}
	unrelated := core.Session{
		ID:     core.SessionID{Source: "claude", Native: "keep-1"},
		Engine: "claude",
		Room:   "beta",
		Cwd:    "/workspace/beta",
		Title:  "UnrelatedKeep",
		Kind:   core.KindConversation,
		Cwds:   []string{"/workspace/beta"},
		Turns:  []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "UnrelatedKeepToken"}},
	}

	for _, s := range []core.Session{target, subSameSource, otherSourceSameParent, unrelated} {
		if err := db.WriteSession(ctx, held, s); err != nil {
			t.Fatalf("WriteSession(%s): %v", s.ID, err)
		}
	}

	if err := db.RemoveSession(ctx, held, target.ID); err != nil {
		t.Fatalf("RemoveSession(%s): %v", target.ID, err)
	}

	// Target and its same-source subagent are gone from all tables.
	for _, id := range []core.SessionID{target.ID, subSameSource.ID} {
		for _, q := range []struct {
			name string
			sql  string
		}{
			{"sessions", `SELECT count(*) FROM sessions WHERE id = ?`},
			{"turns", `SELECT count(*) FROM turns WHERE session_id = ?`},
			{"session_cwds", `SELECT count(*) FROM session_cwds WHERE session_id = ?`},
		} {
			var n int
			if err := db.SQL().QueryRow(q.sql, id.String()).Scan(&n); err != nil {
				t.Fatalf("count %s for %s: %v", q.name, id, err)
			}
			if n != 0 {
				t.Errorf("%s count for %s = %d, want 0", q.name, id, n)
			}
		}
	}
	for _, w := range []string{"MainRemoveToken", "ToolRemoveToken", "SubRemoveToken"} {
		if n := ftsCount(t, db, w); n != 0 {
			t.Errorf("ftsCount(%q) = %d, want 0", w, n)
		}
	}

	// Cross-source session with same parent string and unrelated session stay intact.
	for _, keep := range []core.Session{otherSourceSameParent, unrelated} {
		got := readSession(t, db, keep.ID)
		if got.Title != keep.Title || len(got.Turns) != len(keep.Turns) {
			t.Errorf("kept session %s altered: %+v", keep.ID, got)
		}
	}
	for _, w := range []string{"CrossSourceKeepToken", "UnrelatedKeepToken"} {
		if n := ftsCount(t, db, w); n != 1 {
			t.Errorf("ftsCount(%q) = %d, want 1", w, n)
		}
	}

	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	testkit.NoSecretIn(t, dir,
		"TitleRemoveSecret", "MainRemoveToken", "ToolRemoveToken",
		"SubRemoveTitle", "SubRemoveToken",
	)
}

func TestRemoveSessionKeepsSameSourceNonSubagent(t *testing.T) {
	db, held, _ := openTestDB(t)
	ctx := context.Background()
	ts := time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC)

	parent := core.Session{
		ID: core.SessionID{Source: "runs", Native: "parent"}, Engine: "e",
		Cwd: "/w", Cwds: []string{"/w"}, Kind: core.KindConversation,
		Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "parent"}},
	}
	sub := core.Session{
		ID: core.SessionID{Source: "runs", Native: "sub"}, Engine: "e",
		Parent: parent.ID.String(), Cwd: "/w", Cwds: []string{"/w"}, Kind: core.KindSubagent,
		Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "sub"}},
	}
	job := core.Session{
		ID: core.SessionID{Source: "runs", Native: "job"}, Engine: "e",
		Parent: parent.ID.String(), Cwd: "/w", Cwds: []string{"/w"}, Kind: core.KindJob,
		Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "job"}},
	}
	conv := core.Session{
		ID: core.SessionID{Source: "runs", Native: "conv"}, Engine: "e",
		Parent: parent.ID.String(), Cwd: "/w", Cwds: []string{"/w"}, Kind: core.KindConversation,
		Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "conv"}},
	}
	for _, s := range []core.Session{parent, sub, job, conv} {
		if err := db.WriteSession(ctx, held, s); err != nil {
			t.Fatalf("WriteSession(%s): %v", s.ID, err)
		}
	}
	if err := db.RemoveSession(ctx, held, parent.ID); err != nil {
		t.Fatalf("RemoveSession: %v", err)
	}
	for _, gone := range []core.SessionID{parent.ID, sub.ID} {
		var n int
		if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, gone.String()).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s count = %d (err=%v), want 0", gone, n, err)
		}
	}
	for _, keep := range []core.SessionID{job.ID, conv.ID} {
		var n int
		if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, keep.String()).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s count = %d (err=%v), want 1", keep, n, err)
		}
	}
}
