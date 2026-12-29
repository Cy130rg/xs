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

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/leaveout"
)

func TestFilterRequiresSources(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	db := openTestIndex(t, []core.Session{
		{
			ID:      core.SessionID{Source: "claude", Native: "s1"},
			Engine:  "claude",
			Room:    base,
			Cwd:     base,
			Cwds:    []string{base},
			Kind:    core.KindConversation,
			Started: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
			Turns:   []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "helloword"}},
		},
	})
	markers := leaveout.Markers(nil)

	// Find rejects any Filter without configured sources.
	for _, tc := range []struct {
		name string
		f    Filter
	}{
		{"all_rooms", Filter{AllRooms: true}},
		{"room", Filter{Room: base}},
		{"source", Filter{AllRooms: true, Source: "claude"}},
		{"workers", Filter{AllRooms: true, Workers: true}},
	} {
		if _, err := Find(ctx, db, dataDir, "helloword", tc.f, 5, markers); err == nil {
			t.Errorf("Find(%s) without sources succeeded, want error", tc.name)
		}
	}

	// Recent rejects any Filter without configured sources.
	for _, tc := range []struct {
		name string
		f    Filter
	}{
		{"all_rooms", Filter{AllRooms: true}},
		{"room", Filter{Room: base}},
		{"source", Filter{AllRooms: true, Source: "claude"}},
		{"workers", Filter{AllRooms: true, Workers: true}},
	} {
		if _, err := Recent(ctx, db, dataDir, tc.f, 5, markers); err == nil {
			t.Errorf("Recent(%s) without sources succeeded, want error", tc.name)
		}
	}

	// WithRoom rejects any Filter without configured sources when it has a folder to look up.
	for _, tc := range []struct {
		name string
		f    Filter
	}{
		{"cwd", Filter{}},
		{"abs_path", Filter{Room: base}},
		{"bare_name", Filter{Room: filepath.Base(base)}},
		{"source_with_folder", Filter{Room: filepath.Base(base), Source: "claude"}},
		{"workers_with_folder", Filter{Room: filepath.Base(base), Workers: true}},
	} {
		if _, err := tc.f.WithRoom(ctx, db, dataDir, base, nil, markers); err == nil {
			t.Errorf("WithRoom(%s) without sources succeeded, want error", tc.name)
		}
	}

	// WithRoom succeeds without sources when no folder lookup happens.
	if _, err := (Filter{AllRooms: true}).WithRoom(ctx, db, dataDir, base, nil, markers); err != nil {
		t.Errorf("WithRoom(AllRooms) without sources failed: %v", err)
	}
	if _, err := (Filter{Source: "claude"}).WithRoom(ctx, db, dataDir, base, nil, markers); err != nil {
		t.Errorf("WithRoom(Source without Room) without sources failed: %v", err)
	}
	if _, err := (Filter{Workers: true}).WithRoom(ctx, db, dataDir, base, nil, markers); err != nil {
		t.Errorf("WithRoom(Workers without Room) without sources failed: %v", err)
	}
}

func TestFilterSourceValidationAndOrder(t *testing.T) {
	if err := (Filter{Workers: true, Source: "ci"}).Validate(); err == nil {
		t.Fatal("Validate accepted Workers and Source together")
	}
	if err := (Filter{AllRooms: true, Source: "ci"}).Validate(); err != nil {
		t.Fatalf("Validate rejected valid Source filter: %v", err)
	}

	f := (Filter{}).WithSources([]config.Source{
		{Name: "zeta"},
		{Name: "alpha", Hidden: true},
		{Name: "middle"},
		{Name: "alpha", Hidden: true}, // duplicate ignored
	})
	if got, want := f.SourceNames(), []string{"zeta", "alpha", "middle"}; !slices.Equal(got, want) {
		t.Errorf("SourceNames() = %v, want %v (settings order)", got, want)
	}
	if !f.HasSource("alpha") || f.HasSource("typo") {
		t.Errorf("HasSource mismatch: alpha=%v typo=%v", f.HasSource("alpha"), f.HasSource("typo"))
	}
}

