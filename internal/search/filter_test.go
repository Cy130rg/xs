package search

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/source"
	"xs/internal/testkit"
)

func loadNY(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}
	return loc
}

func testSources(names ...string) []config.Source {
	out := make([]config.Source, len(names))
	for i, n := range names {
		out[i] = config.Source{Name: n}
	}
	return out
}

func testSearchSources() []config.Source {
	return []config.Source{
		{Name: "claude"},
		{Name: "codex"},
		{Name: "worker", Worker: true, Hidden: true},
	}
}

func withSrc(f Filter) Filter {
	return f.WithSources(testSearchSources())
}

func TestParseWhen(t *testing.T) {
	ny := loadNY(t)
	now := time.Date(2026, 12, 24, 15, 30, 0, 0, ny)
	plusTwo := time.FixedZone("UTC+2", 2*3600)

	cases := []struct {
		name    string
		in      string
		end     bool
		want    time.Time
		wantErr bool
	}{
		{name: "30m", in: "30m", want: now.Add(-30 * time.Minute)},
		{name: "0m", in: "0m", want: now},
		{name: "12h", in: "12h", want: now.Add(-12 * time.Hour)},
		{name: "3d", in: "3d", want: now.Add(-3 * 24 * time.Hour)},
		{name: "2w", in: "2w", want: now.Add(-14 * 24 * time.Hour)},
		{name: "date_start", in: "2026-12-24", end: false, want: time.Date(2026, 12, 24, 0, 0, 0, 0, ny)},
		{name: "date_end", in: "2026-12-24", end: true, want: time.Date(2026, 12, 25, 0, 0, 0, 0, ny)},
		{name: "dst_spring_start", in: "2026-03-08", end: false, want: time.Date(2026, 3, 8, 0, 0, 0, 0, ny)},
		{name: "dst_spring_end", in: "2026-03-08", end: true, want: time.Date(2026, 3, 9, 0, 0, 0, 0, ny)},
		{name: "dst_fall_start", in: "2026-11-01", end: false, want: time.Date(2026, 11, 1, 0, 0, 0, 0, ny)},
		{name: "dst_fall_end", in: "2026-11-01", end: true, want: time.Date(2026, 11, 2, 0, 0, 0, 0, ny)},
		{name: "local_datetime", in: "2026-12-24T18:30", want: time.Date(2026, 12, 24, 18, 30, 0, 0, ny)},
		{name: "local_datetime_sec", in: "2026-12-24T18:30:45", want: time.Date(2026, 12, 24, 18, 30, 45, 0, ny)},
		{name: "rfc3339_utc", in: "2026-12-24T18:30:45Z", want: time.Date(2026, 12, 24, 18, 30, 45, 0, time.UTC)},
		{name: "rfc3339_offset", in: "2026-12-24T18:30:45+02:00", want: time.Date(2026, 12, 24, 18, 30, 45, 0, plusTwo)},
		{name: "empty", in: "", wantErr: true},
		{name: "negative_days", in: "-3d", wantErr: true},
		{name: "plus_days", in: "+3d", wantErr: true},
		{name: "bad_unit", in: "3x", wantErr: true},
		{name: "huge_number", in: "99999999999999999999d", wantErr: true},
		{name: "duration_overflow", in: "1000000w", wantErr: true},
		{name: "bad_date", in: "2026-02-30", wantErr: true},
		{name: "garbage", in: "yesterday", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseWhen(tc.in, now, tc.end)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseWhen(%q) succeeded (%v), want error", tc.in, got)
				}
				msg := err.Error()
				for _, hint := range []string{"30m", "12h", "3d", "2w", "2026-12-24"} {
					if !strings.Contains(msg, hint) {
						t.Errorf("ParseWhen(%q) error %q missing hint %q", tc.in, msg, hint)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseWhen(%q) error = %v", tc.in, err)
			}
			if !got.Equal(tc.want) {
				t.Errorf("ParseWhen(%q, end=%v) = %v, want %v", tc.in, tc.end, got, tc.want)
			}
			_, gotOff := got.Zone()
			_, wantOff := tc.want.Zone()
			if gotOff != wantOff {
				t.Errorf("ParseWhen(%q) zone offset = %d, want %d", tc.in, gotOff, wantOff)
			}
		})
	}
}

