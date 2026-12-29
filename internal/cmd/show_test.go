package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/rooms"
	"xs/internal/search"
	"xs/internal/testkit"
)

func showSetupEnv(t *testing.T) (dataDir, alphaRoom, otherRoom, secretRoom string) {
	t.Helper()
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir = filepath.Join(home, ".local", "share", "xs")
	base := t.TempDir()

	mkDir := func(name string) string {
		t.Helper()
		p := filepath.Join(base, name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		r, err := rooms.Resolve(p, nil)
		if err != nil {
			t.Fatalf("rooms.Resolve %s: %v", p, err)
		}
		return r
	}
	alphaRoom = mkDir("alpha")
	otherRoom = mkDir("other")
	secretRoom = mkDir("secretvault")
	if err := os.WriteFile(filepath.Join(secretRoom, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatalf("write .xs-leave-out: %v", err)
	}

	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	defer func() { _ = db.Close() }()

	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("take lock: %v", err)
	}
	defer func() { _ = held.Release() }()

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	mkGapTurns := func() []core.Turn {
		seqs := []int{2, 5, 10, 20, 35, 50, 70, 90, 120}
		turns := make([]core.Turn, len(seqs))
		for i, seq := range seqs {
			text := "turn-body"
			if seq == 20 {
				text = "\x1b[31mred\x1b[0m text"
			}
			turns[i] = core.Turn{Seq: seq, Time: t0.Add(time.Duration(i) * time.Minute), Role: core.RoleUser, Text: text}
		}
		return turns
	}

	sessions := []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "gap1"}, Engine: "claude",
			Room: alphaRoom, Cwd: alphaRoom, Cwds: []string{alphaRoom}, Title: "GapSession",
			Kind: core.KindConversation, Finished: true, Started: t0, Ended: t0.Add(10 * time.Minute),
			Turns: mkGapTurns(),
		},
		{
			ID: core.SessionID{Source: "worker", Native: "job:7"}, Engine: "claude",
			Room: alphaRoom, Cwd: alphaRoom, Cwds: []string{alphaRoom}, Title: "ColonJob",
			Kind: core.KindJob, Worker: true, Finished: false, Started: t0, Ended: t0.Add(11 * time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "start"},
				{Seq: 2, Time: t0.Add(time.Minute), Role: core.RoleAssistant, Text: "middle"},
				{Seq: 3, Time: t0.Add(2 * time.Minute), Role: core.RoleAssistant, Text: "end"},
			},
		},
		{
			ID: core.SessionID{Source: "worker", Native: "job:20-5"}, Engine: "claude",
			Room: alphaRoom, Cwd: alphaRoom, Cwds: []string{alphaRoom}, Title: "ReversedRangeID",
			Kind: core.KindJob, Worker: true, Finished: true, Started: t0, Ended: t0.Add(12 * time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: t0, Role: core.RoleUser, Text: "first"},
				{Seq: 2, Time: t0.Add(time.Minute), Role: core.RoleAssistant, Text: "second"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "amb-1"}, Engine: "claude",
			Room: alphaRoom, Cwd: alphaRoom, Cwds: []string{alphaRoom}, Title: "Amb1",
			Kind: core.KindConversation, Finished: true, Started: t0, Ended: t0.Add(5 * time.Minute),
		},
		{
			ID: core.SessionID{Source: "claude", Native: "amb-2"}, Engine: "claude",
			Room: alphaRoom, Cwd: alphaRoom, Cwds: []string{alphaRoom}, Title: "Amb2",
			Kind: core.KindConversation, Finished: true, Started: t0, Ended: t0.Add(6 * time.Minute),
		},
		{
			ID: core.SessionID{Source: "claude", Native: "secret99"}, Engine: "claude",
			Room: secretRoom, Cwd: secretRoom, Cwds: []string{secretRoom}, Title: "SecretVaultTitle",
			Kind: core.KindConversation, Finished: true, Started: t0, Ended: t0.Add(20 * time.Minute),
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "SecretTurnBody"}},
		},
	}
	for _, s := range sessions {
		if err := db.WriteSession(ctx, held, s); err != nil {
			t.Fatalf("write session %s: %v", s.ID, err)
		}
	}
	return dataDir, alphaRoom, otherRoom, secretRoom
}

func showRun(ctx context.Context, args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	code := Show(ctx, IO{Out: &out, Err: &errBuf}, args)
	return code, out.String(), errBuf.String()
}

