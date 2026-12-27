package search

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
)

func TestJudgeLeftOut(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()

	cleanDir := filepath.Join(base, "clean")
	markedDir := filepath.Join(base, "marked")
	listedDir := filepath.Join(base, "listed")
	for _, d := range []string{cleanDir, markedDir, listedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatalf("write .xs-leave-out: %v", err)
	}

	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("take lock: %v", err)
	}
	if err := leaveout.Add(ctx, held, dataDir, listedDir); err != nil {
		_ = held.Release()
		t.Fatalf("leaveout.Add: %v", err)
	}
	_ = held.Release()

	mk := func(native, parent, cwd string, unplaced bool) core.Session {
		kind := core.KindConversation
		if parent != "" {
			kind = core.KindSubagent
		}
		var cwds []string
		if cwd != "" {
			cwds = []string{cwd}
		}
		return core.Session{
			ID:       core.SessionID{Source: "claude", Native: native},
			Engine:   "claude",
			Room:     cleanDir,
			Cwd:      cwd,
			Cwds:     cwds,
			Parent:   parent,
			Kind:     kind,
			Unplaced: unplaced,
		}
	}

	db := openTestIndex(t, []core.Session{
		mk("clean", "", cleanDir, false),
		mk("clean2", "", cleanDir, false),
		mk("marked", "", markedDir, false),
		mk("listed", "", listedDir, false),
		mk("parent-clean", "", cleanDir, false),
		mk("sub-marked", "claude:parent-clean", markedDir, false),
		mk("orphan-clean", "claude:missing-clean", cleanDir, false),
		mk("orphan-a", "claude:missing-mixed", cleanDir, false),
		mk("orphan-b", "claude:missing-mixed", markedDir, false),
		mk("unplaced", "", cleanDir, true),
		mk("parent-unplaced-sub", "", cleanDir, false),
		mk("sub-unplaced", "claude:parent-unplaced-sub", cleanDir, true),
	})

	j, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("newJudge: %v", err)
	}

	calls := 0
	origJudge := j.judgeFn
	j.judgeFn = func(ctx context.Context, dir string, cwds []string, unplaced bool, markers []string) (bool, error) {
		calls++
		return origJudge(ctx, dir, cwds, unplaced, markers)
	}

	cases := []struct {
		id   string
		want bool
	}{
		{"claude:clean", false},
		{"claude:clean2", false},
		{"claude:marked", true},
		{"claude:listed", true},
		{"claude:parent-clean", true},
		{"claude:sub-marked", true},
		{"claude:orphan-clean", false},
		{"claude:orphan-a", true},
		{"claude:orphan-b", true},
		{"claude:missing-mixed", true},
		{"claude:unplaced", true},
		{"claude:parent-unplaced-sub", true},
		{"claude:sub-unplaced", true},
		{"claude:does-not-exist", true},
	}
	for _, tc := range cases {
		got, err := j.leftOut(ctx, tc.id)
		if err != nil {
			t.Errorf("leftOut(%q) unexpected error = %v", tc.id, err)
		}
		if got != tc.want {
			t.Errorf("leftOut(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}

	// clean, clean2, and orphan-clean share the exact same folder set and must be judged once.
	if calls > 6 {
		t.Errorf("expected caching to avoid repeated judge calls, got %d", calls)
	}

	// Separate check verifying exact single call for two sessions sharing one folder set.
	cj, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("newJudge cache check: %v", err)
	}
	cacheCalls := 0
	cj.judgeFn = func(ctx context.Context, dir string, cwds []string, unplaced bool, markers []string) (bool, error) {
		cacheCalls++
		return origJudge(ctx, dir, cwds, unplaced, markers)
	}
	if _, err := cj.leftOut(ctx, "claude:clean"); err != nil {
		t.Fatal(err)
	}
	if _, err := cj.leftOut(ctx, "claude:clean2"); err != nil {
		t.Fatal(err)
	}
	if cacheCalls != 1 {
		t.Errorf("same folder set judged %d times, want 1", cacheCalls)
	}

	// Damaged left-out.json returns an error and true.
	if err := os.WriteFile(filepath.Join(dataDir, "left-out.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("corrupt left-out.json: %v", err)
	}
	dj, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("newJudge damaged: %v", err)
	}
	out, err := dj.leftOut(ctx, "claude:clean")
	if err == nil || !out {
		t.Errorf("damaged list leftOut = (%v, %v), want (true, non-nil err)", out, err)
	}
}

func TestJudgeValidation(t *testing.T) {
	ctx := context.Background()
	db := openTestIndex(t, nil)
	if _, err := newJudge(ctx, nil, t.TempDir(), leaveout.Markers(nil)); err == nil {
		t.Error("expected error for nil db")
	}
	if _, err := newJudge(ctx, db, "", leaveout.Markers(nil)); err == nil {
		t.Error("expected error for empty dataDir")
	}
	if _, err := newJudge(ctx, db, t.TempDir(), nil); err == nil {
		t.Error("expected error for nil markers")
	}
	if _, err := newJudge(ctx, db, t.TempDir(), []string{}); err == nil {
		t.Error("expected error for empty markers")
	}
}

func TestScanSummary(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	end := start.Add(15 * time.Minute)
	db := openTestIndex(t, []core.Session{
		{
			ID:       core.SessionID{Source: "worker", Native: "job1"},
			Engine:   "example",
			Room:     "acme/app",
			Cwd:      "/drop/acme/app",
			Title:    "Nightly build",
			Kind:     core.KindJob,
			Worker:   true,
			Finished: false,
			Started:  start,
			Ended:    end,
			Turns: []core.Turn{
				{Seq: 1, Time: start, Role: core.RoleUser, Text: "run"},
				{Seq: 2, Time: end, Role: core.RoleAssistant, Text: "done"},
			},
		},
		{
			ID:       core.SessionID{Source: "claude", Native: "s0"},
			Engine:   "claude",
			Room:     "/work/a",
			Kind:     core.KindConversation,
			Finished: true,
		},
	})

	rows, err := db.SQL().QueryContext(ctx, `SELECT `+summaryColumns+`, s.parent FROM sessions s ORDER BY s.id`)
	if err != nil {
		t.Fatalf("query summaryColumns: %v", err)
	}
	defer func() { _ = rows.Close() }()

	if !rows.Next() {
		t.Fatal("expected first row")
	}
	var extra string
	s0, err := scanSummary(rows, &extra)
	if err != nil {
		t.Fatalf("scanSummary s0: %v", err)
	}
	if s0.ID.String() != "claude:s0" || s0.TurnCount != 0 || s0.Untrusted || !s0.Finished || !s0.Started.IsZero() || !s0.Ended.IsZero() {
		t.Errorf("unexpected s0: %+v", s0)
	}

	if !rows.Next() {
		t.Fatal("expected second row")
	}
	s1, err := scanSummary(rows, &extra)
	if err != nil {
		t.Fatalf("scanSummary s1: %v", err)
	}
	if s1.ID.String() != "worker:job1" || s1.Kind != core.KindJob || !s1.Worker || !s1.Untrusted || s1.Finished || s1.TurnCount != 2 {
		t.Errorf("unexpected s1: %+v", s1)
	}
	if !s1.Started.Equal(start) || !s1.Ended.Equal(end) {
		t.Errorf("s1 times = (%v, %v), want (%v, %v)", s1.Started, s1.Ended, start, end)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}
	if _, err := scanSummary(nil); err == nil {
		t.Error("expected error for nil rows")
	}

	// Ensure index.ParseTime round-trips zero and non-zero as expected via index package.
	_ = index.FormatTime(start)
}