func TestFilterValidate(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		filter  Filter
		wantErr bool
	}{
		{name: "empty", filter: Filter{}},
		{name: "room_engine_model", filter: Filter{Room: "/home/sam/work/atlas", Engine: "claude", Model: "opus 5.6"}},
		{name: "all_rooms_range", filter: Filter{AllRooms: true, Since: t1, Until: t2}},
		{name: "workers_since", filter: Filter{Workers: true, Since: t1}},
		{name: "valid_kind_conversation", filter: Filter{Kind: core.KindConversation}},
		{name: "valid_kind_job", filter: Filter{Kind: core.KindJob}},
		{name: "valid_kind_subagent", filter: Filter{Kind: core.KindSubagent}},
		{name: "valid_role_user", filter: Filter{Role: core.RoleUser}},
		{name: "valid_role_assistant", filter: Filter{Role: core.RoleAssistant}},
		{name: "valid_role_tool_call", filter: Filter{Role: core.RoleToolCall}},
		{name: "valid_role_tool_result", filter: Filter{Role: core.RoleToolResult}},
		{name: "valid_role_system", filter: Filter{Role: core.RoleSystem}},
		{name: "valid_tool_and_session", filter: Filter{Tool: "Bash", Session: "claude:abc"}},
		{name: "room_and_all", filter: Filter{Room: "pmo", AllRooms: true}, wantErr: true},
		{name: "since_equal_until", filter: Filter{Since: t1, Until: t1}, wantErr: true},
		{name: "since_after_until", filter: Filter{Since: t2, Until: t1}, wantErr: true},
		{name: "invalid_model", filter: Filter{Model: "[1m]"}, wantErr: true},
		{name: "date_only_model", filter: Filter{Model: "2026-01-01"}, wantErr: true},
		{name: "invalid_kind_bogus", filter: Filter{Kind: "bogus"}, wantErr: true},
		{name: "invalid_kind_case", filter: Filter{Kind: "Conversation"}, wantErr: true},
		{name: "invalid_role_bogus", filter: Filter{Role: "bogus"}, wantErr: true},
		{name: "invalid_role_case", filter: Filter{Role: "User"}, wantErr: true},
		{name: "invalid_role_legacy_harness", filter: Filter{Role: core.RoleLegacyHarness}, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.filter.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("Validate() = nil, want error for %+v", tc.filter)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() error = %v, want nil for %+v", err, tc.filter)
			}
			if tc.filter.Kind != "" && !tc.filter.Kind.Valid() {
				for _, k := range []core.Kind{core.KindConversation, core.KindJob, core.KindSubagent} {
					if !strings.Contains(err.Error(), string(k)) {
						t.Errorf("invalid kind error %q missing %q", err.Error(), k)
					}
				}
			}
			if tc.filter.Role != "" && !tc.filter.Role.Valid() {
				for _, r := range []core.Role{core.RoleUser, core.RoleAssistant, core.RoleToolCall, core.RoleToolResult, core.RoleSystem} {
					if !strings.Contains(err.Error(), string(r)) {
						t.Errorf("invalid role error %q missing %q", err.Error(), r)
					}
				}
				if tc.filter.Role != core.RoleLegacyHarness && strings.Contains(err.Error(), "harness") {
					t.Errorf("invalid role error %q unexpectedly mentions harness", err.Error())
				}
			}
		})
	}
}