func showTurnSeqs(t *testing.T, jsonOut string) []int {
	t.Helper()
	var res search.ShowResult
	if err := json.Unmarshal([]byte(jsonOut), &res); err != nil {
		t.Fatalf("unmarshal json: %v\nbody=%s", err, jsonOut)
	}
	if res.Notice != core.Notice || res.Session == nil {
		t.Fatalf("unexpected json result: %+v", res)
	}
	seqs := make([]int, len(res.Session.Turns))
	for i, tr := range res.Session.Turns {
		seqs[i] = tr.Seq
	}
	return seqs
}

func TestShowCommand(t *testing.T) {
	ctx := context.Background()
	_, _, otherRoom, _ := showSetupEnv(t)
	t.Chdir(otherRoom) // Show works from any room.

	// Usage / exit 2 cases.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no_id", nil},
		{"second_id", []string{"gap1", "amb-1"}},
		{"reversed_range", []string{"gap1:20-5"}},
		{"reversed_range_after_colon_id", []string{"job:20-5:2-1"}},
		{"neg_context", []string{"-C", "-1", "gap1"}},
		{"validate_conflict", []string{"--room", "alpha", "-A", "gap1"}},
		{"unknown_flag", []string{"--nosuch", "gap1"}},
	} {
		if code, _, _ := showRun(ctx, tc.args...); code != ExitUsage {
			t.Errorf("%s: exit = %d, want %d", tc.name, code, ExitUsage)
		}
	}
	if code, _, _ := showRun(ctx, "-h"); code != ExitOK {
		t.Errorf("-h exit = %d, want %d", code, ExitOK)
	}

	// Whole session text + --json, no raw escape byte.
	code, out, errStr := showRun(ctx, "gap1")
	if code != ExitOK {
		t.Fatalf("whole text exit=%d err=%q", code, errStr)
	}
	if !strings.Contains(out, core.Notice) || !strings.Contains(out, "SESSION claude:gap1") || !strings.Contains(out, "TURN #20 user") {
		t.Errorf("unexpected whole text: %q", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("escape byte leaked into text output: %q", out)
	}
	code, out, errStr = showRun(ctx, "--json", "gap1")
	if code != ExitOK {
		t.Fatalf("whole json exit=%d err=%q", code, errStr)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("escape byte leaked into json output: %q", out)
	}
	wantAll := []int{2, 5, 10, 20, 35, 50, 70, 90, 120}
	if got := showTurnSeqs(t, out); !slices.Equal(got, wantAll) {
		t.Errorf("whole seqs = %v, want %v", got, wantAll)
	}

	// :SEQ with -C 0, default -C 3, first turn, last turn, gaps count turns not numbers.
	sliceCases := []struct {
		name string
		args []string
		want []int
	}{
		{"seq_c0", []string{"-C", "0", "--json", "gap1:20"}, []int{20}},
		{"seq_default_c3", []string{"--json", "gap1:35"}, []int{5, 10, 20, 35, 50, 70, 90}},
		{"seq_max_int_context", []string{"-C", strconv.Itoa(math.MaxInt), "--json", "gap1:2"}, wantAll},
		{"first_turn", []string{"--json", "gap1:2"}, []int{2, 5, 10, 20}},
		{"last_turn", []string{"--json", "gap1:120"}, []int{50, 70, 90, 120}},
		{"range_ignores_c", []string{"-C", "0", "--json", "gap1:10-35"}, []int{10, 20, 35}},
		{"range_ignores_large_c", []string{"-C", "5", "--json", "gap1:10-20"}, []int{10, 20}},
		{"native_ending_in_colon_whole", []string{"--json", "job:7"}, []int{1, 2, 3}},
		{"native_ending_in_colon_turn", []string{"-C", "0", "--json", "job:7:2"}, []int{2}},
		{"native_ending_in_reversed_range", []string{"--json", "job:20-5"}, []int{1, 2}},
		{"native_ending_in_reversed_range_turn", []string{"-C", "0", "--json", "job:20-5:2"}, []int{2}},
	}
	for _, tc := range sliceCases {
		t.Run(tc.name, func(t *testing.T) {
			c, o, e := showRun(ctx, tc.args...)
			if c != ExitOK {
				t.Fatalf("exit=%d err=%q", c, e)
			}
			if got := showTurnSeqs(t, o); !slices.Equal(got, tc.want) {
				t.Errorf("seqs=%v, want %v", got, tc.want)
			}
		})
	}

	// Text-mode slicing checks for :SEQ, default -C 3, range, and colon-ID turn.
	textSliceCases := []struct {
		name    string
		args    []string
		wantSub []string
		forbid  []string
	}{
		{"text_seq_c0", []string{"-C", "0", "gap1:20"}, []string{"TURN #20 "}, []string{"TURN #10 ", "TURN #35 "}},
		{"text_seq_default_c3", []string{"gap1:35"}, []string{"TURN #5 ", "TURN #90 "}, []string{"TURN #2 ", "TURN #120 "}},
		{"text_range", []string{"gap1:10-35"}, []string{"TURN #10 ", "TURN #20 ", "TURN #35 "}, []string{"TURN #5 ", "TURN #50 "}},
		{"text_colon_id_turn", []string{"-C", "0", "job:7:2"}, []string{"TURN #2 "}, []string{"TURN #1 ", "TURN #3 "}},
	}
	for _, tc := range textSliceCases {
		t.Run(tc.name, func(t *testing.T) {
			c, o, e := showRun(ctx, tc.args...)
			if c != ExitOK {
				t.Fatalf("exit=%d err=%q", c, e)
			}
			for _, sub := range tc.wantSub {
				if !strings.Contains(o, sub) {
					t.Errorf("missing %q in output:\n%s", sub, o)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(o, bad) {
					t.Errorf("unexpected %q in output:\n%s", bad, o)
				}
			}
		})
	}

	// Worker session found without -W and labelled untrusted in text and --json.
	code, out, errStr = showRun(ctx, "job:7")
	if code != ExitOK || !strings.Contains(out, "[unattended]") {
		t.Errorf("worker text = (%d, %q, %q), want [unattended]", code, out, errStr)
	}
	code, out, _ = showRun(ctx, "--json", "job:7")
	var wRes search.ShowResult
	if code != ExitOK || json.Unmarshal([]byte(out), &wRes) != nil || !wRes.Untrusted || !strings.Contains(out, `"unattended": true`) || !strings.Contains(out, `"worker": true`) {
		t.Errorf("worker json = (%d, %q), want untrusted=true, unattended=true, worker=true", code, out)
	}

	// Missing turn and empty range exit 1.
	for _, ref := range []string{"gap1:99", "gap1:21-34"} {
		spec := strings.SplitN(ref, ":", 2)[1]
		code, _, errStr = showRun(ctx, ref)
		if code != ExitFail || errStr != "xs: no turn "+spec+" in that session\n" {
			t.Errorf("missing %s = (%d, %q)", ref, code, errStr)
		}
	}

	// Ambiguous prefix text + --json exit 1.
	code, out, errStr = showRun(ctx, "amb-")
	if code != ExitFail || !strings.Contains(out, core.Notice) || !strings.Contains(out, `xs: "amb-" fits more than one session`) || !strings.Contains(out, "SESSION claude:amb-1") || !strings.Contains(out, "SESSION claude:amb-2") {
		t.Errorf("ambiguous text = (%d, %q, %q)", code, out, errStr)
	}
	code, out, _ = showRun(ctx, "--json", "amb-")
	var aRes search.ShowResult
	if code != ExitFail || json.Unmarshal([]byte(out), &aRes) != nil || len(aRes.Candidates) != 2 {
		t.Errorf("ambiguous json = (%d, %q)", code, out)
	}

	// Nonexistent id text + --json exit 1.
	code, out, errStr = showRun(ctx, "nope")
	if code != ExitFail || out != "" || !strings.Contains(errStr, `no session "nope"`) {
		t.Errorf("none text = (%d, %q, %q)", code, out, errStr)
	}
	code, out, errStr = showRun(ctx, "--json", "nope")
	var eRes search.ShowResult
	if code != ExitFail || json.Unmarshal([]byte(out), &eRes) != nil || eRes.Notice != core.Notice || eRes.Session != nil || !strings.Contains(errStr, `no session "nope"`) {
		t.Errorf("none json = (%d, %q, %q)", code, out, errStr)
	}

	// openIndex error (unknown room) exits 1.
	if code, _, _ := showRun(ctx, "--room", "nosuchroom", "gap1"); code != ExitFail {
		t.Errorf("openIndex error exit = %d, want %d", code, ExitFail)
	}
}

func TestShowLeftOutPrivacy(t *testing.T) {
	ctx := context.Background()
	_, _, otherRoom, _ := showSetupEnv(t)
	t.Chdir(otherRoom)

	cases := []struct {
		name  string
		typed string
		fake  string
		room  bool
		json  bool
	}{
		{"full_id_text", "claude:secret99", "claude:nosuch99", false, false},
		{"full_id_json", "claude:secret99", "claude:nosuch99", false, true},
		{"short_id_text", "secret", "nosuch", false, false},
		{"short_id_json", "secret", "nosuch", false, true},
		{"id_seq_text", "claude:secret99:1", "claude:nosuch99:1", false, false},
		{"id_seq_json", "claude:secret99:1", "claude:nosuch99:1", false, true},
		{"room_text", "secretvault", "nosuchroom", true, false},
		{"room_json", "secretvault", "nosuchroom", true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			leftArgs, noneArgs := []string{tc.typed}, []string{tc.fake}
			if tc.room {
				leftArgs = []string{"--room", tc.typed, "gap1"}
				noneArgs = []string{"--room", tc.fake, "gap1"}
			}
			if tc.json {
				leftArgs = append(leftArgs, "--json")
				noneArgs = append(noneArgs, "--json")
			}
			cL, oL, eL := showRun(ctx, leftArgs...)
			cN, oN, eN := showRun(ctx, noneArgs...)
			if cL != cN || cL != ExitFail {
				t.Errorf("exit = (%d, %d), want (%d, %d)", cL, cN, ExitFail, ExitFail)
			}
			if oL != strings.ReplaceAll(oN, tc.fake, tc.typed) {
				t.Errorf("stdout = %q, want %q", oL, strings.ReplaceAll(oN, tc.fake, tc.typed))
			}
			if eL != strings.ReplaceAll(eN, tc.fake, tc.typed) {
				t.Errorf("stderr = %q, want %q", eL, strings.ReplaceAll(eN, tc.fake, tc.typed))
			}
			all := oL + eL
			if strings.Contains(all, "SecretVaultTitle") || strings.Contains(all, "SecretTurnBody") {
				t.Errorf("left-out content leaked: %q", all)
			}
		})
	}
}

