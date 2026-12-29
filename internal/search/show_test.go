package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/leaveout"
	"xs/internal/lock"
)

func TestShowMatchingRules(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	room := t.TempDir()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	mk := func(source, native, parent string, kind core.Kind, ended time.Time) core.Session {
		return core.Session{
			ID:       core.SessionID{Source: source, Native: native},
			Engine:   source,
			Room:     room,
			Cwd:      room,
			Cwds:     []string{room},
			Title:    "title-" + native,
			Parent:   parent,
			Kind:     kind,
			Finished: true,
			Started:  t0,
			Ended:    ended,
			Turns: []core.Turn{
				{Seq: 5, Time: t0.Add(2 * time.Minute), Role: core.RoleAssistant, Model: "m1", Text: "second"},
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "first"},
			},
		}
	}

	var sessions []core.Session
	// Rule 1: exact whole id (even when native part exists in another source and prefix matches more).
	// Rule 2: exact native part (unique across sources, even when another session shares prefix).
	sessions = append(sessions,
		mk("claude", "3f2a", "", core.KindConversation, t0.Add(1*time.Minute)),
		mk("claude", "3f2a-extra", "", core.KindConversation, t0.Add(2*time.Minute)),
		// Same native part in two sources.
		mk("claude", "dup", "", core.KindConversation, t0.Add(3*time.Minute)),
		mk("worker", "dup", "", core.KindJob, t0.Add(4*time.Minute)),
		// Rule 3: unique prefix (whole and native).
		mk("claude", "uniq-xyz-9", "", core.KindConversation, t0.Add(5*time.Minute)),
		// Rule 4: session with three subagents sharing its prefix.
		mk("claude", "fam1", "", core.KindConversation, t0.Add(6*time.Minute)),
		mk("claude", "fam1.a", "claude:fam1", core.KindSubagent, t0.Add(7*time.Minute)),
		mk("claude", "fam1.b", "claude:fam1", core.KindSubagent, t0.Add(8*time.Minute)),
		mk("claude", "fam1.c", "claude:fam1", core.KindSubagent, t0.Add(9*time.Minute)),
		// Two sessions and a subagent sharing a prefix.
		mk("claude", "mix-1", "", core.KindConversation, t0.Add(10*time.Minute)),
		mk("claude", "mix-1.sub", "claude:mix-1", core.KindSubagent, t0.Add(11*time.Minute)),
		mk("claude", "mix-2", "", core.KindConversation, t0.Add(12*time.Minute)),
		// Non-subagent parent mismatch: should be ambiguous.
		mk("claude", "orph-1", "", core.KindConversation, t0.Add(13*time.Minute)),
		mk("claude", "orph-1.sub", "claude:other", core.KindSubagent, t0.Add(14*time.Minute)),
		// Special LIKE/glob characters and case sensitivity.
		mk("claude", "pct%one", "", core.KindConversation, t0.Add(15*time.Minute)),
		mk("claude", "pctXone", "", core.KindConversation, t0.Add(16*time.Minute)),
		mk("claude", "und_one", "", core.KindConversation, t0.Add(17*time.Minute)),
		mk("claude", "undXone", "", core.KindConversation, t0.Add(18*time.Minute)),
		mk("claude", "star*one", "", core.KindConversation, t0.Add(19*time.Minute)),
		mk("claude", "starXone", "", core.KindConversation, t0.Add(20*time.Minute)),
		mk("claude", "CapAbc", "", core.KindConversation, t0.Add(21*time.Minute)),
		mk("claude", "capabc", "", core.KindConversation, t0.Add(22*time.Minute)),
	)
	// Add 25 sessions for pagination cap (20 max, More: true) and 20 for exact cap (More: false).
	for i := range 25 {
		sessions = append(sessions, mk("claude", fmt.Sprintf("many-%02d", i), "", core.KindConversation, t0.Add(time.Duration(100+i)*time.Minute)))
	}
	for i := range 20 {
		sessions = append(sessions, mk("claude", fmt.Sprintf("exact20-%02d", i), "", core.KindConversation, t0.Add(time.Duration(200+i)*time.Minute)))
	}

	db := openTestIndex(t, sessions)

	// Validation errors.
	if _, err := Show(ctx, db, dataDir, "", Filter{AllRooms: true}, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for empty idPrefix")
	}
	if _, err := Show(ctx, nil, dataDir, "3f2a", Filter{AllRooms: true}, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for nil db")
	}
	if _, err := Show(ctx, db, "", "3f2a", Filter{AllRooms: true}, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for empty dataDir")
	}
	if _, err := Show(ctx, db, dataDir, "3f2a", Filter{Room: room, AllRooms: true}, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for invalid filter")
	}

	// Build expected slices for 25 and 20 matches (newest first).
	var wantMany, wantExact20 []string
	for i := 24; i >= 5; i-- {
		wantMany = append(wantMany, fmt.Sprintf("claude:many-%02d", i))
	}
	for i := 19; i >= 0; i-- {
		wantExact20 = append(wantExact20, fmt.Sprintf("claude:exact20-%02d", i))
	}

	cases := []struct {
		name     string
		prefix   string
		wantID   string
		wantCand []string
		wantMore bool
	}{
		{name: "rule1_exact_whole", prefix: "claude:3f2a", wantID: "claude:3f2a"},
		{name: "rule1_exact_whole_disambiguates_dup", prefix: "worker:dup", wantID: "worker:dup"},
		{name: "rule2_exact_native_with_prefix_sibling", prefix: "3f2a", wantID: "claude:3f2a"},
		{name: "rule3_unique_native_prefix", prefix: "uniq-", wantID: "claude:uniq-xyz-9"},
		{name: "rule3_unique_whole_prefix", prefix: "claude:uniq", wantID: "claude:uniq-xyz-9"},
		{name: "rule4_parent_and_three_subagents", prefix: "fam", wantID: "claude:fam1"},
		{name: "same_native_two_sources", prefix: "dup", wantCand: []string{"worker:dup", "claude:dup"}},
		{name: "two_sessions_and_subagent", prefix: "mix-", wantCand: []string{"claude:mix-2", "claude:mix-1.sub", "claude:mix-1"}},
		{name: "other_parent_subagent_is_ambiguous", prefix: "orph-", wantCand: []string{"claude:orph-1.sub", "claude:orph-1"}},
		{name: "25_candidates_capped_at_20", prefix: "many-", wantCand: wantMany, wantMore: true},
		{name: "20_candidates_not_more", prefix: "exact20-", wantCand: wantExact20, wantMore: false},
		{name: "literal_percent", prefix: "pct%", wantID: "claude:pct%one"},
		{name: "literal_underscore", prefix: "und_", wantID: "claude:und_one"},
		{name: "literal_star", prefix: "star*", wantID: "claude:star*one"},
		{name: "case_sensitive_upper", prefix: "Cap", wantID: "claude:CapAbc"},
		{name: "case_sensitive_lower", prefix: "cap", wantID: "claude:capabc"},
		{name: "none_found", prefix: "nosuch"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Show(ctx, db, dataDir, tc.prefix, Filter{AllRooms: true}, leaveout.Markers(nil))
			if err != nil {
				t.Fatalf("Show(%q) error = %v", tc.prefix, err)
			}
			if res.Notice != core.Notice {
				t.Errorf("Notice = %q, want %q", res.Notice, core.Notice)
			}
			if tc.wantID != "" {
				if res.Session == nil || res.Session.ID.String() != tc.wantID {
					t.Fatalf("Session = %+v, want %s", res.Session, tc.wantID)
				}
				if len(res.Candidates) != 0 || res.More {
					t.Errorf("unexpected candidates=%d more=%v", len(res.Candidates), res.More)
				}
				// Turns must be ordered by seq and Cwds populated.
				if len(res.Session.Turns) != 2 || res.Session.Turns[0].Seq != 1 || res.Session.Turns[1].Seq != 5 {
					t.Errorf("Turns = %+v, want seq [1, 5]", res.Session.Turns)
				}
				if !slices.Equal(res.Session.Cwds, []string{room}) {
					t.Errorf("Cwds = %v, want [%s]", res.Session.Cwds, room)
				}
				return
			}
			if res.Session != nil {
				t.Fatalf("expected no Session, got %s", res.Session.ID)
			}
			var gotCands []string
			for _, c := range res.Candidates {
				gotCands = append(gotCands, c.ID.String())
			}
			if !slices.Equal(gotCands, tc.wantCand) || res.More != tc.wantMore {
				t.Errorf("Candidates=%v More=%v, want %v %v", gotCands, res.More, tc.wantCand, tc.wantMore)
			}
		})
	}
}