func openTestIndex(t *testing.T, sessions []core.Session) *index.DB {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := index.Open(ctx, filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	held, err := lock.Take(ctx, dir, time.Second)
	if err != nil {
		t.Fatalf("take lock: %v", err)
	}
	defer func() { _ = held.Release() }()

	for _, s := range sessions {
		if err := db.WriteSession(ctx, held, s); err != nil {
			t.Fatalf("write session %s: %v", s.ID, err)
		}
	}
	return db
}

func TestWithRoom(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	tmp := testkit.TempDir(t)
	repoDir := filepath.Join(tmp, "repo")
	subDir := filepath.Join(repoDir, "sub")
	otherDir := filepath.Join(tmp, "empty-room")
	officePMO := filepath.Join(tmp, "office", "pmo")
	oldPMO := filepath.Join(tmp, "old", "pmo")
	atlasDir := filepath.Join(tmp, "work", "atlas")
	workerDrop := filepath.Join(tmp, "drop", "acme", "widget")
	for _, d := range []string{filepath.Join(repoDir, ".git"), subDir, otherDir, officePMO, oldPMO, atlasDir, workerDrop} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	mk := func(id, room, cwd string, worker bool) core.Session {
		src := "claude"
		if worker {
			src = "worker"
		}
		return core.Session{
			ID:      core.SessionID{Source: src, Native: id},
			Engine:  "claude",
			Room:    room,
			Cwd:     cwd,
			Cwds:    []string{cwd},
			Kind:    core.KindConversation,
			Worker:  worker,
			Started: base,
			Ended:   base.Add(time.Minute),
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("s1", officePMO, officePMO, false),
		mk("s2", oldPMO, oldPMO, false),
		mk("s3", atlasDir, atlasDir, false),
		mk("w1", "acme/widget", workerDrop, true),
	})

	// Empty dataDir or markers
	if _, err := (Filter{AllRooms: true}).WithRoom(ctx, db, "", subDir, nil, leaveout.Markers(nil)); err == nil {
		t.Fatal("expected error for empty dataDir with AllRooms")
	}
	if _, err := (Filter{Room: "atlas"}).WithRoom(ctx, db, "", subDir, nil, leaveout.Markers(nil)); err == nil {
		t.Fatal("expected error for empty dataDir with Room")
	}
	if _, err := (Filter{AllRooms: true}).WithRoom(ctx, db, dataDir, subDir, nil, nil); err == nil {
		t.Fatal("expected error for nil markers with AllRooms")
	}
	if _, err := (Filter{Room: "atlas"}).WithRoom(ctx, db, dataDir, subDir, nil, []string{}); err == nil {
		t.Fatal("expected error for empty markers with Room")
	}
	// AllRooms unchanged
	got, err := withSrc(Filter{AllRooms: true}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || !got.AllRooms || got.Room != "" {
		t.Fatalf("AllRooms: got %+v, err %v", got, err)
	}
	// Empty room + Workers => AllRooms
	got, err = withSrc(Filter{Workers: true}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || !got.AllRooms || got.Room != "" {
		t.Fatalf("Workers empty room: got %+v, err %v", got, err)
	}
	// Empty room without Workers => rooms.Resolve
	got, err = withSrc(Filter{}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != repoDir || got.AllRooms || got.RoomBelow {
		t.Fatalf("empty room resolve: got %+v, err %v, want %s", got, err, repoDir)
	}
	// Unique last-part match
	got, err = withSrc(Filter{Room: "atlas"}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != atlasDir || got.RoomBelow {
		t.Fatalf("atlas match: got %+v, err %v, want %s", got, err, atlasDir)
	}
	// Ambiguous match
	_, err = withSrc(Filter{Room: "pmo"}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	wantAmbig := `"pmo" is not the name of one folder; did you mean "` + officePMO + `", "` + oldPMO + `"`
	if err == nil || err.Error() != wantAmbig {
		t.Fatalf("pmo err = %v, want %q", err, wantAmbig)
	}
	// Worker room found only with Workers
	got, err = withSrc(Filter{Room: "acme/widget", Workers: true}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != "acme/widget" || got.RoomBelow {
		t.Fatalf("worker room with -W: got %+v, err %v", got, err)
	}
	_, err = withSrc(Filter{Room: "acme/widget"}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err == nil || err.Error() != `no folder called "acme/widget"` {
		t.Fatalf("worker room without -W: err = %v", err)
	}
	// Path cases: known path as-is, unknown path resolved, relative path
	got, err = withSrc(Filter{Room: officePMO}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != officePMO || !got.RoomBelow {
		t.Fatalf("known abs path: got %+v, err %v", got, err)
	}
	got, err = withSrc(Filter{Room: otherDir}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != otherDir || !got.RoomBelow {
		t.Fatalf("unknown abs path: got %+v, err %v", got, err)
	}
	got, err = withSrc(Filter{Room: "."}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != repoDir || !got.RoomBelow {
		t.Fatalf("dot path: got %+v, err %v, want %s", got, err, repoDir)
	}
	got, err = withSrc(Filter{Room: ".."}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != repoDir || !got.RoomBelow {
		t.Fatalf("dotdot path: got %+v, err %v, want %s", got, err, repoDir)
	}
	got, err = withSrc(Filter{Room: "../sub"}).WithRoom(ctx, db, dataDir, subDir, nil, leaveout.Markers(nil))
	if err != nil || got.Room != repoDir || !got.RoomBelow {
		t.Fatalf("relative path: got %+v, err %v, want %s", got, err, repoDir)
	}
	// A slash at the end (what Tab types) makes a name a path; without it "atlas" is a name.
	got, err = withSrc(Filter{Room: "atlas/"}).WithRoom(ctx, db, dataDir, filepath.Dir(atlasDir), nil, leaveout.Markers(nil))
	if err != nil || got.Room != atlasDir || !got.RoomBelow {
		t.Fatalf("name with slash: got %+v, err %v, want %s", got, err, atlasDir)
	}
	// Rule passed through rooms.Resolve
	markerRoot := filepath.Join(tmp, "rooms")
	ruleRoom := filepath.Join(markerRoot, "notes")
	if err := os.MkdirAll(ruleRoom, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ruleRoom, "ROOM.md"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = withSrc(Filter{}).WithRoom(ctx, db, dataDir, ruleRoom, []config.RoomRule{{Root: markerRoot, Marker: "ROOM.md"}}, leaveout.Markers(nil))
	if err != nil || got.Room != ruleRoom {
		t.Fatalf("room rule resolve: got %+v, err %v, want %s", got, err, ruleRoom)
	}
	// Plain folder without .git or matching rule covers all folders.
	plainDir := filepath.Join(tmp, "plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err = withSrc(Filter{}).WithRoom(ctx, db, dataDir, plainDir, []config.RoomRule{{Root: markerRoot, Marker: "ROOM.md"}}, leaveout.Markers(nil))
	if err != nil || !got.AllRooms || got.Room != "" {
		t.Fatalf("plain folder without --folder: got %+v, err %v, want AllRooms=true Room=\"\"", got, err)
	}
	// Explicit --folder . in a plain folder stays scoped to that folder and below.
	got, err = withSrc(Filter{Room: "."}).WithRoom(ctx, db, dataDir, plainDir, []config.RoomRule{{Root: markerRoot, Marker: "ROOM.md"}}, leaveout.Markers(nil))
	if err != nil || got.AllRooms || got.Room != plainDir || !got.RoomBelow {
		t.Fatalf("plain folder with --folder .: got %+v, err %v, want Room=%q RoomBelow=true AllRooms=false", got, err, plainDir)
	}
}

func TestWithRoomManySuggestionsAndQuoting(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	tmp := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var sessions []core.Session
	for _, rel := range []string{
		"r1/dup", "r2/dup", "r3/dup",
		"r4/dup", "r5/dup", "r6/dup",
		"r7/dup", "r8/dup",
		"esc\x1b1/proj", "esc\x1b2/proj",
	} {
		r := filepath.Join(tmp, rel)
		if err := os.MkdirAll(r, 0o700); err != nil {
			t.Fatalf("mkdir %q: %v", r, err)
		}
		id := strings.ReplaceAll(strings.ReplaceAll(rel, "/", "_"), "\x1b", "E")
		sessions = append(sessions, core.Session{
			ID:      core.SessionID{Source: "claude", Native: id},
			Engine:  "claude",
			Room:    r,
			Cwd:     r,
			Cwds:    []string{r},
			Kind:    core.KindConversation,
			Started: base,
			Ended:   base.Add(time.Minute),
		})
	}
	db := openTestIndex(t, sessions)

	_, err := withSrc(Filter{Room: "dup"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	if err == nil {
		t.Fatal("expected ambiguous error for dup")
	}
	want := `"dup" is not the name of one folder; did you mean "` +
		filepath.Join(tmp, "r1/dup") + `", "` +
		filepath.Join(tmp, "r2/dup") + `", "` +
		filepath.Join(tmp, "r3/dup") + `", "` +
		filepath.Join(tmp, "r4/dup") + `", "` +
		filepath.Join(tmp, "r5/dup") + `", and 3 more`
	if err.Error() != want {
		t.Fatalf("dup err = %q, want %q", err.Error(), want)
	}

	_, err = withSrc(Filter{Room: "proj"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	if err == nil {
		t.Fatal("expected ambiguous error for proj")
	}
	if bytes.Contains([]byte(err.Error()), []byte{0x1b}) {
		t.Fatalf("raw escape byte leaked in suggestion error: %q", err.Error())
	}
	if !strings.Contains(err.Error(), `\x1b`) {
		t.Fatalf("expected quoted escape in suggestion error: %q", err.Error())
	}

	_, err = withSrc(Filter{Room: "missing\x1broom"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	if err == nil {
		t.Fatal("expected no room error for missing escaped room name")
	}
	if bytes.Contains([]byte(err.Error()), []byte{0x1b}) {
		t.Fatalf("raw escape byte leaked in no-room error: %q", err.Error())
	}
	if !strings.Contains(err.Error(), `\x1b`) {
		t.Fatalf("expected quoted escape in no-room error: %q", err.Error())
	}
}

func TestWithRoomLeftOutPrivacy(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	badDataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDataDir, "left-out.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	secretDir := filepath.Join(tmp, "secret")
	secretRoom := filepath.Join(secretDir, "vault")
	secretDup := filepath.Join(secretDir, "pmo")
	allowedDup := filepath.Join(tmp, "office", "pmo")
	mixedRoom := filepath.Join(tmp, "work", "mixed")
	mixedOld := filepath.Join(tmp, "work", "mixed-old")
	mixedNew := filepath.Join(tmp, "work", "mixed-new")
	errOnlyRoom := filepath.Join(tmp, "restricted", "broken")
	for _, d := range []string{secretRoom, secretDup, allowedDup, mixedRoom, mixedOld, mixedNew, errOnlyRoom} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	for _, marked := range []string{secretDir, mixedNew} {
		if err := os.WriteFile(filepath.Join(marked, ".xs-leave-out"), nil, 0o600); err != nil {
			t.Fatalf("write .xs-leave-out in %s: %v", marked, err)
		}
	}

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	mk := func(id, room, cwd string, startOffset time.Duration, unplaced bool) core.Session {
		return core.Session{
			ID:       core.SessionID{Source: "claude", Native: id},
			Engine:   "claude",
			Room:     room,
			Cwd:      cwd,
			Cwds:     []string{cwd},
			Kind:     core.KindConversation,
			Started:  base.Add(startOffset),
			Ended:    base.Add(startOffset + time.Minute),
			Unplaced: unplaced,
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("s1", secretRoom, secretRoom, 0, false),
		mk("s2", secretDup, secretDup, 0, false),
		mk("s3", allowedDup, allowedDup, 0, false),
		mk("s4", mixedRoom, mixedOld, 0, false),
		mk("s5", mixedRoom, mixedNew, 10*time.Minute, false),
		mk("s6", errOnlyRoom, errOnlyRoom, 0, false),
	})

	// 1. Substring of left-out room: not in result or error.
	_, err := withSrc(Filter{Room: "vau"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	if err == nil {
		t.Fatal("expected error for vau")
	}
	if strings.Contains(err.Error(), secretRoom) || strings.Contains(err.Error(), "vault") {
		t.Fatalf("left-out room leaked in error: %q", err.Error())
	}
	if err.Error() != `no folder called "vau"` {
		t.Fatalf("err = %q, want plain no folder called", err.Error())
	}

	// 2. Shared last part with left-out room: allowed room chosen silently.
	got, err := withSrc(Filter{Room: "pmo"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("pmo error = %v", err)
	}
	if got.Room != allowedDup {
		t.Fatalf("pmo resolved to %q, want %q", got.Room, allowedDup)
	}

	// 3. Only match is left-out (both full bare name and substring): identical to nonexistent.
	_, errLeft := withSrc(Filter{Room: "secret/vault"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	_, errNone := withSrc(Filter{Room: "no-such-room"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	wantLeft := strings.ReplaceAll(errNone.Error(), "no-such-room", "secret/vault")
	if errLeft == nil || errLeft.Error() != wantLeft {
		t.Fatalf("left-out full name err = %v, want %q", errLeft, wantLeft)
	}

	// 4. Error from judge counts as left out.
	_, err = withSrc(Filter{Room: "broken"}).WithRoom(ctx, db, badDataDir, tmp, nil, leaveout.Markers(nil))
	if err == nil || err.Error() != `no folder called "broken"` || strings.Contains(err.Error(), errOnlyRoom) {
		t.Fatalf("errOnlyRoom err = %v", err)
	}
	errJudge, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("newJudge: %v", err)
	}
	errJudge.judgeFn = func(context.Context, string, []string, source.Placement, []string) (bool, error) {
		return false, errors.New("judge failed")
	}
	if ok, err := roomPasses(ctx, db, errOnlyRoom, `source = ?`, []any{"claude"}, errJudge); err != nil || ok {
		t.Fatalf("roomPasses with failing judge = (%v, %v), want (false, nil)", ok, err)
	}

	// 5. Room with one newer left-out and one older allowed session is still offered, newest checked first.
	got, err = withSrc(Filter{Room: "mixed"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	if err != nil || got.Room != mixedRoom {
		t.Fatalf("mixed room: got %+v, err %v", got, err)
	}
	orderJudge, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("newJudge: %v", err)
	}
	var checkedCwds []string
	origJudgeFn := orderJudge.judgeFn
	orderJudge.judgeFn = func(ctx context.Context, dir string, cwds []string, placement source.Placement, markers []string) (bool, error) {
		checkedCwds = append(checkedCwds, strings.Join(cwds, ","))
		return origJudgeFn(ctx, dir, cwds, placement, markers)
	}
	if ok, err := roomPasses(ctx, db, mixedRoom, `source = ?`, []any{"claude"}, orderJudge); err != nil || !ok {
		t.Fatalf("roomPasses mixed = (%v, %v), want (true, nil)", ok, err)
	}
	wantOrder := []string{mixedNew, mixedOld}
	if !slices.Equal(checkedCwds, wantOrder) {
		t.Fatalf("checked cwds order = %v, want %v", checkedCwds, wantOrder)
	}

	// 6. Stop checking older sessions after the first allowed session.
	stopJudge, err := newJudge(ctx, db, dataDir, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("newJudge: %v", err)
	}
	calls := 0
	stopJudge.judgeFn = func(context.Context, string, []string, source.Placement, []string) (bool, error) {
		calls++
		return false, nil
	}
	if ok, err := roomPasses(ctx, db, mixedRoom, `source = ?`, []any{"claude"}, stopJudge); err != nil || !ok {
		t.Fatalf("roomPasses stopJudge = (%v, %v), want (true, nil)", ok, err)
	}
	if calls != 1 {
		t.Fatalf("stopJudge calls = %d, want 1", calls)
	}

	// 7. Path bypasses leave-out check.
	got, err = withSrc(Filter{Room: secretRoom}).WithRoom(ctx, db, badDataDir, tmp, nil, leaveout.Markers(nil))
	if err != nil || got.Room != secretRoom {
		t.Fatalf("path left-out: got %+v, err %v", got, err)
	}
}

func TestWithRoomRelativeLeftOut(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()

	alpha := filepath.Join(base, "alpha")
	alpine := filepath.Join(base, "alpine")
	beta := filepath.Join(base, "beta")
	betel := filepath.Join(base, "betel")
	marked := filepath.Join(base, "marked")
	for _, d := range []string{alpha, alpine, beta, betel, marked} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(marked, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatalf("write .xs-leave-out: %v", err)
	}

	openWith := func(sessions []core.Session) (*index.DB, string) {
		t.Helper()
		dir := t.TempDir()
		db, err := index.Open(ctx, filepath.Join(dir, "index.db"))
		if err != nil {
			t.Fatalf("open index: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		held, err := lock.Take(ctx, dir, time.Second)
		if err != nil {
			t.Fatalf("take lock: %v", err)
		}
		defer func() { _ = held.Release() }()
		for _, s := range sessions {
			if err := db.WriteSession(ctx, held, s); err != nil {
				t.Fatalf("WriteSession %s: %v", s.ID, err)
			}
		}
		return db, dir
	}

	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	sess := func(native, parent, room, cwd string, kind core.Kind) core.Session {
		return core.Session{
			ID:      core.SessionID{Source: "claude", Native: native},
			Engine:  "claude",
			Parent:  parent,
			Room:    room,
			Cwd:     cwd,
			Cwds:    []string{cwd},
			Kind:    kind,
			Started: t0,
			Ended:   t0.Add(time.Minute),
		}
	}

	private := []core.Session{
		// alpha: conversation whose subagent was in marked.
		sess("a1", "", alpha, alpha, core.KindConversation),
		sess("a1.sub", "claude:a1", marked, marked, core.KindSubagent),
		// beta: subagent whose parent was in marked.
		sess("b1", "", marked, marked, core.KindConversation),
		sess("b1.sub", "claude:b1", beta, beta, core.KindSubagent),
	}
	neighbors := []core.Session{
		sess("n1", "", alpine, alpine, core.KindConversation),
		sess("n2", "", betel, betel, core.KindConversation),
	}

	queries := []string{"alpha", "alp", "alhpa", "beta", "bet", "btea"}

	// Compare against both an empty index and an index with clean neighbor rooms.
	baselines := []struct {
		name string
		base []core.Session
	}{
		{name: "empty", base: nil},
		{name: "neighbors", base: neighbors},
	}
	for _, bl := range baselines {
		t.Run(bl.name, func(t *testing.T) {
			withPriv, withDir := openWith(append(slices.Clone(bl.base), private...))
			withoutPriv, _ := openWith(bl.base)
			for _, q := range queries {
				_, errWith := withSrc(Filter{Room: q}).WithRoom(ctx, withPriv, dataDir, base, nil, leaveout.Markers(nil))
				_, errWithout := withSrc(Filter{Room: q}).WithRoom(ctx, withoutPriv, dataDir, base, nil, leaveout.Markers(nil))
				if errWith == nil || errWithout == nil {
					t.Fatalf("query %q: got errs (%v, %v), want both non-nil", q, errWith, errWithout)
				}
				if errWith.Error() != errWithout.Error() {
					t.Errorf("query %q: with=%q, without=%q", q, errWith.Error(), errWithout.Error())
				}
			}

			// Adding one clean session to alpha and one to beta makes both rooms found.
			held, err := lock.Take(ctx, withDir, time.Second)
			if err != nil {
				t.Fatalf("take lock: %v", err)
			}
			for _, s := range []core.Session{
				sess("a-clean", "", alpha, alpha, core.KindConversation),
				sess("b-clean", "", beta, beta, core.KindConversation),
			} {
				if err := withPriv.WriteSession(ctx, held, s); err != nil {
					_ = held.Release()
					t.Fatalf("WriteSession %s: %v", s.ID, err)
				}
			}
			_ = held.Release()

			for _, tc := range []struct {
				query string
				want  string
			}{
				{query: "alpha", want: alpha},
				{query: "beta", want: beta},
			} {
				got, err := withSrc(Filter{Room: tc.query}).WithRoom(ctx, withPriv, dataDir, base, nil, leaveout.Markers(nil))
				if err != nil {
					t.Errorf("WithRoom(%q) after adding clean session: %v", tc.query, err)
					continue
				}
				if got.Room != tc.want {
					t.Errorf("WithRoom(%q) = %q, want %q", tc.query, got.Room, tc.want)
				}
			}
		})
	}
}

func querySessionIDs(t *testing.T, db *index.DB, f Filter) []string {
	t.Helper()
	where, args, err := sessionWhere(context.Background(), db, withSrc(f))
	if err != nil {
		t.Fatalf("sessionWhere(%+v) error = %v", f, err)
	}
	rows, err := db.SQL().QueryContext(context.Background(),
		`SELECT s.id FROM sessions s WHERE `+where+` ORDER BY s.id`, args...)
	if err != nil {
		t.Fatalf("query sessions (%s): %v", where, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func queryTurnKeys(t *testing.T, db *index.DB, f Filter) []string {
	t.Helper()
	where, args, err := turnWhere(context.Background(), db, withSrc(f))
	if err != nil {
		t.Fatalf("turnWhere(%+v) error = %v", f, err)
	}
	rows, err := db.SQL().QueryContext(context.Background(),
		`SELECT t.session_id || ':' || t.seq FROM turns t JOIN sessions s ON s.id = t.session_id WHERE `+where+` ORDER BY t.session_id, t.seq`, args...)
	if err != nil {
		t.Fatalf("query turns (%s): %v", where, err)
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestSessionAndTurnWhere(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(1 * time.Hour)
	t2 := t0.Add(2 * time.Hour)
	t3 := t0.Add(3 * time.Hour)
	t4 := t0.Add(4 * time.Hour)

	db := openTestIndex(t, []core.Session{
		{
			ID:      core.SessionID{Source: "claude", Native: "s1"},
			Engine:  "Claude",
			Room:    "/r/a",
			Kind:    core.KindConversation,
			Started: t0,
			Ended:   t2, // overlaps [t1, t3)
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Model: "claude-opus-5-20260101", Text: "early"},
				{Seq: 2, Time: t2, Role: core.RoleAssistant, Model: "claude-opus-5-6", Text: "late"},
			},
		},
		{
			ID:      core.SessionID{Source: "codex", Native: "s2"},
			Engine:  "codex",
			Room:    "/r/b",
			Kind:    core.KindConversation,
			Started: t3,
			Ended:   t4,
			Turns: []core.Turn{
				{Seq: 1, Time: t3, Role: core.RoleAssistant, Model: "gpt-example-1", Text: "other room"},
			},
		},
		{
			ID:     core.SessionID{Source: "claude", Native: "s3"},
			Engine: "claude",
			Room:   "/r/a",
			Kind:   core.KindConversation,
			// no session times
			Turns: []core.Turn{
				{Seq: 1, Role: core.RoleAssistant, Model: "claude-opus-5-20260101", Text: "untimed"},
			},
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "s4"},
			Engine:  "claude",
			Room:    "/r/c",
			Kind:    core.KindConversation,
			Started: t2, // Ended empty: falls back to Started for Since
		},
		{
			ID:      core.SessionID{Source: "worker", Native: "w1"},
			Engine:  "claude",
			Room:    "acme/widget",
			Kind:    core.KindJob,
			Worker:  true,
			Started: t1,
			Ended:   t2,
			Turns: []core.Turn{
				{Seq: 1, Time: t1, Role: core.RoleAssistant, Model: "claude-opus-5-20260101", Text: "worker"},
			},
		},
	})

	// Neither Room nor AllRooms is an error.
	if _, _, err := sessionWhere(context.Background(), db, withSrc(Filter{})); err == nil {
		t.Fatal("sessionWhere accepted empty room filter")
	}
	if _, _, err := turnWhere(context.Background(), db, withSrc(Filter{})); err == nil {
		t.Fatal("turnWhere accepted empty room filter")
	}

	assertEq := func(name string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}

	// Each filter alone + workers isolation
	assertEq("all_person_sessions", querySessionIDs(t, db, Filter{AllRooms: true}), []string{"claude:s1", "claude:s3", "claude:s4", "codex:s2"})
	assertEq("all_worker_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Workers: true}), []string{"worker:w1"})
	assertEq("room_a_sessions", querySessionIDs(t, db, Filter{Room: "/r/a"}), []string{"claude:s1", "claude:s3"})
	assertEq("engine_ci_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Engine: "CLAUDE"}), []string{"claude:s1", "claude:s3", "claude:s4"})
	assertEq("model_opus5_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Model: "opus-5"}), []string{"claude:s1", "claude:s3"})
	assertEq("model_nomatch_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Model: "nonexistent"}), nil)
	assertEq("since_t1_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Since: t1}), []string{"claude:s1", "claude:s4", "codex:s2"})
	assertEq("since_t3_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Since: t3}), []string{"codex:s2"})
	assertEq("until_t3_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Until: t3}), []string{"claude:s1", "claude:s4"})
	assertEq("until_t2_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Until: t2}), []string{"claude:s1"})
	assertEq("combined_sessions", querySessionIDs(t, db, Filter{Room: "/r/a", Engine: "claude", Model: "opus 5", Since: t1, Until: t3}), []string{"claude:s1"})

	assertEq("all_person_turns", queryTurnKeys(t, db, Filter{AllRooms: true}), []string{"claude:s1:1", "claude:s1:2", "claude:s3:1", "codex:s2:1"})
	assertEq("all_worker_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Workers: true}), []string{"worker:w1:1"})
	assertEq("room_a_turns", queryTurnKeys(t, db, Filter{Room: "/r/a"}), []string{"claude:s1:1", "claude:s1:2", "claude:s3:1"})
	assertEq("engine_ci_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Engine: "CODEX"}), []string{"codex:s2:1"})
	assertEq("model_opus5_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Model: "opus 5"}), []string{"claude:s1:1", "claude:s3:1"})
	assertEq("model_nomatch_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Model: "nonexistent"}), nil)
	assertEq("since_t1_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Since: t1}), []string{"claude:s1:2", "codex:s2:1"})
	assertEq("until_t2_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Until: t2}), []string{"claude:s1:1"})
	assertEq("combined_turns", queryTurnKeys(t, db, Filter{Room: "/r/a", Engine: "claude", Model: "opus 5.6", Since: t1, Until: t3}), []string{"claude:s1:2"})

	// SQL injection attempt via room, engine, model finds nothing and gives no error.
	inj := `' OR 1=1 --`
	assertEq("injection_sessions", querySessionIDs(t, db, Filter{Room: inj, Engine: inj, Model: inj}), nil)
	assertEq("injection_turns", queryTurnKeys(t, db, Filter{Room: inj, Engine: inj, Model: inj}), nil)
}

func TestSessionAndTurnWhereKindRoleToolSession(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	db := openTestIndex(t, []core.Session{
		{
			ID:      core.SessionID{Source: "claude", Native: "conv-1"},
			Engine:  "claude",
			Room:    "/r/a",
			Kind:    core.KindConversation,
			Started: t0,
			Ended:   t0.Add(time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "ask"},
				{Seq: 2, Time: t0.Add(time.Second), Role: core.RoleAssistant, Text: "reply"},
				{Seq: 3, Time: t0.Add(2 * time.Second), Role: core.RoleToolCall, Tool: "Bash", Text: "run ls"},
				{Seq: 4, Time: t0.Add(3 * time.Second), Role: core.RoleToolResult, Tool: "Bash", Text: "files"},
				{Seq: 5, Time: t0.Add(4 * time.Second), Role: core.RoleSystem, Text: "note"},
			},
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "job-1"},
			Engine:  "claude",
			Room:    "/r/a",
			Kind:    core.KindJob,
			Started: t0,
			Ended:   t0.Add(time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleToolCall, Tool: "Read", Text: "open file"},
			},
		},
		{
			ID:      core.SessionID{Source: "codex", Native: "sub-1"},
			Engine:  "codex",
			Room:    "/r/a",
			Kind:    core.KindSubagent,
			Started: t0,
			Ended:   t0.Add(time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "sub ask"},
			},
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "s%1"},
			Engine:  "claude",
			Room:    "/r/a",
			Kind:    core.KindConversation,
			Started: t0,
			Ended:   t0.Add(time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "percent"},
			},
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "s_1"},
			Engine:  "claude",
			Room:    "/r/a",
			Kind:    core.KindConversation,
			Started: t0,
			Ended:   t0.Add(time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "underscore"},
			},
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "sx1"},
			Engine:  "claude",
			Room:    "/r/a",
			Kind:    core.KindConversation,
			Started: t0,
			Ended:   t0.Add(time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "plain"},
			},
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "old-sys"},
			Engine:  "claude",
			Room:    "/r/a",
			Kind:    core.KindConversation,
			Started: t0,
			Ended:   t0.Add(time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleSystem, Text: "old stored role"},
			},
		},
	})
	if _, err := db.SQL().Exec(`UPDATE turns SET role = 'harness' WHERE session_id = 'claude:old-sys' AND seq = 1`); err != nil {
		t.Fatalf("set legacy role in db: %v", err)
	}

	// Role and Tool belong to turns; sessionWhere and Recent must reject them.
	for _, f := range []Filter{
		{AllRooms: true, Role: core.RoleUser},
		{AllRooms: true, Tool: "Bash"},
	} {
		if _, _, err := sessionWhere(ctx, db, withSrc(f)); err == nil {
			t.Errorf("sessionWhere(%+v) = nil error, want error", f)
		}
		if _, err := Recent(ctx, db, dataDir, withSrc(f), 10, leaveout.Markers(nil)); err == nil {
			t.Errorf("Recent(%+v) = nil error, want error", f)
		}
	}

	assertEq := func(name string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}

	// sessionWhere with Kind and Session.
	assertEq("kind_conversation_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Kind: core.KindConversation}),
		[]string{"claude:conv-1", "claude:old-sys", "claude:s%1", "claude:s_1", "claude:sx1"})
	assertEq("kind_job_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Kind: core.KindJob}),
		[]string{"claude:job-1"})
	assertEq("kind_subagent_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Kind: core.KindSubagent}),
		[]string{"codex:sub-1"})
	assertEq("session_full_id", querySessionIDs(t, db, Filter{AllRooms: true, Session: "codex:sub-1"}),
		[]string{"codex:sub-1"})
	assertEq("session_full_prefix", querySessionIDs(t, db, Filter{AllRooms: true, Session: "codex:sub"}),
		[]string{"codex:sub-1"})
	assertEq("session_native_prefix", querySessionIDs(t, db, Filter{AllRooms: true, Session: "job-"}),
		[]string{"claude:job-1"})
	assertEq("session_percent_literal", querySessionIDs(t, db, Filter{AllRooms: true, Session: "s%"}),
		[]string{"claude:s%1"})
	assertEq("session_underscore_literal", querySessionIDs(t, db, Filter{AllRooms: true, Session: "s_"}),
		[]string{"claude:s_1"})

	// turnWhere with Kind, Role, Tool (case-insensitive whole name), and Session.
	assertEq("kind_job_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Kind: core.KindJob}),
		[]string{"claude:job-1:1"})
	assertEq("kind_subagent_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Kind: core.KindSubagent}),
		[]string{"codex:sub-1:1"})
	assertEq("role_tool_call_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Role: core.RoleToolCall}),
		[]string{"claude:conv-1:3", "claude:job-1:1"})
	assertEq("role_tool_result_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Role: core.RoleToolResult}),
		[]string{"claude:conv-1:4"})
	assertEq("role_system_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Role: core.RoleSystem}),
		[]string{"claude:conv-1:5", "claude:old-sys:1"})
	assertEq("tool_lower", queryTurnKeys(t, db, Filter{AllRooms: true, Tool: "bash"}),
		[]string{"claude:conv-1:3", "claude:conv-1:4"})
	assertEq("tool_upper", queryTurnKeys(t, db, Filter{AllRooms: true, Tool: "BASH"}),
		[]string{"claude:conv-1:3", "claude:conv-1:4"})
	assertEq("tool_prefix_no_match", queryTurnKeys(t, db, Filter{AllRooms: true, Tool: "bas"}), nil)
	assertEq("session_turn_full_id", queryTurnKeys(t, db, Filter{AllRooms: true, Session: "codex:sub-1"}),
		[]string{"codex:sub-1:1"})
	assertEq("session_turn_full_prefix", queryTurnKeys(t, db, Filter{AllRooms: true, Session: "claude:job"}),
		[]string{"claude:job-1:1"})
	assertEq("session_turn_native_prefix", queryTurnKeys(t, db, Filter{AllRooms: true, Session: "sub-"}),
		[]string{"codex:sub-1:1"})
	assertEq("session_turn_percent_literal", queryTurnKeys(t, db, Filter{AllRooms: true, Session: "s%"}),
		[]string{"claude:s%1:1"})
	assertEq("session_turn_underscore_literal", queryTurnKeys(t, db, Filter{AllRooms: true, Session: "s_"}),
		[]string{"claude:s_1:1"})
	assertEq("combined_all_four", queryTurnKeys(t, db, Filter{
		AllRooms: true,
		Kind:     core.KindConversation,
		Role:     core.RoleToolResult,
		Tool:     "bash",
		Session:  "conv-",
	}), []string{"claude:conv-1:4"})

	// SQL injection attempts via Tool and Session find nothing and return no error.
	inj := `' OR 1=1 --`
	assertEq("injection_tool_session_sessions", querySessionIDs(t, db, Filter{AllRooms: true, Session: inj}), nil)
	assertEq("injection_tool_session_turns", queryTurnKeys(t, db, Filter{AllRooms: true, Tool: inj, Session: inj}), nil)
}

func TestWithRoomExtraMarkerPrivacy(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	tmp := t.TempDir()
	secretRoom := filepath.Join(tmp, "cobalt")
	if err := os.MkdirAll(secretRoom, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretRoom, ".private"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	db := openTestIndex(t, []core.Session{{
		ID:      core.SessionID{Source: "claude", Native: "s1"},
		Engine:  "claude",
		Room:    secretRoom,
		Cwd:     secretRoom,
		Cwds:    []string{secretRoom},
		Kind:    core.KindConversation,
		Started: t0,
		Ended:   t0.Add(time.Minute),
	}})

	// With .private in markers, partial name must not suggest cobalt.
	_, err := withSrc(Filter{Room: "coba"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers([]string{".private"}))
	if err == nil || err.Error() != `no folder called "coba"` {
		t.Fatalf("WithRoom(coba, [.private]) err = %v, want plain no folder called", err)
	}
	// With default markers only, cobalt is still suggested.
	_, err = withSrc(Filter{Room: "coba"}).WithRoom(ctx, db, dataDir, tmp, nil, leaveout.Markers(nil))
	if err == nil || !strings.Contains(err.Error(), secretRoom) {
		t.Fatalf("WithRoom(coba, default) err = %v, want suggestion containing %q", err, secretRoom)
	}
}
