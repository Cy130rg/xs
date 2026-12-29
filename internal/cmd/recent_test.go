package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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

func setupRecentEnv(t *testing.T) (dataDir, alphaRoom, emptyRoom, secretRoom string) {
	t.Helper()
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir = filepath.Join(home, ".local", "share", "xs")
	base := t.TempDir()

	mkDir := func(name string) string {
		t.Helper()
		p := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Join(p, ".git"), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		r, err := rooms.Resolve(p, nil)
		if err != nil {
			t.Fatalf("rooms.Resolve %s: %v", p, err)
		}
		return r
	}
	alphaRoom = mkDir("alpha")
	emptyRoom = mkDir("emptyroom")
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
	sessions := []core.Session{
		{
			ID:       core.SessionID{Source: "claude", Native: "a1"},
			Engine:   "claude",
			Room:     alphaRoom,
			Cwd:      alphaRoom,
			Cwds:     []string{alphaRoom},
			Title:    "\x1b[31mAlpha\x1b[0m discussion",
			Kind:     core.KindConversation,
			Finished: true,
			Started:  t0,
			Ended:    t0.Add(10 * time.Minute),
			Turns:    []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "hello"}},
		},
		{
			ID:       core.SessionID{Source: "claude", Native: "sec1"},
			Engine:   "claude",
			Room:     secretRoom,
			Cwd:      secretRoom,
			Cwds:     []string{secretRoom},
			Title:    "SecretVaultTitle",
			Kind:     core.KindConversation,
			Finished: true,
			Started:  t0,
			Ended:    t0.Add(20 * time.Minute),
			Turns:    []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "hidden"}},
		},
	}
	for _, s := range sessions {
		if err := db.WriteSession(ctx, held, s); err != nil {
			t.Fatalf("write session %s: %v", s.ID, err)
		}
	}
	return dataDir, alphaRoom, emptyRoom, secretRoom
}

func runRecent(ctx context.Context, args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	code := Recent(ctx, IO{Out: &out, Err: &errBuf}, args)
	return code, out.String(), errBuf.String()
}

func TestRecentCommand(t *testing.T) {
	ctx := context.Background()
	_, alphaRoom, emptyRoom, _ := setupRecentEnv(t)

	// Usage / help flags.
	if code, _, _ := runRecent(ctx, "-h"); code != ExitOK {
		t.Errorf("-h exit = %d, want %d", code, ExitOK)
	}
	if code, _, _ := runRecent(ctx, "--limit", "0"); code != ExitUsage {
		t.Errorf("--limit 0 exit = %d, want %d", code, ExitUsage)
	}
	const wantWordsErr = "recent takes no words; to search for the word recent, type: xs -- recent WORDS\n"
	if code, out, errStr := runRecent(ctx, "extra"); code != ExitUsage || out != "" || errStr != wantWordsErr {
		t.Errorf("extra word = (%d, %q, %q), want (%d, \"\", %q)", code, out, errStr, ExitUsage, wantWordsErr)
	}
	if code, out, errStr := runRecent(ctx, "lantern"); code != ExitUsage || out != "" || errStr != wantWordsErr {
		t.Errorf("recent lantern = (%d, %q, %q), want (%d, \"\", %q)", code, out, errStr, ExitUsage, wantWordsErr)
	}

	// Default room found (text + --json), no raw escape byte.
	t.Chdir(alphaRoom)
	code, out, errStr := runRecent(ctx)
	if code != ExitOK {
		t.Fatalf("text exit = %d, stderr = %q", code, errStr)
	}
	if !strings.Contains(out, core.Notice) || !strings.Contains(out, "claude:a1") || !strings.Contains(out, "turns=1") {
		t.Errorf("unexpected text output: %q", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("escape byte leaked into text output: %q", out)
	}

	code, out, errStr = runRecent(ctx, "--json")
	if code != ExitOK {
		t.Fatalf("json exit = %d, stderr = %q", code, errStr)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("escape byte leaked into json output: %q", out)
	}
	var got search.RecentResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}
	if got.Notice != core.Notice || len(got.Sessions) != 1 || got.Sessions[0].ID.String() != "claude:a1" {
		t.Errorf("unexpected json result: %+v", got)
	}

	// -A and --room.
	t.Chdir(emptyRoom)
	if code, out, _ := runRecent(ctx, "-A"); code != ExitOK || !strings.Contains(out, "claude:a1") {
		t.Errorf("-A = (%d, %q), want 0 with claude:a1", code, out)
	}
	if code, out, _ := runRecent(ctx, "--room", "alpha"); code != ExitOK || !strings.Contains(out, "claude:a1") {
		t.Errorf("--room alpha = (%d, %q), want 0 with claude:a1", code, out)
	}

	// Nothing found in empty room (text + --json).
	code, out, _ = runRecent(ctx)
	if code != ExitFail || !strings.Contains(out, core.Notice) || !strings.Contains(out, "xs: no sessions found") {
		t.Errorf("empty text = (%d, %q)", code, out)
	}
	code, out, _ = runRecent(ctx, "--json")
	if code != ExitFail || !strings.Contains(out, `"sessions": []`) {
		t.Errorf("empty json = (%d, %q)", code, out)
	}
}