func TestShowPrintsParentWithoutLookup(t *testing.T) {
	ctx := context.Background()
	dataDir, alphaRoom, otherRoom, _ := showSetupEnv(t)
	t.Chdir(otherRoom)

	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	if err := db.WriteSession(ctx, held, core.Session{
		ID: core.SessionID{Source: "runs", Native: "child-1"}, Engine: "e",
		Room: alphaRoom, Cwd: alphaRoom, Cwds: []string{alphaRoom},
		Title: "Child", Parent: "claude:secret99", Kind: core.KindJob,
		Started: t0, Ended: t0,
		Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "hi"}},
	}); err != nil {
		_ = held.Release()
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.WriteSession(ctx, held, core.Session{
		ID: core.SessionID{Source: "runs", Native: "child-ctrl"}, Engine: "e",
		Room: alphaRoom, Cwd: alphaRoom, Cwds: []string{alphaRoom},
		Title: "CtrlChild", Parent: "claude:gone\x1b[31m", Kind: core.KindJob,
		Started: t0, Ended: t0,
		Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "hi"}},
	}); err != nil {
		_ = held.Release()
		_ = db.Close()
		t.Fatal(err)
	}
	_ = held.Release()
	_ = db.Close()

	code, out, errStr := showRun(ctx, "runs:child-1")
	if code != ExitOK {
		t.Fatalf("show child-1 exit=%d err=%q", code, errStr)
	}
	if !strings.Contains(out, `kind=job parent="claude:secret99" turns=1`) {
		t.Errorf("text missing parent after kind: %q", out)
	}
	if strings.Contains(out, "SecretVaultTitle") || strings.Contains(out, "SecretTurnBody") {
		t.Errorf("show leaked left-out parent: %q", out)
	}
	code, jOut, errStr := showRun(ctx, "--json", "runs:child-1")
	if code != ExitOK || !strings.Contains(jOut, `"parent": "claude:secret99"`) {
		t.Errorf("json missing parent: code=%d err=%q out=%q", code, errStr, jOut)
	}

	code, out, errStr = showRun(ctx, "runs:child-ctrl")
	if code != ExitOK {
		t.Fatalf("show child-ctrl exit=%d err=%q", code, errStr)
	}
	if strings.Contains(out, "\x1b") || !strings.Contains(out, `parent="claude:gone"`) {
		t.Errorf("parent not sanitized: %q", out)
	}

	// Candidate listing must not print parent=.
	code, out, _ = showRun(ctx, "runs:child-")
	if code != ExitFail || strings.Contains(out, "parent=") {
		t.Errorf("candidate list unexpectedly included parent=: code=%d out=%q", code, out)
	}
}