func TestFindHiddenCountsAndPrivacy(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	alpha := findMkDir(t, base, "alpha", false)
	beta := findMkDir(t, base, "beta", false)
	tree := findMkDir(t, base, "tree", false)
	hiddenOnly := findMkDir(t, tree, "hiddenonly", false)
	leftOut := findMkDir(t, base, "leftout", true)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	mk := func(src, native, room string, worker bool, texts ...string) core.Session {
		turns := make([]core.Turn, len(texts))
		for i, txt := range texts {
			turns[i] = core.Turn{Seq: i + 1, Time: t0.Add(time.Duration(i) * time.Minute), Role: core.RoleUser, Text: txt}
		}
		return core.Session{
			ID: core.SessionID{Source: src, Native: native}, Engine: "claude",
			Room: room, Cwd: room, Cwds: []string{room}, Kind: core.KindConversation,
			Worker: worker, Turns: turns,
		}
	}

	db := openTestIndex(t, []core.Session{
		mk("attended", "a1", alpha, false, "sharedword alpha"),
		mk("auto", "u1", alpha, true, "sharedword auto"),
		mk("quiet", "q1", beta, false, "sharedword quiet1", "sharedword quiet2"),
		mk("ci", "c1", hiddenOnly, true, "sharedword ci1", "sharedword ci2", "sharedword ci3"),
		mk("ci", "c2", beta, true, "sharedword ci-outside"),
		mk("dropped", "d1", alpha, false, "sharedword dropped"),
		mk("ci", "c-sec", leftOut, true, "ghostonlyword", "sharedword secret"),
	})
	markers := leaveout.Markers(nil)
	sources := []config.Source{
		{Name: "attended"},
		{Name: "auto", Worker: true, Hidden: false},
		{Name: "quiet", Hidden: true},
		{Name: "ci", Worker: true, Hidden: true},
	}

	// Plain search from cwd (alpha): counts hidden sources across ALL folders.
	fCwd, err := (Filter{}).WithSources(sources).WithRoom(ctx, db, dataDir, alpha, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(cwd): %v", err)
	}
	resCwd, err := Find(ctx, db, dataDir, "sharedword", fCwd, 20, markers)
	if err != nil {
		t.Fatalf("Find(cwd): %v", err)
	}
	if resCwd.Total != 2 {
		t.Errorf("cwd Total = %d, want 2 (attended + auto)", resCwd.Total)
	}
	wantAllHidden := []HiddenCount{
		{Source: "ci", Hits: 4},
		{Source: "dropped", Hits: 1},
		{Source: "quiet", Hits: 2},
	}
	if !slices.Equal(resCwd.Hidden, wantAllHidden) {
		t.Errorf("cwd Hidden = %+v, want %+v", resCwd.Hidden, wantAllHidden)
	}

	// Explicit --folder PATH covering a hidden-only subfolder counts only below PATH.
	fTree, err := (Filter{Room: tree}).WithSources(sources).WithRoom(ctx, db, dataDir, alpha, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(tree): %v", err)
	}
	resTree, err := Find(ctx, db, dataDir, "sharedword", fTree, 20, markers)
	if err != nil {
		t.Fatalf("Find(tree): %v", err)
	}
	wantTreeHidden := []HiddenCount{{Source: "ci", Hits: 3}}
	if !slices.Equal(resTree.Hidden, wantTreeHidden) {
		t.Errorf("tree Hidden = %+v, want %+v", resTree.Hidden, wantTreeHidden)
	}

	// Bare folder name matching ignores hidden-only folders (and suggestions).
	if _, err := (Filter{Room: "hiddenonly"}).WithSources(sources).WithRoom(ctx, db, dataDir, alpha, nil, markers); err == nil || err.Error() != `no folder called "hiddenonly"` {
		t.Errorf("WithRoom(hiddenonly) plain err = %v, want no folder called", err)
	}
	if _, err := (Filter{Room: "hiddeno"}).WithSources(sources).WithRoom(ctx, db, dataDir, alpha, nil, markers); err == nil || err.Error() != `no folder called "hiddeno"` {
		t.Errorf("WithRoom(hiddeno) plain err = %v, want no folder called", err)
	}
	// With AllSources (show), bare folder name resolves hidden-only folder.
	if fShow, err := (Filter{Room: "hiddenonly", AllSources: true}).WithRoom(ctx, db, dataDir, alpha, nil, markers); err != nil || fShow.Room != hiddenOnly {
		t.Errorf("WithRoom(hiddenonly, AllSources) = (%q, %v), want %q", fShow.Room, err, hiddenOnly)
	}

	// Wordless search counts hidden hits too.
	resNoWords, err := Find(ctx, db, dataDir, "", (Filter{AllRooms: true, Role: core.RoleUser}).WithSources(sources), 20, markers)
	if err != nil {
		t.Fatalf("Find(no words): %v", err)
	}
	if !slices.Equal(resNoWords.Hidden, wantAllHidden) {
		t.Errorf("no-words Hidden = %+v, want %+v", resNoWords.Hidden, wantAllHidden)
	}

	// --source and -W suppress hidden counts and encode [] in JSON.
	for _, f := range []Filter{
		(Filter{AllRooms: true, Source: "ci"}).WithSources(sources),
		(Filter{AllRooms: true, Workers: true}).WithSources(sources),
	} {
		r, err := Find(ctx, db, dataDir, "sharedword", f, 20, markers)
		if err != nil {
			t.Fatalf("Find(%+v): %v", f, err)
		}
		if r.Hidden == nil || len(r.Hidden) != 0 {
			t.Errorf("Find(%+v) Hidden = %#v, want empty non-nil slice", f, r.Hidden)
		}
		raw, err := json.Marshal(r)
		if err != nil || !strings.Contains(string(raw), `"hidden":[]`) {
			t.Errorf("Find(%+v) json missing hidden:[]: %s (err=%v)", f, raw, err)
		}
	}

	// Word only in a left-out folder of a hidden source is never counted.
	resGhost, err := Find(ctx, db, dataDir, "ghostonlyword", (Filter{AllRooms: true}).WithSources(sources), 20, markers)
	if err != nil {
		t.Fatalf("Find(ghostonlyword): %v", err)
	}
	if resGhost.Total != 0 || len(resGhost.Hidden) != 0 {
		t.Errorf("ghostonlyword leaked: %+v", resGhost)
	}

	// Make sure an empty settings source list treats every indexed source as hidden.
	resEmptyCfg, err := Find(ctx, db, dataDir, "sharedword", (Filter{AllRooms: true}).WithSources(nil), 20, markers)
	if err != nil {
		t.Fatalf("Find(empty sources): %v", err)
	}
	if resEmptyCfg.Total != 0 || len(resEmptyCfg.Hidden) != 5 {
		t.Errorf("empty sources: Total=%d Hidden=%+v, want 0 and 5 sources", resEmptyCfg.Total, resEmptyCfg.Hidden)
	}

	// Ensure unused os import is exercised by checking left-out marker exists.
	if _, err := os.Stat(filepath.Join(leftOut, ".xs-leave-out")); err != nil {
		t.Fatalf("left-out marker missing: %v", err)
	}
}