func TestRecentLeftOutRoomPrivacy(t *testing.T) {
	ctx := context.Background()
	_, _, emptyRoom, secretRoom := setupRecentEnv(t)
	t.Chdir(emptyRoom)

	const (
		secretName  = "secretvault"
		secretPart  = "retva"
		secretTitle = "SecretVaultTitle"
	)

	// -A must not reveal left-out room name or title in text or --json.
	for _, args := range [][]string{{"-A"}, {"-A", "--json"}} {
		code, out, errStr := runRecent(ctx, args...)
		if code != ExitOK {
			t.Fatalf("%v exit = %d, stderr = %q", args, code, errStr)
		}
		all := out + errStr
		if strings.Contains(all, secretName) || strings.Contains(all, secretTitle) {
			t.Errorf("%v leaked left-out room: out=%q err=%q", args, out, errStr)
		}
	}

	// --room with full path, full bare name, and partial name must match a
	// nonexistent room (substituting the typed name) and never leak the title.
	fakeName := "nosuchroom"
	fakePart := "zzzzz"
	fakePath := filepath.Join(filepath.Dir(secretRoom), fakeName)

	cases := []struct {
		name  string
		typed string
		fake  string
		json  bool
	}{
		{"full_path_text", secretRoom, fakePath, false},
		{"full_path_json", secretRoom, fakePath, true},
		{"full_name_text", secretName, fakeName, false},
		{"full_name_json", secretName, fakeName, true},
		{"partial_name_text", secretPart, fakePart, false},
		{"partial_name_json", secretPart, fakePart, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argsLeft := []string{"--room", tc.typed}
			argsNone := []string{"--room", tc.fake}
			if tc.json {
				argsLeft = append(argsLeft, "--json")
				argsNone = append(argsNone, "--json")
			}
			cLeft, oLeft, eLeft := runRecent(ctx, argsLeft...)
			cNone, oNone, eNone := runRecent(ctx, argsNone...)
			if cLeft != cNone {
				t.Errorf("exit = %d, want %d (same as nonexistent room)", cLeft, cNone)
			}
			if oLeft != oNone {
				t.Errorf("stdout = %q, want %q", oLeft, oNone)
			}
			wantErr := strings.ReplaceAll(eNone, tc.fake, tc.typed)
			if eLeft != wantErr {
				t.Errorf("stderr = %q, want %q", eLeft, wantErr)
			}
			all := oLeft + eLeft
			if strings.Contains(all, secretTitle) {
				t.Errorf("title leaked: %q", all)
			}
			if tc.typed != secretName && tc.typed != secretRoom && strings.Contains(all, secretName) {
				t.Errorf("room name leaked for partial query: %q", all)
			}
		})
	}
}

