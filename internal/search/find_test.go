package search

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/leaveout"
	"xs/internal/query"
)

func findMkDir(t *testing.T, base, name string, noscan bool) string {
	t.Helper()
	p := filepath.Join(base, name)
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if noscan {
		if err := os.WriteFile(filepath.Join(p, ".xs-leave-out"), nil, 0o600); err != nil {
			t.Fatalf("write .xs-leave-out in %s: %v", p, err)
		}
	}
	return p
}

func findHitKeys(hits []core.Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Session.ID.String() + ":" + string(rune('0'+h.Seq))
	}
	return out
}

func TestFindValidation(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db := openTestIndex(t, nil)

	if _, err := Find(ctx, db, dataDir, "hello", withSrc(Filter{AllRooms: true}), 0, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for limit < 1")
	}
	if _, err := Find(ctx, nil, dataDir, "hello", withSrc(Filter{AllRooms: true}), 5, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for nil db")
	}
	if _, err := Find(ctx, db, "", "hello", withSrc(Filter{AllRooms: true}), 5, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for empty dataDir")
	}
	for _, bad := range []string{"   ", "...", "---"} {
		if _, err := Find(ctx, db, dataDir, bad, withSrc(Filter{AllRooms: true}), 5, leaveout.Markers(nil)); !errors.Is(err, query.ErrNoWords) {
			t.Errorf("Find(%q) err = %v, want ErrNoWords", bad, err)
		}
	}
	emptyNoWords, err := Find(ctx, db, dataDir, "", withSrc(Filter{AllRooms: true}), 5, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(empty words, empty index) error = %v", err)
	}
	if emptyNoWords.Notice != core.Notice || emptyNoWords.Hits == nil || emptyNoWords.Total != 0 || emptyNoWords.Elsewhere != 0 || emptyNoWords.Hidden == nil {
		t.Fatalf("empty no-words result invalid: %+v", emptyNoWords)
	}
	if _, err := Find(ctx, db, dataDir, "hello", withSrc(Filter{}), 5, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for empty filter")
	}

	empty, err := Find(ctx, db, dataDir, "absentword", withSrc(Filter{AllRooms: true}), 5, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(empty) error = %v", err)
	}
	if empty.Notice != core.Notice || empty.Hits == nil || empty.Total != 0 || empty.Elsewhere != 0 || empty.Hidden == nil {
		t.Fatalf("empty result invalid: %+v", empty)
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty: %v", err)
	}
	for _, want := range []string{`"hits":[]`, `"total":0`, `"elsewhere":0`, `"hidden":[]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("empty JSON %s missing %s", raw, want)
		}
	}
}

func TestFindOrderLimitSnippetAndSyntax(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	room := findMkDir(t, base, "alpha", false)
	marked := findMkDir(t, base, "marked", true)
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	longWords := strings.Repeat("filler ", 30) + "needleword " + strings.Repeat("trailing ", 30)
	mkSess := func(native, cwd string, turns []core.Turn) core.Session {
		return core.Session{
			ID:       core.SessionID{Source: "claude", Native: native},
			Engine:   "claude",
			Room:     room,
			Cwd:      cwd,
			Cwds:     []string{cwd},
			Kind:     core.KindConversation,
			Finished: true,
			Started:  t0,
			Ended:    t0.Add(time.Hour),
			Turns:    turns,
		}
	}

	db := openTestIndex(t, []core.Session{
		mkSess("s-a", room, []core.Turn{
			{Seq: 1, Time: t0.Add(3 * time.Hour), Role: core.RoleUser, Text: "needleword newest"},
			{Seq: 2, Time: t0.Add(2 * time.Hour), Role: core.RoleAssistant, Text: "needleword tie a low"},
			{Seq: 5, Time: t0.Add(2 * time.Hour), Role: core.RoleAssistant, Text: "needleword tie a high"},
			{Seq: 3, Role: core.RoleUser, Text: "needleword untimed"},
		}),
		mkSess("s-b", room, []core.Turn{
			{Seq: 4, Time: t0.Add(2 * time.Hour), Role: core.RoleUser, Text: "needleword tie b"},
			{Seq: 6, Time: t0.Add(1 * time.Hour), Role: core.RoleAssistant, Text: longWords},
		}),
		mkSess("s-hidden", marked, []core.Turn{
			{Seq: 1, Time: t0.Add(2*time.Hour + 30*time.Minute), Role: core.RoleUser, Text: "needleword hidden middle"},
			{Seq: 2, Time: t0.Add(4 * time.Hour), Role: core.RoleUser, Text: "needleword hidden top"},
		}),
		mkSess("s-syntax", room, []core.Turn{
			{Seq: 1, Time: t0, Role: core.RoleUser, Text: "run install.sh for cto#297 what-if"},
			{Seq: 2, Time: t0, Role: core.RoleUser, Text: "this has an exact phrase inside"},
			{Seq: 3, Time: t0, Role: core.RoleUser, Text: "zebraword only"},
			{Seq: 4, Time: t0, Role: core.RoleUser, Text: "prefixedtoken here"},
		}),
	})

	// Order: newest first, tie by session id ASC then seq DESC, untimed last; left-out excluded.
	res, err := Find(ctx, db, dataDir, "needleword", withSrc(Filter{Room: room}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find() error = %v", err)
	}
	want := []string{
		"claude:s-a:1",
		"claude:s-a:5",
		"claude:s-a:2",
		"claude:s-b:4",
		"claude:s-b:6",
		"claude:s-a:3",
	}
	if got := findHitKeys(res.Hits); !slices.Equal(got, want) {
		t.Fatalf("order got %v, want %v", got, want)
	}
	if res.Total != 6 || res.Notice != core.Notice {
		t.Fatalf("Total=%d Notice=%q, want 6 and core.Notice", res.Total, res.Notice)
	}

	// Short turn has no ellipsis; long turn snippet contains target, '…', and ~24 words without markers.
	if strings.Contains(res.Hits[0].Snippet, "…") {
		t.Errorf("short turn snippet unexpectedly truncated: %q", res.Hits[0].Snippet)
	}
	longSnip := res.Hits[4].Snippet
	if !strings.Contains(longSnip, "needleword") || !strings.Contains(longSnip, "…") {
		t.Errorf("long snippet missing word or ellipsis: %q", longSnip)
	}
	if len(longSnip) >= len(longWords) {
		t.Errorf("long snippet was not shortened: len=%d full=%d", len(longSnip), len(longWords))
	}
	if wc := len(strings.Fields(longSnip)); wc > 30 {
		t.Errorf("long snippet too long (%d words): %q", wc, longSnip)
	}

	// Limit with left-out hits interspersed between allowed hits.
	lim, err := Find(ctx, db, dataDir, "needleword", withSrc(Filter{Room: room}), 3, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(limit=3) error = %v", err)
	}
	if got := findHitKeys(lim.Hits); !slices.Equal(got, want[:3]) {
		t.Fatalf("limit=3 got %v, want %v", got, want[:3])
	}
	if lim.Total != 6 {
		t.Fatalf("limit=3 Total = %d, want 6", lim.Total)
	}

	// Query syntax cases.
	for _, tc := range []struct {
		words string
		want  []string
	}{
		{"install.sh", []string{"claude:s-syntax:1"}},
		{"cto#297", []string{"claude:s-syntax:1"}},
		{"what-if", []string{"claude:s-syntax:1"}},
		{`"exact phrase"`, []string{"claude:s-syntax:2"}},
		{"zebraword OR prefixedtoken", []string{"claude:s-syntax:4", "claude:s-syntax:3"}},
		{"prefix*", []string{"claude:s-syntax:4"}},
	} {
		r, err := Find(ctx, db, dataDir, tc.words, withSrc(Filter{Room: room}), 10, leaveout.Markers(nil))
		if err != nil {
			t.Fatalf("Find(%q) error = %v", tc.words, err)
		}
		if got := findHitKeys(r.Hits); !slices.Equal(got, tc.want) {
			t.Errorf("Find(%q) got %v, want %v", tc.words, got, tc.want)
		}
	}
}

func TestFindFiltersAndWorkers(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	roomA := findMkDir(t, base, "alpha", false)
	roomB := findMkDir(t, base, "beta", false)
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	db := openTestIndex(t, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a1"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Model: "claude-opus-5-20260101", Text: "sharedkey early"},
				{Seq: 2, Time: t0.Add(2 * time.Hour), Role: core.RoleAssistant, Model: "claude-opus-5-6", Text: "sharedkey late"},
			},
		},
		{
			ID: core.SessionID{Source: "codex", Native: "b1"}, Engine: "codex",
			Room: roomB, Cwd: roomB, Cwds: []string{roomB}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(3 * time.Hour), Role: core.RoleAssistant, Model: "gpt-example-1", Text: "sharedkey codex"},
			},
		},
		{
			ID: core.SessionID{Source: "worker", Native: "w1"}, Engine: "claude",
			Room: "acme/job", Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindJob, Worker: true,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(4 * time.Hour), Role: core.RoleAssistant, Model: "claude-opus-5-6", Text: "sharedkey worker"},
			},
		},
	})

	cases := []struct {
		name string
		f    Filter
		want []string
	}{
		{"room", Filter{Room: roomA}, []string{"claude:a1:2", "claude:a1:1"}},
		{"all", Filter{AllRooms: true}, []string{"codex:b1:1", "claude:a1:2", "claude:a1:1"}},
		{"engine", Filter{AllRooms: true, Engine: "CODEX"}, []string{"codex:b1:1"}},
		{"model", Filter{AllRooms: true, Model: "opus 5.6"}, []string{"claude:a1:2"}},
		{"since", Filter{AllRooms: true, Since: t0.Add(2 * time.Hour)}, []string{"codex:b1:1", "claude:a1:2"}},
		{"until", Filter{AllRooms: true, Until: t0.Add(2 * time.Hour)}, []string{"claude:a1:1"}},
		{"combined", Filter{Room: roomA, Engine: "claude", Model: "opus 5.6"}, []string{"claude:a1:2"}},
		{"workers", Filter{AllRooms: true, Workers: true}, []string{"worker:w1:1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Find(ctx, db, dataDir, "sharedkey", withSrc(tc.f), 10, leaveout.Markers(nil))
			if err != nil {
				t.Fatalf("Find(%s) error = %v", tc.name, err)
			}
			if got := findHitKeys(res.Hits); !slices.Equal(got, tc.want) {
				t.Fatalf("Find(%s) got %v, want %v", tc.name, got, tc.want)
			}
			if tc.f.Workers {
				for _, h := range res.Hits {
					if !h.Untrusted || !h.Session.Untrusted || !h.Session.Worker {
						t.Errorf("worker hit not marked untrusted: %+v", h)
					}
				}
			}
		})
	}
}

func TestFindElsewhere(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	roomA := findMkDir(t, base, "alpha", false)
	roomB := findMkDir(t, base, "beta", false)
	roomC := findMkDir(t, base, "gamma", false)
	secret := findMkDir(t, base, "secret", true)
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	mk := func(src, native, eng, room, cwd string, worker bool, texts ...string) core.Session {
		turns := make([]core.Turn, len(texts))
		for i, txt := range texts {
			turns[i] = core.Turn{Seq: i + 1, Time: t0.Add(time.Duration(i) * time.Minute), Role: core.RoleUser, Text: txt}
		}
		return core.Session{
			ID: core.SessionID{Source: src, Native: native}, Engine: eng,
			Room: room, Cwd: cwd, Cwds: []string{cwd}, Kind: core.KindConversation,
			Worker: worker, Turns: turns,
		}
	}

	db := openTestIndex(t, []core.Session{
		mk("claude", "a1", "claude", roomA, roomA, false, "beacon in a"),
		mk("claude", "b1", "claude", roomB, roomB, false, "beacon b1", "beacon b2"),
		mk("codex", "c1", "codex", roomC, roomC, false, "beacon c1"),
		mk("worker", "w1", "claude", roomB, roomB, true, "beacon worker"),
		mk("claude", "sec1", "claude", secret, secret, false, "beacon secret"),
	})

	// Three rooms, worker and left-out excluded from Elsewhere.
	res, err := Find(ctx, db, dataDir, "beacon", withSrc(Filter{Room: roomA}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(roomA) error = %v", err)
	}
	if res.Total != 1 || res.Elsewhere != 3 {
		t.Errorf("got Total=%d Elsewhere=%d, want 1 and 3", res.Total, res.Elsewhere)
	}

	// Second filter removes codex hit in room C from Elsewhere.
	res, err = Find(ctx, db, dataDir, "beacon", withSrc(Filter{Room: roomA, Engine: "claude"}), 10, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(roomA, engine) error = %v", err)
	}
	if res.Total != 1 || res.Elsewhere != 2 {
		t.Errorf("engine filter got Total=%d Elsewhere=%d, want 1 and 2", res.Total, res.Elsewhere)
	}

	// Elsewhere is 0 with AllRooms and with Workers.
	for _, f := range []Filter{
		{AllRooms: true},
		{Room: roomA, Workers: true},
		{AllRooms: true, Workers: true},
	} {
		r, err := Find(ctx, db, dataDir, "beacon", withSrc(f), 10, leaveout.Markers(nil))
		if err != nil {
			t.Fatalf("Find(%+v) error = %v", f, err)
		}
		if r.Elsewhere != 0 {
			t.Errorf("Find(%+v) Elsewhere = %d, want 0", f, r.Elsewhere)
		}
	}
}

func TestFindSubagentLeftOut(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	clean := findMkDir(t, base, "clean", false)
	other := findMkDir(t, base, "other", false)
	marked := findMkDir(t, base, "marked", true)
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	db := openTestIndex(t, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "parent"}, Engine: "claude",
			Room: clean, Cwd: clean, Cwds: []string{clean}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "submarker parent"}},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "child"}, Engine: "claude",
			Room: marked, Cwd: marked, Cwds: []string{marked}, Parent: "claude:parent", Kind: core.KindSubagent,
			Turns: []core.Turn{{Seq: 1, Time: t0.Add(time.Minute), Role: core.RoleUser, Text: "submarker child"}},
		},
	})

	for _, f := range []Filter{{Room: clean}, {AllRooms: true}, {Room: other}} {
		res, err := Find(ctx, db, dataDir, "submarker", withSrc(f), 10, leaveout.Markers(nil))
		if err != nil {
			t.Fatalf("Find(%+v) error = %v", f, err)
		}
		if len(res.Hits) != 0 || res.Total != 0 || res.Elsewhere != 0 {
			t.Errorf("Find(%+v) leaked subagent group: %+v", f, res)
		}
	}
}

func TestFindKindRoleToolSession(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	roomA := findMkDir(t, base, "alpha", false)
	roomB := findMkDir(t, base, "beta", false)
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	db := openTestIndex(t, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "conv-1"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(1 * time.Minute), Role: core.RoleUser, Text: "foursig user"},
				{Seq: 2, Time: t0.Add(2 * time.Minute), Role: core.RoleAssistant, Text: "foursig assistant"},
				{Seq: 3, Time: t0.Add(3 * time.Minute), Role: core.RoleToolCall, Tool: "Bash", Text: "foursig call"},
				{Seq: 4, Time: t0.Add(4 * time.Minute), Role: core.RoleToolResult, Tool: "Bash", Text: "foursig result"},
				{Seq: 5, Time: t0.Add(5 * time.Minute), Role: core.RoleSystem, Text: "foursig system"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "job-1"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindJob,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(6 * time.Minute), Role: core.RoleToolCall, Tool: "Read", Text: "foursig jobcall"},
				{Seq: 2, Time: t0.Add(7 * time.Minute), Role: core.RoleToolResult, Tool: "Read", Text: "foursig jobres"},
			},
		},
		{
			ID: core.SessionID{Source: "codex", Native: "sub-1"}, Engine: "codex",
			Room: roomB, Cwd: roomB, Cwds: []string{roomB}, Kind: core.KindSubagent,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(8 * time.Minute), Role: core.RoleUser, Text: "foursig other user"},
				{Seq: 2, Time: t0.Add(9 * time.Minute), Role: core.RoleAssistant, Text: "foursig other assistant"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "s%1"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(10 * time.Minute), Role: core.RoleUser, Text: "foursig percent"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "s_1"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(11 * time.Minute), Role: core.RoleUser, Text: "foursig underscore"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "sx1"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(12 * time.Minute), Role: core.RoleUser, Text: "foursig plain"},
			},
		},
	})

	cases := []struct {
		name string
		f    Filter
		want []string
	}{
		{"kind_job", Filter{AllRooms: true, Kind: core.KindJob}, []string{"claude:job-1:2", "claude:job-1:1"}},
		{"kind_subagent", Filter{AllRooms: true, Kind: core.KindSubagent}, []string{"codex:sub-1:2", "codex:sub-1:1"}},
		{"role_tool_call", Filter{AllRooms: true, Role: core.RoleToolCall}, []string{"claude:job-1:1", "claude:conv-1:3"}},
		{"role_tool_result", Filter{AllRooms: true, Role: core.RoleToolResult}, []string{"claude:job-1:2", "claude:conv-1:4"}},
		{"role_system", Filter{AllRooms: true, Role: core.RoleSystem}, []string{"claude:conv-1:5"}},
		{"tool_ci", Filter{AllRooms: true, Tool: "bAsH"}, []string{"claude:conv-1:4", "claude:conv-1:3"}},
		{"tool_read", Filter{AllRooms: true, Tool: "read"}, []string{"claude:job-1:2", "claude:job-1:1"}},
		{"tool_partial_empty", Filter{AllRooms: true, Tool: "Bas"}, []string{}},
		{"session_full_id", Filter{AllRooms: true, Session: "codex:sub-1"}, []string{"codex:sub-1:2", "codex:sub-1:1"}},
		{"session_full_prefix", Filter{AllRooms: true, Session: "codex:su"}, []string{"codex:sub-1:2", "codex:sub-1:1"}},
		{"session_native_prefix", Filter{AllRooms: true, Session: "job-"}, []string{"claude:job-1:2", "claude:job-1:1"}},
		{"session_percent", Filter{AllRooms: true, Session: "s%"}, []string{"claude:s%1:1"}},
		{"session_underscore", Filter{AllRooms: true, Session: "s_"}, []string{"claude:s_1:1"}},
		{
			"all_four",
			Filter{AllRooms: true, Kind: core.KindConversation, Role: core.RoleToolResult, Tool: "bash", Session: "conv-"},
			[]string{"claude:conv-1:4"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Find(ctx, db, dataDir, "foursig", withSrc(tc.f), 20, leaveout.Markers(nil))
			if err != nil {
				t.Fatalf("Find(%s) error = %v", tc.name, err)
			}
			if got := findHitKeys(res.Hits); !slices.Equal(got, tc.want) {
				t.Errorf("Find(%s) got %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	// Elsewhere with Room + Role counts only matching role hits in other rooms.
	res, err := Find(ctx, db, dataDir, "foursig", withSrc(Filter{Room: roomA, Role: core.RoleUser}), 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(roomA, user) error = %v", err)
	}
	if res.Total != 4 || res.Elsewhere != 1 {
		t.Errorf("roomA+user got Total=%d Elsewhere=%d, want 4 and 1", res.Total, res.Elsewhere)
	}

	// Unknown kind and role fail validation.
	if _, err := Find(ctx, db, dataDir, "foursig", withSrc(Filter{AllRooms: true, Kind: "bogus"}), 10, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for unknown kind")
	}
	if _, err := Find(ctx, db, dataDir, "foursig", withSrc(Filter{AllRooms: true, Role: "bogus"}), 10, leaveout.Markers(nil)); err == nil {
		t.Error("expected error for unknown role")
	}
}

func TestFindLegacyHarnessRows(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	roomA := findMkDir(t, base, "alpha", false)
	roomB := findMkDir(t, base, "beta", false)
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	db := openTestIndex(t, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a-old"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(1 * time.Minute), Role: core.RoleSystem, Text: "legsys old alpha"},
				{Seq: 2, Time: t0.Add(2 * time.Minute), Role: core.RoleUser, Text: "legsys user alpha"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "a-new"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(3 * time.Minute), Role: core.RoleSystem, Text: "legsys new alpha"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "b-old"}, Engine: "claude",
			Room: roomB, Cwd: roomB, Cwds: []string{roomB}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(4 * time.Minute), Role: core.RoleSystem, Text: "legsys old beta"},
			},
		},
		{
			ID: core.SessionID{Source: "hidden-src", Native: "h-old"}, Engine: "worker",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindJob,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(5 * time.Minute), Role: core.RoleSystem, Text: "legsys old hidden"},
			},
		},
	})
	resSQL, err := db.SQL().Exec(`UPDATE turns SET role = 'harness' WHERE session_id IN ('claude:a-old', 'claude:b-old', 'hidden-src:h-old') AND seq = 1`)
	if err != nil {
		t.Fatalf("update legacy roles: %v", err)
	}
	if n, _ := resSQL.RowsAffected(); n != 3 {
		t.Fatalf("updated %d rows, want 3", n)
	}

	sources := []config.Source{
		{Name: "claude"},
		{Name: "hidden-src", Hidden: true},
	}

	// Filter by RoleSystem in roomA finds both legacy and new rows, counts beta in Elsewhere and hidden-src in Hidden.
	res, err := Find(ctx, db, dataDir, "legsys", (Filter{Room: roomA, Role: core.RoleSystem}).WithSources(sources), 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(roomA, system) error = %v", err)
	}
	if got := findHitKeys(res.Hits); !slices.Equal(got, []string{"claude:a-new:1", "claude:a-old:1"}) {
		t.Errorf("hits = %v, want [claude:a-new:1 claude:a-old:1]", got)
	}
	for _, h := range res.Hits {
		if h.Role != core.RoleSystem {
			t.Errorf("hit %s:%d role = %q, want %q", h.Session.ID, h.Seq, h.Role, core.RoleSystem)
		}
	}
	if res.Total != 2 || res.Elsewhere != 1 {
		t.Errorf("Total=%d Elsewhere=%d, want 2 and 1", res.Total, res.Elsewhere)
	}
	if len(res.Hidden) != 1 || res.Hidden[0].Source != "hidden-src" || res.Hidden[0].Hits != 1 {
		t.Errorf("Hidden = %+v, want [{hidden-src 1}]", res.Hidden)
	}

	// Unfiltered search also maps legacy role to RoleSystem.
	allRes, err := Find(ctx, db, dataDir, "legsys", (Filter{AllRooms: true}).WithSources(sources), 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(all) error = %v", err)
	}
	for _, h := range allRes.Hits {
		if h.Seq == 1 && h.Role != core.RoleSystem {
			t.Errorf("unfiltered hit %s:%d role = %q, want %q", h.Session.ID, h.Seq, h.Role, core.RoleSystem)
		}
	}
}

func TestFindNoWords(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	roomA := findMkDir(t, base, "alpha", false)
	roomB := findMkDir(t, base, "beta", false)
	marked := findMkDir(t, base, "marked", true)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	exact200JP := strings.Repeat("あ", 200)
	longJP := strings.Repeat("日本語テスト", 45) // 270 runes

	db := openTestIndex(t, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a1"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(3 * time.Hour), Role: core.RoleUser, Text: "newest alpha user"},
				{Seq: 2, Time: t0.Add(2 * time.Hour), Role: core.RoleAssistant, Text: exact200JP},
				{Seq: 5, Time: t0.Add(2 * time.Hour), Role: core.RoleUser, Text: longJP},
				{Seq: 3, Role: core.RoleUser, Text: "untimed alpha user"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "a2"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 4, Time: t0.Add(2 * time.Hour), Role: core.RoleToolCall, Tool: "Bash", Text: "tie a2 call"},
				{Seq: 1, Time: t0.Add(1 * time.Hour), Role: core.RoleToolResult, Tool: "Bash", Text: "old a2 result"},
			},
		},
		{
			ID: core.SessionID{Source: "codex", Native: "b1"}, Engine: "codex",
			Room: roomB, Cwd: roomB, Cwds: []string{roomB}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(4 * time.Hour), Role: core.RoleUser, Text: "beta user"},
				{Seq: 2, Time: t0.Add(30 * time.Minute), Role: core.RoleAssistant, Text: "beta assistant"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "hidden"}, Engine: "claude",
			Room: roomA, Cwd: marked, Cwds: []string{marked}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(5 * time.Hour), Role: core.RoleUser, Text: "left out in alpha"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "hidden-b"}, Engine: "claude",
			Room: marked, Cwd: marked, Cwds: []string{marked}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(5 * time.Hour), Role: core.RoleUser, Text: "left out elsewhere"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "parent"}, Engine: "claude",
			Room: roomA, Cwd: roomA, Cwds: []string{roomA}, Kind: core.KindConversation,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(6 * time.Hour), Role: core.RoleUser, Text: "parent with marked child"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "child"}, Engine: "claude",
			Room: marked, Cwd: marked, Cwds: []string{marked}, Parent: "claude:parent", Kind: core.KindSubagent,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(7 * time.Hour), Role: core.RoleUser, Text: "marked subagent"},
			},
		},
		{
			ID: core.SessionID{Source: "worker", Native: "w1"}, Engine: "claude",
			Room: roomB, Cwd: roomB, Cwds: []string{roomB}, Kind: core.KindJob, Worker: true,
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(8 * time.Hour), Role: core.RoleUser, Text: "worker turn"},
			},
		},
	})

	// Order, Total, Elsewhere, left-out and worker exclusion.
	res, err := Find(ctx, db, dataDir, "", withSrc(Filter{Room: roomA}), 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(no words, roomA) error = %v", err)
	}
	wantAll := []string{
		"claude:a1:1",
		"claude:a1:5",
		"claude:a1:2",
		"claude:a2:4",
		"claude:a2:1",
		"claude:a1:3",
	}
	if got := findHitKeys(res.Hits); !slices.Equal(got, wantAll) {
		t.Fatalf("order got %v, want %v", got, wantAll)
	}
	if res.Total != 6 || res.Elsewhere != 2 || res.Notice != core.Notice {
		t.Fatalf("got Total=%d Elsewhere=%d Notice=%q, want 6, 2, core.Notice", res.Total, res.Elsewhere, res.Notice)
	}

	// Limit holds while Total counts all allowed matching turns.
	lim, err := Find(ctx, db, dataDir, "", withSrc(Filter{Room: roomA}), 2, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(no words, limit=2) error = %v", err)
	}
	if got := findHitKeys(lim.Hits); !slices.Equal(got, wantAll[:2]) {
		t.Fatalf("limit=2 got %v, want %v", got, wantAll[:2])
	}
	if lim.Total != 6 || lim.Elsewhere != 2 {
		t.Fatalf("limit=2 Total=%d Elsewhere=%d, want 6 and 2", lim.Total, lim.Elsewhere)
	}

	// Snippets: short turn unchanged, exact 200-rune Japanese unchanged, long Japanese cut cleanly to 200 runes.
	if res.Hits[0].Snippet != "newest alpha user" {
		t.Errorf("short snippet = %q, want %q", res.Hits[0].Snippet, "newest alpha user")
	}
	if res.Hits[2].Snippet != exact200JP || strings.Contains(res.Hits[2].Snippet, "…") {
		t.Errorf("exact 200-rune JP snippet altered: runes=%d valid=%v", utf8.RuneCountInString(res.Hits[2].Snippet), utf8.ValidString(res.Hits[2].Snippet))
	}
	longSnip := res.Hits[1].Snippet
	if !utf8.ValidString(longSnip) {
		t.Fatalf("long JP snippet is invalid UTF-8: %q", longSnip)
	}
	if rc := utf8.RuneCountInString(longSnip); rc > 200 || rc != 200 {
		t.Errorf("long JP snippet rune count = %d, want 200", rc)
	}
	if !strings.HasSuffix(longSnip, "…") || !strings.HasPrefix(longJP, strings.TrimSuffix(longSnip, "…")) {
		t.Errorf("long JP snippet %q is not a prefix of input with ellipsis", longSnip)
	}

	// Filters without words (Role, Tool, Session, Since, Until, Workers).
	cases := []struct {
		name      string
		f         Filter
		want      []string
		elsewhere int
	}{
		{"role_user_roomA", Filter{Room: roomA, Role: core.RoleUser}, []string{"claude:a1:1", "claude:a1:5", "claude:a1:3"}, 1},
		{"tool_bash", Filter{AllRooms: true, Tool: "bash"}, []string{"claude:a2:4", "claude:a2:1"}, 0},
		{"session_a2", Filter{AllRooms: true, Session: "a2"}, []string{"claude:a2:4", "claude:a2:1"}, 0},
		{"since", Filter{AllRooms: true, Since: t0.Add(3 * time.Hour)}, []string{"codex:b1:1", "claude:a1:1"}, 0},
		{"until", Filter{AllRooms: true, Until: t0.Add(2 * time.Hour)}, []string{"claude:a2:1", "codex:b1:2"}, 0},
		{"workers", Filter{AllRooms: true, Workers: true}, []string{"worker:w1:1"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Find(ctx, db, dataDir, "", withSrc(tc.f), 20, leaveout.Markers(nil))
			if err != nil {
				t.Fatalf("Find(%s) error = %v", tc.name, err)
			}
			if got := findHitKeys(r.Hits); !slices.Equal(got, tc.want) {
				t.Errorf("Find(%s) got %v, want %v", tc.name, got, tc.want)
			}
			if r.Elsewhere != tc.elsewhere {
				t.Errorf("Find(%s) Elsewhere = %d, want %d", tc.name, r.Elsewhere, tc.elsewhere)
			}
			if tc.f.Workers && (len(r.Hits) != 1 || !r.Hits[0].Untrusted) {
				t.Errorf("worker hit not marked untrusted: %+v", r.Hits)
			}
		})
	}
}

func TestFindFolderBelow(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	work := findMkDir(t, base, "work", false)
	workA := findMkDir(t, work, "a", false)
	workAB := findMkDir(t, workA, "b", false)
	workshop := findMkDir(t, base, "workshop", false)
	workUnderscore := findMkDir(t, base, "work_x", false)
	workPercent := findMkDir(t, base, "work%y", false)
	wildBase := findMkDir(t, base, "p%q", false)
	wildSub := findMkDir(t, wildBase, "sub", false)
	wildOther := findMkDir(t, base, "pXq", false)
	underBase := findMkDir(t, base, "u_v", false)
	underOther := findMkDir(t, base, "uXv", false)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	mk := func(id, dir string, off int) core.Session {
		return core.Session{
			ID:      core.SessionID{Source: "claude", Native: id},
			Engine:  "claude",
			Room:    dir,
			Cwd:     dir,
			Cwds:    []string{dir},
			Kind:    core.KindConversation,
			Started: t0.Add(time.Duration(off) * time.Minute),
			Ended:   t0.Add(time.Duration(off) * time.Minute),
			Turns:   []core.Turn{{Seq: 1, Time: t0.Add(time.Duration(off) * time.Minute), Role: core.RoleUser, Text: "belowtok"}},
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("s-work", work, 1),
		mk("s-a", workA, 2),
		mk("s-ab", workAB, 3),
		mk("s-shop", workshop, 4),
		mk("s-under", workUnderscore, 5),
		mk("s-pct", workPercent, 6),
		mk("s-wbase", wildBase, 7),
		mk("s-wsub", wildSub, 8),
		mk("s-woth", wildOther, 9),
		mk("s-ubase", underBase, 10),
		mk("s-uoth", underOther, 11),
	})

	// Typed path covers folder and subfolders, excluding sibling prefixes.
	fPath, err := withSrc(Filter{Room: work}).WithRoom(ctx, db, dataDir, base, nil, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("WithRoom(work path): %v", err)
	}
	if !fPath.RoomBelow {
		t.Fatalf("expected RoomBelow=true for path %q", work)
	}
	res, err := Find(ctx, db, dataDir, "belowtok", fPath, 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(work path): %v", err)
	}
	if got := findHitKeys(res.Hits); !slices.Equal(got, []string{"claude:s-ab:1", "claude:s-a:1", "claude:s-work:1"}) {
		t.Errorf("Find(work path) hits = %v, want s-ab, s-a, s-work", got)
	}
	if res.Total != 3 || res.Elsewhere != 8 {
		t.Errorf("Find(work path) Total=%d Elsewhere=%d, want 3 and 8", res.Total, res.Elsewhere)
	}

	// Recent also covers subfolders.
	rec, err := Recent(ctx, db, dataDir, fPath, 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Recent(work path): %v", err)
	}
	if len(rec.Sessions) != 3 {
		t.Errorf("Recent(work path) len=%d, want 3", len(rec.Sessions))
	}

	// Show also covers subfolders.
	sh, err := Show(ctx, db, dataDir, "s-ab", fPath, leaveout.Markers(nil))
	if err != nil || sh.Session == nil || sh.Session.ID.Native != "s-ab" {
		t.Errorf("Show(s-ab, work path) = (%v, %v), want s-ab", sh.Session, err)
	}

	// Literal % and _ are not LIKE wildcards.
	fPct, err := withSrc(Filter{Room: wildBase}).WithRoom(ctx, db, dataDir, base, nil, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("WithRoom(p%%q): %v", err)
	}
	resPct, err := Find(ctx, db, dataDir, "belowtok", fPct, 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(p%%q): %v", err)
	}
	if got := findHitKeys(resPct.Hits); !slices.Equal(got, []string{"claude:s-wsub:1", "claude:s-wbase:1"}) || resPct.Elsewhere != 9 {
		t.Errorf("Find(p%%q) hits=%v elsewhere=%d, want [s-wsub s-wbase] and 9", got, resPct.Elsewhere)
	}

	fUnder, err := withSrc(Filter{Room: underBase}).WithRoom(ctx, db, dataDir, base, nil, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("WithRoom(u_v): %v", err)
	}
	resUnder, err := Find(ctx, db, dataDir, "belowtok", fUnder, 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(u_v): %v", err)
	}
	if got := findHitKeys(resUnder.Hits); !slices.Equal(got, []string{"claude:s-ubase:1"}) || resUnder.Elsewhere != 10 {
		t.Errorf("Find(u_v) hits=%v elsewhere=%d, want [s-ubase] and 10", got, resUnder.Elsewhere)
	}

	// Plain name stays a single folder.
	fName, err := withSrc(Filter{Room: "work"}).WithRoom(ctx, db, dataDir, base, nil, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("WithRoom(plain work): %v", err)
	}
	if fName.RoomBelow {
		t.Fatalf("expected RoomBelow=false for plain name")
	}
	resName, err := Find(ctx, db, dataDir, "belowtok", fName, 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(plain work): %v", err)
	}
	if got := findHitKeys(resName.Hits); !slices.Equal(got, []string{"claude:s-work:1"}) || resName.Elsewhere != 10 {
		t.Errorf("Find(plain work) hits=%v elsewhere=%d, want [s-work] and 10", got, resName.Elsewhere)
	}

	// Root "/" covers everything with 0 elsewhere.
	fRoot, err := withSrc(Filter{Room: "/"}).WithRoom(ctx, db, dataDir, base, nil, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("WithRoom(/): %v", err)
	}
	resRoot, err := Find(ctx, db, dataDir, "belowtok", fRoot, 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(/): %v", err)
	}
	if resRoot.Total != 11 || resRoot.Elsewhere != 0 {
		t.Errorf("Find(/) Total=%d Elsewhere=%d, want 11 and 0", resRoot.Total, resRoot.Elsewhere)
	}

	// Leave-out folder below work appears neither in hits nor in counts
	// (and leaving out work/a also leaves out work/a/b below it).
	if err := os.WriteFile(filepath.Join(workA, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	resLeft, err := Find(ctx, db, dataDir, "belowtok", fPath, 20, leaveout.Markers(nil))
	if err != nil {
		t.Fatalf("Find(work path after leave-out): %v", err)
	}
	if got := findHitKeys(resLeft.Hits); !slices.Equal(got, []string{"claude:s-work:1"}) || resLeft.Total != 1 || resLeft.Elsewhere != 8 {
		t.Errorf("Find(work path after leave-out) hits=%v total=%d elsewhere=%d, want [s-work] 1 8", got, resLeft.Total, resLeft.Elsewhere)
	}
}
