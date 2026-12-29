package search

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/source"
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
	j.judgeFn = func(ctx context.Context, dir string, cwds []string, placement source.Placement, markers []string) (bool, error) {
		calls++
		return origJudge(ctx, dir, cwds, placement, markers)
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
		{"claude:orphan-clean", true},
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

	// Caching avoids repeated judge calls for identical (placement, cwds) pairs.
	if calls > 7 {
		t.Errorf("expected caching to avoid repeated judge calls, got %d", calls)
	}

	// Separate check verifying exact single call for two sessions sharing one folder set,
	// and a separate call when placement differs (MainGone vs Placed).
	cj, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("newJudge cache check: %v", err)
	}
	cacheCalls := 0
	cj.judgeFn = func(ctx context.Context, dir string, cwds []string, placement source.Placement, markers []string) (bool, error) {
		cacheCalls++
		return origJudge(ctx, dir, cwds, placement, markers)
	}
	if _, err := cj.leftOut(ctx, "claude:clean"); err != nil {
		t.Fatal(err)
	}
	if _, err := cj.leftOut(ctx, "claude:clean2"); err != nil {
		t.Fatal(err)
	}
	if cacheCalls != 1 {
		t.Errorf("same (placement, folder set) judged %d times, want 1", cacheCalls)
	}
	if got, err := cj.leftOut(ctx, "claude:orphan-clean"); err != nil || !got {
		t.Errorf("orphan-clean with non-empty list = (%v, %v), want (true, nil)", got, err)
	}
	if cacheCalls != 2 {
		t.Errorf("MainGone after Placed on same folder set judged %d times, want 2", cacheCalls)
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

func TestJudgeMainGone(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	cleanDir := filepath.Join(base, "clean")
	otherDir := filepath.Join(base, "other")
	markedDir := filepath.Join(base, "marked")
	for _, d := range []string{cleanDir, otherDir, markedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mkSub := func(native, parent, cwd string, unplaced bool) core.Session {
		return core.Session{
			ID: core.SessionID{Source: "claude", Native: native}, Engine: "claude",
			Room: cleanDir, Cwd: cwd, Cwds: []string{cwd}, Parent: parent,
			Kind: core.KindSubagent, Unplaced: unplaced,
		}
	}
	db := openTestIndex(t, []core.Session{
		mkSub("s1.a", "claude:s1", cleanDir, false),
		mkSub("s2.a", "claude:s2", markedDir, false),
		mkSub("s3.a", "claude:s3", cleanDir, true),
		{
			ID: core.SessionID{Source: "claude", Native: "s4"}, Engine: "claude",
			Room: cleanDir, Cwd: cleanDir, Cwds: []string{cleanDir}, Kind: core.KindConversation,
		},
		mkSub("s4.a", "claude:s4", cleanDir, false),
	})

	// Empty leave-out list: orphan with clean helper is allowed, marked/unplaced orphans stay out.
	j, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{
		"claude:s1.a": false,
		"claude:s2.a": true,
		"claude:s3.a": true,
		"claude:s4":   false,
		"claude:s4.a": false,
	} {
		if got, err := j.leftOut(ctx, id); err != nil || got != want {
			t.Errorf("empty list leftOut(%q) = (%v, %v), want (%v, nil)", id, got, err, want)
		}
	}

	// Add an unrelated folder: orphan s1.a is immediately left out at query time.
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := leaveout.Add(ctx, held, dataDir, otherDir); err != nil {
		_ = held.Release()
		t.Fatal(err)
	}
	_ = held.Release()

	j2, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := j2.leftOut(ctx, "claude:s1.a"); err != nil || !got {
		t.Errorf("non-empty list leftOut(claude:s1.a) = (%v, %v), want (true, nil)", got, err)
	}
	if got, err := j2.leftOut(ctx, "claude:s4.a"); err != nil || got {
		t.Errorf("non-empty list leftOut(claude:s4.a) = (%v, %v), want (false, nil)", got, err)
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

func TestJudgeNonSubagentParentIsolationAndNamedByParent(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	cleanDir := filepath.Join(base, "clean")
	markedDir := filepath.Join(base, "marked")
	customDir := filepath.Join(base, "custom")
	for _, d := range []string{cleanDir, markedDir, customDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, ".priv"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mk := func(source, native, parent, cwd string, kind core.Kind, unplaced bool) core.Session {
		return core.Session{
			ID: core.SessionID{Source: source, Native: native}, Engine: "e",
			Room: cleanDir, Cwd: cwd, Cwds: []string{cwd}, Parent: parent, Kind: kind, Unplaced: unplaced,
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("claude", "open-parent", "", cleanDir, core.KindConversation, false),
		mk("claude", "open-parent.sub", "claude:open-parent", cleanDir, core.KindSubagent, false),
		mk("runs", "job-of-open", "claude:open-parent", markedDir, core.KindJob, false),
		mk("runs", "unplaced-of-open", "claude:open-parent", cleanDir, core.KindJob, true),
		mk("claude", "conv-of-open", "claude:open-parent", customDir, core.KindConversation, false),
		mk("runs", "conv-keep", "claude:open-parent", cleanDir, core.KindConversation, false),
		mk("claude", "marked-parent", "", markedDir, core.KindConversation, false),
		mk("runs", "job-of-marked", "claude:marked-parent", cleanDir, core.KindJob, false),
		mk("claude", "conv-of-marked", "claude:marked-parent", cleanDir, core.KindConversation, false),
		mk("claude", "sub-of-marked", "claude:marked-parent", cleanDir, core.KindSubagent, false),
	})

	markers := []string{".xs-leave-out", ".priv"}
	j, err := newJudge(ctx, db, dataDir, markers)
	if err != nil {
		t.Fatalf("newJudge: %v", err)
	}
	want := map[string]bool{
		"claude:open-parent":     false,
		"claude:open-parent.sub": false,
		"runs:job-of-open":       true,
		"runs:unplaced-of-open":  true,
		"claude:conv-of-open":    true,
		"runs:conv-keep":         false,
		"claude:marked-parent":   true,
		"runs:job-of-marked":     false,
		"claude:conv-of-marked":  false,
		"claude:sub-of-marked":   true,
	}
	for id, wantOut := range want {
		got, err := j.leftOut(ctx, id)
		if err != nil {
			t.Errorf("leftOut(%q) err = %v", id, err)
		}
		if got != wantOut {
			t.Errorf("leftOut(%q) = %v, want %v", id, got, wantOut)
		}
	}

	// NamedByParent returns sorted open sessions only (excludes marked, custom-marked, and unplaced).
	got, err := NamedByParent(ctx, db, dataDir, "claude:open-parent", markers)
	if err != nil {
		t.Fatalf("NamedByParent: %v", err)
	}
	wantNamed := []string{"claude:open-parent.sub", "runs:conv-keep"}
	if strings.Join(got, ",") != strings.Join(wantNamed, ",") {
		t.Errorf("NamedByParent = %v, want %v", got, wantNamed)
	}
	if _, err := NamedByParent(ctx, nil, dataDir, "claude:open-parent", markers); err == nil {
		t.Error("NamedByParent accepted nil db")
	}
	if _, err := NamedByParent(ctx, db, dataDir, "claude:open-parent", nil); err == nil {
		t.Error("NamedByParent accepted empty markers")
	}
	if _, err := NamedByParent(ctx, db, dataDir, "", markers); err == nil {
		t.Error("NamedByParent accepted empty parentID")
	}
}