func TestRecentKindAndShowFlagRejection(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	base := t.TempDir()
	alpha := filepath.Join(base, "alpha")
	if err := os.MkdirAll(alpha, 0o700); err != nil {
		t.Fatal(err)
	}
	room, err := rooms.Resolve(alpha, nil)
	if err != nil {
		t.Fatal(err)
	}

	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for i, tc := range []struct {
		native string
		kind   core.Kind
	}{
		{"k-conv", core.KindConversation},
		{"k-job", core.KindJob},
		{"k-sub", core.KindSubagent},
	} {
		if err := db.WriteSession(ctx, held, core.Session{
			ID:       core.SessionID{Source: "claude", Native: tc.native},
			Engine:   "claude",
			Room:     room,
			Cwd:      room,
			Cwds:     []string{room},
			Kind:     tc.kind,
			Finished: true,
			Started:  t0,
			Ended:    t0.Add(time.Duration(i+1) * time.Minute),
			Turns:    []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "hi"}},
		}); err != nil {
			_ = held.Release()
			t.Fatal(err)
		}
	}
	_ = held.Release()

	t.Chdir(room)

	// recent --kind lists only that kind.
	for _, tc := range []struct {
		kind   string
		wantID string
	}{
		{"conversation", "claude:k-conv"},
		{"job", "claude:k-job"},
		{"subagent", "claude:k-sub"},
	} {
		code, out, errStr := runRecent(ctx, "--kind", tc.kind, "--json")
		if code != ExitOK {
			t.Fatalf("recent --kind %s exit = %d, stderr = %q", tc.kind, code, errStr)
		}
		var res search.RecentResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("unmarshal recent --kind %s: %v", tc.kind, err)
		}
		if len(res.Sessions) != 1 || res.Sessions[0].ID.String() != tc.wantID {
			t.Errorf("recent --kind %s got %+v, want [%s]", tc.kind, res.Sessions, tc.wantID)
		}
	}

	// recent --kind bogus exits 2 and names all three kinds; empty exits 2.
	code, _, errStr := runRecent(ctx, "--kind", "bogus")
	if code != ExitUsage {
		t.Errorf("recent --kind bogus exit = %d, want 2", code)
	}
	for _, k := range []string{"conversation", "job", "subagent"} {
		if !strings.Contains(errStr, k) {
			t.Errorf("recent --kind bogus error %q missing %q", errStr, k)
		}
	}
	for _, args := range [][]string{
		{"--kind="},
		{"--kind", " "},
		{"--role", "user"},
		{"--tool", "Bash"},
		{"--session", "k-conv"},
	} {
		if code, _, _ := runRecent(ctx, args...); code != ExitUsage {
			t.Errorf("recent %v exit = %d, want 2", args, code)
		}
	}

	// recent -h names --kind and its three values on stdout, and does not list search-only flags.
	code, helpOut, helpErr := runRecent(ctx, "-h")
	if code != ExitOK || helpErr != "" {
		t.Fatalf("recent -h exit = %d, stderr = %q, want 0 and empty stderr", code, helpErr)
	}
	for _, want := range []string{"--kind", "conversation", "job", "subagent"} {
		if !strings.Contains(helpOut, want) {
			t.Errorf("recent -h missing %q:\n%s", want, helpOut)
		}
	}
	for _, bad := range []string{"--role", "--tool", "--session"} {
		if strings.Contains(helpOut, bad) {
			t.Errorf("recent -h unexpectedly lists %q:\n%s", bad, helpOut)
		}
	}

	// show rejects --kind, --role, --tool, and --session with exit 2.
	for _, args := range [][]string{
		{"--kind", "conversation", "k-conv"},
		{"--role", "user", "k-conv"},
		{"--tool", "Bash", "k-conv"},
		{"--session", "k-conv", "k-conv"},
	} {
		var out, errBuf bytes.Buffer
		if code := Show(ctx, IO{Out: &out, Err: &errBuf}, args); code != ExitUsage {
			t.Errorf("show %v exit = %d, want 2 (stderr=%q)", args, code, errBuf.String())
		}
	}
}