func TestShowFiltersAndWorkers(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	roomA := filepath.Join(base, "alpha")
	roomB := filepath.Join(base, "beta")
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	sessions := []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "s-a"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Finished: true, Started: t0, Ended: t0.Add(2 * time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Model: "model-old", Text: "early"},
				{Seq: 2, Time: t0.Add(time.Hour), Role: core.RoleAssistant, Model: "opus-5.6", Text: "mid"},
				{Seq: 3, Time: t0.Add(2 * time.Hour), Role: core.RoleAssistant, Model: "model-late", Text: "late"},
			},
		},
		{
			ID: core.SessionID{Source: "other", Native: "s-b"}, Engine: "codex",
			Room: roomB, Cwd: roomB, Cwds: []string{roomB}, Kind: core.KindConversation,
			Finished: true, Started: t0.Add(24 * time.Hour), Ended: t0.Add(26 * time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(24 * time.Hour), Role: core.RoleUser, Model: "other-m", Text: "b1"},
				{Seq: 2, Time: t0.Add(26 * time.Hour), Role: core.RoleAssistant, Model: "other-m", Text: "b2"},
			},
		},
		{
			ID: core.SessionID{Source: "worker", Native: "s-w"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindJob,
			Worker: true, Finished: false, Started: t0.Add(48 * time.Hour), Ended: t0.Add(49 * time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(48 * time.Hour), Role: core.RoleUser, Model: "opus-5.6", Text: "job"},
				{Seq: 2, Time: t0.Add(49 * time.Hour), Role: core.RoleAssistant, Model: "worker-late", Text: "job-done"},
			},
		},
	}
	db := openTestIndex(t, sessions)

	// Without Workers, a worker session is found and marked Untrusted.
	res, err := Show(ctx, db, dataDir, "s-w", Filter{AllRooms: true}, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Show worker without flag: %v", err)
	}
	if res.Session == nil || res.Session.ID.String() != "worker:s-w" || !res.Untrusted {
		t.Fatalf("worker result = %+v, want worker:s-w with Untrusted=true", res)
	}

	// Each filter narrows the matched session while keeping ALL of its turns.
	cases := []struct {
		name      string
		f         Filter
		wantID    string
		wantTurns int
		wantUntr  bool
	}{
		{name: "room", f: Filter{Room: roomB}, wantID: "other:s-b", wantTurns: 2},
		{name: "engine", f: Filter{AllRooms: true, Engine: "codex"}, wantID: "other:s-b", wantTurns: 2},
		{name: "model", f: Filter{AllRooms: true, Model: "model-old"}, wantID: "claude:s-a", wantTurns: 3},
		{name: "since", f: Filter{AllRooms: true, Since: t0.Add(48*time.Hour + 30*time.Minute)}, wantID: "worker:s-w", wantTurns: 2, wantUntr: true},
		{name: "until", f: Filter{AllRooms: true, Until: t0.Add(30 * time.Minute)}, wantID: "claude:s-a", wantTurns: 3},
		{name: "workers_only", f: Filter{AllRooms: true, Workers: true}, wantID: "worker:s-w", wantTurns: 2, wantUntr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Show(ctx, db, dataDir, "s-", tc.f, leaveout.Markers(nil))
			if err != nil {
				t.Fatalf("Show error = %v", err)
			}
			if got.Session == nil || got.Session.ID.String() != tc.wantID {
				t.Fatalf("got %+v, want %s", got, tc.wantID)
			}
			if len(got.Session.Turns) != tc.wantTurns {
				t.Errorf("turns = %d, want %d (filters must never drop turns)", len(got.Session.Turns), tc.wantTurns)
			}
			if got.Untrusted != tc.wantUntr {
				t.Errorf("Untrusted = %v, want %v", got.Untrusted, tc.wantUntr)
			}
		})
	}

	// Candidate summaries carry their own Untrusted flag.
	both, err := Show(ctx, db, dataDir, "s-", Filter{AllRooms: true}, leaveout.Markers(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(both.Candidates) != 3 {
		t.Fatalf("candidates = %d, want 3", len(both.Candidates))
	}
	untrustedByID := map[string]bool{}
	for _, c := range both.Candidates {
		untrustedByID[c.ID.String()] = c.Untrusted
	}
	if !untrustedByID["worker:s-w"] || untrustedByID["claude:s-a"] || untrustedByID["other:s-b"] {
		t.Errorf("unexpected candidate Untrusted flags: %v", untrustedByID)
	}
}

func TestShowLeftOut(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	clean := filepath.Join(base, "clean")
	marked := filepath.Join(base, "marked")
	listed := filepath.Join(base, "listed")
	for _, d := range []string{clean, marked, listed} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(marked, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := leaveout.Add(ctx, held, dataDir, listed); err != nil {
		_ = held.Release()
		t.Fatal(err)
	}
	_ = held.Release()

	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	mk := func(native, parent, cwd string, kind core.Kind) core.Session {
		return core.Session{
			ID: core.SessionID{Source: "claude", Native: native}, Engine: "claude",
			Room: clean, Cwd: cwd, Cwds: []string{cwd}, Parent: parent, Kind: kind,
			Finished: true, Started: t0, Ended: t0.Add(time.Minute),
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("shared-ok", "", clean, core.KindConversation),
		mk("shared-hidden", "", listed, core.KindConversation),
		mk("parent-bad", "", clean, core.KindConversation),
		mk("parent-bad.sub", "claude:parent-bad", marked, core.KindSubagent),
	})

	// Two sessions share "shared-"; one is left out, so the allowed one is shown directly.
	res, err := Show(ctx, db, dataDir, "shared-", Filter{AllRooms: true}, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Show(shared-) error = %v", err)
	}
	if res.Session == nil || res.Session.ID.String() != "claude:shared-ok" {
		t.Fatalf("got %+v, want claude:shared-ok", res)
	}

	// Session whose subagent was in a .xs-leave-out folder is not found, nor is the subagent.
	for _, id := range []string{"claude:parent-bad", "parent-bad", "claude:parent-bad.sub", "parent-bad.sub"} {
		r, err := Show(ctx, db, dataDir, id, Filter{AllRooms: true}, leaveout.Markers(nil))
		if err != nil {
			t.Fatalf("Show(%q) error = %v", id, err)
		}
		if r.Session != nil || len(r.Candidates) != 0 {
			t.Errorf("Show(%q) revealed left-out session: %+v", id, r)
		}
	}

	// Damaged left-out.json returns an error.
	if err := os.WriteFile(filepath.Join(dataDir, "left-out.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Show(ctx, db, dataDir, "shared-ok", Filter{AllRooms: true}, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for damaged left-out.json")
	}
}

func TestShowLegacyHarnessRole(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	room := t.TempDir()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	db := openTestIndex(t, []core.Session{{
		ID: core.SessionID{Source: "claude", Native: "legacy-show"}, Engine: "claude",
		Room: room, Cwd: room, Cwds: []string{room}, Kind: core.KindConversation,
		Finished: true, Started: t0, Ended: t0.Add(time.Minute),
		Turns: []core.Turn{
			{Seq: 1, Time: t0, Role: core.RoleSystem, Text: "old stored system note"},
			{Seq: 2, Time: t0.Add(time.Second), Role: core.RoleUser, Text: "follow-up"},
		},
	}})
	if _, err := db.SQL().Exec(`UPDATE turns SET role = 'harness' WHERE session_id = 'claude:legacy-show' AND seq = 1`); err != nil {
		t.Fatalf("update legacy role: %v", err)
	}

	res, err := Show(ctx, db, dataDir, "claude:legacy-show", Filter{AllRooms: true}, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Show() error = %v", err)
	}
	if res.Session == nil || len(res.Session.Turns) != 2 {
		t.Fatalf("unexpected Show result: %+v", res)
	}
	if res.Session.Turns[0].Role != core.RoleSystem {
		t.Errorf("turn 1 role = %q, want %q", res.Session.Turns[0].Role, core.RoleSystem)
	}
	if res.Session.Turns[1].Role != core.RoleUser {
		t.Errorf("turn 2 role = %q, want %q", res.Session.Turns[1].Role, core.RoleUser)
	}
}