func TestRecentCollectedLineAndJSON(t *testing.T) {
	ctx := context.Background()
	dataDir, alphaRoom, emptyRoom, _ := setupRecentEnv(t)
	t0 := time.Date(2026, 12, 24, 11, 28, 0, 0, time.UTC)
	now := withFakeClock(t, t0.Add(3*time.Minute))

	assertLine := func(label, dir string, wantCode int, wantLine string) {
		t.Helper()
		t.Chdir(dir)
		code, out, errStr := runRecent(ctx)
		if code != wantCode {
			t.Fatalf("%s exit = %d, want %d (stderr=%q)", label, code, wantCode, errStr)
		}
		lines := strings.Split(out, "\n")
		if len(lines) < 2 || lines[0] != "xs: "+core.Notice || lines[1] != wantLine {
			t.Errorf("%s first two lines = %q, want notice then %q", label, lines[:min(len(lines), 2)], wantLine)
		}
	}

	// Never collected (found and not found).
	assertLine("never_found", alphaRoom, ExitOK, "xs: never collected completely. Run xs collect.")
	assertLine("never_empty", emptyRoom, ExitFail, "xs: never collected completely. Run xs collect.")

	// --json when never collected has "collected": "" and no details/gone.
	t.Chdir(alphaRoom)
	code, out, _ := runRecent(ctx, "--json")
	if code != ExitOK {
		t.Fatalf("never json exit = %d, want 0", code)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if got, ok := raw["collected"]; !ok || got != "" {
		t.Errorf("never json collected = (%v, %v), want (\"\", true)", got, ok)
	}
	for _, forbidden := range []string{"details", "gone"} {
		if _, exists := raw[forbidden]; exists {
			t.Errorf("json unexpectedly contains %q", forbidden)
		}
	}

	// Save collected time.
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveCollected(held, dataDir, t0); err != nil {
		_ = held.Release()
		t.Fatal(err)
	}
	_ = held.Release()

	// Within 1 hour (3m ago).
	assertLine("3m_found", alphaRoom, ExitOK, "xs: collected "+t0.Local().Format("15:04")+" (3m ago)")
	assertLine("3m_empty", emptyRoom, ExitFail, "xs: collected "+t0.Local().Format("15:04")+" (3m ago)")

	// Exactly 1 hour.
	*now = t0.Add(time.Hour)
	assertLine("exact_1h", alphaRoom, ExitOK, "xs: collected "+t0.Local().Format("15:04")+" (60m ago)")

	// Older than 1 hour (26h ago).
	*now = t0.Add(26 * time.Hour)
	assertLine("26h_found", alphaRoom, ExitOK, "xs: last complete collect: "+t0.Local().Format("01-02 15:04")+" (26h ago). Run xs collect to see why.")
	assertLine("26h_empty", emptyRoom, ExitFail, "xs: last complete collect: "+t0.Local().Format("01-02 15:04")+" (26h ago). Run xs collect to see why.")

	// Future time counts as 0m ago.
	*now = t0.Add(-10 * time.Minute)
	assertLine("future", alphaRoom, ExitOK, "xs: collected "+t0.Local().Format("15:04")+" (0m ago)")

	// --json carries RFC 3339 collected time.
	t.Chdir(alphaRoom)
	code, out, _ = runRecent(ctx, "--json")
	if code != ExitOK {
		t.Fatalf("saved json exit = %d, want 0", code)
	}
	raw = nil
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["collected"] != t0.Format(time.RFC3339) {
		t.Errorf("saved json collected = %v, want %q", raw["collected"], t0.Format(time.RFC3339))
	}

	// Damaged collected file counts as never.
	if err := os.WriteFile(filepath.Join(dataDir, collectedFile), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertLine("damaged", alphaRoom, ExitOK, "xs: never collected completely. Run xs collect.")
}
