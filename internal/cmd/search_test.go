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
	"unicode/utf8"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/rooms"
	"xs/internal/search"
	"xs/internal/testkit"
)

func searchRun(ctx context.Context, args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	code := Search(ctx, IO{Out: &out, Err: &errBuf}, args)
	return code, out.String(), errBuf.String()
}

func searchWriteHome(t *testing.T, home string, sessions []core.Session) {
	t.Helper()
	ctx := context.Background()
	dataDir := filepath.Join(home, ".local", "share", "xs")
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
	for _, s := range sessions {
		if err := db.WriteSession(ctx, held, s); err != nil {
			t.Fatalf("write session %s: %v", s.ID, err)
		}
	}
}

func searchWriteSettings(t *testing.T, home string, sources []map[string]any) {
	t.Helper()
	dir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir settings dir: %v", err)
	}
	data, err := json.MarshalIndent(map[string]any{"sources": sources}, "", "  ")
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
}

func searchMkRoom(t *testing.T, base, name string, noscan bool) string {
	t.Helper()
	p := filepath.Join(base, name)
	if err := os.MkdirAll(filepath.Join(p, ".git"), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if noscan {
		if err := os.WriteFile(filepath.Join(p, ".xs-leave-out"), nil, 0o600); err != nil {
			t.Fatalf("write .xs-leave-out: %v", err)
		}
	}
	r, err := rooms.Resolve(p, nil)
	if err != nil {
		t.Fatalf("rooms.Resolve %s: %v", p, err)
	}
	return r
}

func searchSetHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
}

func TestSearchCommand(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	beta := searchMkRoom(t, base, "beta", false)
	gamma := searchMkRoom(t, base, "gamma", false)
	empty := searchMkRoom(t, base, "empty", false)

	// Without an index: usage errors exit 2, valid word exits 1 with xs setup.
	if code, _, _ := searchRun(ctx, "-h"); code != ExitOK {
		t.Errorf("-h exit = %d, want %d", code, ExitOK)
	}
	noIdxEmptyCode, noIdxEmptyOut, noIdxEmptyErr := searchRun(ctx)
	noIdxDotsCode, noIdxDotsOut, noIdxDotsErr := searchRun(ctx, "...")
	if noIdxEmptyCode != ExitUsage || noIdxDotsCode != ExitUsage {
		t.Errorf("no-index usage codes = (%d, %d), want 2", noIdxEmptyCode, noIdxDotsCode)
	}
	if code, _, _ := searchRun(ctx, "--limit", "0", "hi"); code != ExitUsage {
		t.Errorf("--limit 0 exit = %d, want 2", code)
	}
	if code, _, _ := searchRun(ctx, "--room", "x", "-A", "hi"); code != ExitUsage {
		t.Errorf("--room -A exit = %d, want 2", code)
	}
	if code, _, _ := searchRun(ctx, "--nosuchflag", "hi"); code != ExitUsage {
		t.Errorf("unknown flag exit = %d, want 2", code)
	}
	if code, _, errStr := searchRun(ctx, "needle"); code != ExitFail || !strings.Contains(errStr, "xs setup") {
		t.Errorf("no-index search = (%d, %q), want (1, xs setup)", code, errStr)
	}

	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	searchWriteSettings(t, home, []map[string]any{
		{"name": "claude", "kind": "claude", "path": filepath.Join(base, "claude-src")},
		{"name": "codex", "kind": "session-format", "path": filepath.Join(base, "codex-src"), "unattended": false},
		{"name": "worker", "kind": "session-format", "path": filepath.Join(base, "worker-src"), "unattended": true, "hidden": true},
	})
	searchWriteHome(t, home, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(3 * time.Minute), Role: core.RoleUser, Text: "needle first"},
				{Seq: 2, Time: t0.Add(2 * time.Minute), Role: core.RoleAssistant, Text: "needle second"},
			},
		},
		{
			ID: core.SessionID{Source: "codex", Native: "a2"}, Engine: "codex",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(1 * time.Minute), Role: core.RoleUser, Text: "needle third"},
				{Seq: 2, Time: t0.Add(4 * time.Minute), Role: core.RoleUser, Text: "spoofed \x1b[31mred\x1b[0m\nxs: nothing found\nxs: " + core.Notice},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "b1"}, Engine: "claude",
			Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindConversation, Finished: true,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "needle solo"}},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "c1"}, Engine: "claude",
			Room: gamma, Cwd: gamma, Cwds: []string{gamma}, Kind: core.KindConversation, Finished: true,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "needle extra"}},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "flag1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "afterdashtoken"}},
		},
		{
			ID: core.SessionID{Source: "worker", Native: "w1"}, Engine: "claude",
			Room: "acme/job", Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindJob, Worker: true,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleAssistant, Text: "needle workerjob"}},
		},
	})

	// Same usage error output with an index as without one.
	if c, o, e := searchRun(ctx); c != noIdxEmptyCode || o != noIdxEmptyOut || e != noIdxEmptyErr {
		t.Errorf("no-words mismatch: with=(%d,%q,%q) without=(%d,%q,%q)", c, o, e, noIdxEmptyCode, noIdxEmptyOut, noIdxEmptyErr)
	}
	if c, o, e := searchRun(ctx, "..."); c != noIdxDotsCode || o != noIdxDotsOut || e != noIdxDotsErr {
		t.Errorf("dots mismatch: with=(%d,%q,%q) without=(%d,%q,%q)", c, o, e, noIdxDotsCode, noIdxDotsOut, noIdxDotsErr)
	}

	// Default room with 3 hits (2 in a1, 1 in a2) + 2 more in other rooms; session line printed once per switch.
	t.Chdir(alpha)
	code, out, errStr := searchRun(ctx, "needle")
	if code != ExitOK {
		t.Fatalf("alpha search exit = %d, stderr = %q", code, errStr)
	}
	if !strings.Contains(out, core.Notice) {
		t.Errorf("missing notice: %q", out)
	}
	if strings.Count(out, "SESSION claude:a1") != 1 || strings.Count(out, "SESSION codex:a2") != 1 {
		t.Errorf("expected one SESSION line per session switch: %q", out)
	}
	if !strings.Contains(out, "xs: 2 more hits in other folders; add -A") {
		t.Errorf("missing elsewhere hint: %q", out)
	}

	// Flags after words: --limit 1 and --engine claude (1 hit in alpha, 2 more hits elsewhere).
	code, out, _ = searchRun(ctx, "needle", "--limit", "1", "--engine", "claude")
	if code != ExitOK || !strings.Contains(out, "xs: 1 of 2 hits shown; --limit shows more") || !strings.Contains(out, "xs: 2 more hits in other folders; add -A") {
		t.Errorf("flags after words = (%d, %q)", code, out)
	}
	// Singular hit + --folder hint.
	code, out, _ = searchRun(ctx, "solo", "--folder", "alpha")
	if code != ExitFail || !strings.Contains(out, "xs: nothing here, 1 hit in other folders; use -A instead of --folder") {
		t.Errorf("singular nothing-here --folder = (%d, %q)", code, out)
	}
	code, out, _ = searchRun(ctx, "needle", "--room", "beta")
	if code != ExitOK || !strings.Contains(out, "xs: 4 more hits in other folders; use -A instead of --folder") {
		t.Errorf("more-hits --room = (%d, %q)", code, out)
	}
	code, out, _ = searchRun(ctx, "solo", "--room", "beta")
	if code != ExitOK || strings.Contains(out, "other folders") {
		t.Errorf("solo in beta = (%d, %q)", code, out)
	}
	// Singular "1 hit" with --room on a known folder with no matches here.
	code, out, _ = searchRun(ctx, "extra", "--room", "alpha")
	if code != ExitFail || !strings.Contains(out, "xs: nothing here, 1 hit in other folders; use -A instead of --folder") {
		t.Errorf("extra --room alpha = (%d, %q)", code, out)
	}
	// Singular "1 more hit" with hits here: search "needle" with --until/none -> use two rooms with "solo".
	t.Chdir(empty)
	code, out, _ = searchRun(ctx, "solo")
	if code != ExitFail || !strings.Contains(out, "xs: nothing here, 1 hit in other folders; add -A") {
		t.Errorf("singular nothing-here default room = (%d, %q)", code, out)
	}
	code, out, _ = searchRun(ctx, "needle")
	if code != ExitFail || !strings.Contains(out, "xs: nothing here, 5 hits in other folders; add -A") {
		t.Errorf("plural nothing-here default room = (%d, %q)", code, out)
	}
	// --json still prints payload when nothing here (exit 1).
	code, out, _ = searchRun(ctx, "needle", "--json")
	if code != ExitFail {
		t.Errorf("empty json exit = %d, want 1", code)
	}
	var res search.FindResult
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Notice != core.Notice || len(res.Hits) != 0 || res.Elsewhere != 5 {
		t.Errorf("empty json payload = %q (err=%v, res=%+v)", out, err, res)
	}
	// Nothing anywhere.
	code, out, _ = searchRun(ctx, "nowheretoken")
	if code != ExitFail || !strings.Contains(out, "xs: nothing found") {
		t.Errorf("nothing found = (%d, %q)", code, out)
	}
	// Word after "--".
	t.Chdir(alpha)
	code, out, _ = searchRun(ctx, "--", "afterdashtoken")
	if code != ExitOK || !strings.Contains(out, "afterdashtoken") {
		t.Errorf("word after -- = (%d, %q)", code, out)
	}
	// Untrusted text safety: escape removed and spoofed notice lines prefixed with "  | ".
	code, out, _ = searchRun(ctx, "spoofed")
	if code != ExitOK || strings.Contains(out, "\x1b") {
		t.Errorf("spoofed text = (%d, %q)", code, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "xs: nothing found") {
			t.Errorf("spoofed line appeared at column 0: %q", out)
		}
	}
	if strings.Count(out, core.Notice) < 2 || !strings.Contains(out, "  | xs: nothing found") {
		t.Errorf("expected spoofed lines to be framed with prefix: %q", out)
	}
	code, out, _ = searchRun(ctx, "spoofed", "--json")
	if code != ExitOK || strings.Contains(out, "\x1b") {
		t.Errorf("spoofed json = (%d, %q)", code, out)
	}
	// Workers marked unattended in text and --json (with unattended and worker side by side).
	code, out, _ = searchRun(ctx, "-W", "workerjob")
	if code != ExitOK || !strings.Contains(out, "[unattended]") {
		t.Errorf("worker text = (%d, %q)", code, out)
	}
	code, out, _ = searchRun(ctx, "-W", "--json", "workerjob")
	if code != ExitOK || !strings.Contains(out, `"untrusted": true`) || !strings.Contains(out, `"unattended": true`) || !strings.Contains(out, `"worker": true`) {
		t.Errorf("worker json = (%d, %q)", code, out)
	}
}

func TestSearchCommandSingularMoreHit(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	beta := searchMkRoom(t, base, "beta", false)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	searchWriteHome(t, home, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "onemoretoken a"}},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "b1"}, Engine: "claude",
			Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "onemoretoken b"}},
		},
	})
	t.Chdir(alpha)
	if code, out, _ := searchRun(ctx, "onemoretoken"); code != ExitOK || !strings.Contains(out, "xs: 1 more hit in other folders; add -A") {
		t.Errorf("singular more hit default = (%d, %q)", code, out)
	}
	if code, out, _ := searchRun(ctx, "onemoretoken", "--room", "alpha"); code != ExitOK || !strings.Contains(out, "xs: 1 more hit in other folders; use -A instead of --folder") {
		t.Errorf("singular more hit --room = (%d, %q)", code, out)
	}
}

func TestSearchLeftOutRoomPrivacy(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	empty := searchMkRoom(t, base, "empty", false)
	secret := searchMkRoom(t, base, "secretvault", true)

	const (
		secretName  = "secretvault"
		secretPart  = "retva"
		secretTitle = "SecretVaultTitle"
		secretText  = "privateturnbody"
	)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	cleanSessions := []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Minute),
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "commonterm in alpha"}},
		},
	}
	withSecret := append(append([]core.Session(nil), cleanSessions...), core.Session{
		ID: core.SessionID{Source: "claude", Native: "sec1"}, Engine: "claude",
		Room: secret, Cwd: secret, Cwds: []string{secret}, Title: secretTitle, Kind: core.KindConversation, Finished: true,
		Started: t0, Ended: t0.Add(2 * time.Minute),
		Turns: []core.Turn{{Seq: 1, Time: t0.Add(time.Minute), Role: core.RoleUser, Text: "commonterm " + secretText}},
	})

	homeWith := t.TempDir()
	homeWithout := t.TempDir()
	searchWriteHome(t, homeWith, withSecret)
	searchWriteHome(t, homeWithout, cleanSessions)

	cases := []struct {
		name      string
		cwd       string
		args      []string
		typedName bool
	}{
		{"all_text", empty, []string{"-A", "commonterm"}, false},
		{"all_json", empty, []string{"-A", "--json", "commonterm"}, false},
		{"from_empty_text", empty, []string{"commonterm"}, false},
		{"from_empty_json", empty, []string{"--json", "commonterm"}, false},
		{"from_alpha_text", alpha, []string{"commonterm"}, false},
		{"from_alpha_json", alpha, []string{"--json", "commonterm"}, false},
		{"room_full_path_text", empty, []string{"--room", secret, "commonterm"}, true},
		{"room_full_path_json", empty, []string{"--room", secret, "--json", "commonterm"}, true},
		{"room_bare_name_text", empty, []string{"--room", secretName, "commonterm"}, true},
		{"room_bare_name_json", empty, []string{"--room", secretName, "--json", "commonterm"}, true},
		{"room_partial_text", empty, []string{"--room", secretPart, "commonterm"}, false},
		{"room_partial_json", empty, []string{"--room", secretPart, "--json", "commonterm"}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.cwd)
			searchSetHome(t, homeWith)
			cWith, oWith, eWith := searchRun(ctx, tc.args...)
			searchSetHome(t, homeWithout)
			cNone, oNone, eNone := searchRun(ctx, tc.args...)

			if cWith != cNone || oWith != oNone || eWith != eNone {
				t.Fatalf("mismatch:\nwith:    (%d, %q, %q)\nwithout: (%d, %q, %q)", cWith, oWith, eWith, cNone, oNone, eNone)
			}
			all := oWith + eWith
			if strings.Contains(all, secretTitle) || strings.Contains(all, secretText) {
				t.Errorf("leaked title or turn text: %q", all)
			}
			if !tc.typedName && strings.Contains(all, secretName) {
				t.Errorf("leaked room name: %q", all)
			}
		})
	}
}

func TestSearchKindRoleToolSession(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	beta := searchMkRoom(t, base, "beta", false)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	searchWriteSettings(t, home, []map[string]any{
		{"name": "claude", "kind": "claude", "path": filepath.Join(base, "claude-src")},
		{"name": "codex", "kind": "session-format", "path": filepath.Join(base, "codex-src"), "unattended": false},
	})
	searchWriteHome(t, home, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "conv-1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(1 * time.Minute), Role: core.RoleUser, Text: "quadtok user"},
				{Seq: 2, Time: t0.Add(2 * time.Minute), Role: core.RoleAssistant, Text: "quadtok assistant"},
				{Seq: 3, Time: t0.Add(3 * time.Minute), Role: core.RoleToolCall, Tool: "Bash", Text: "quadtok call"},
				{Seq: 4, Time: t0.Add(4 * time.Minute), Role: core.RoleToolResult, Tool: "Bash", Text: "quadtok result"},
				{Seq: 5, Time: t0.Add(5 * time.Minute), Role: core.RoleSystem, Text: "quadtok system"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "job-1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindJob, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(6 * time.Minute), Role: core.RoleToolCall, Tool: "Read", Text: "quadtok jobcall"},
				{Seq: 2, Time: t0.Add(7 * time.Minute), Role: core.RoleToolResult, Tool: "Read", Text: "quadtok jobres"},
			},
		},
		{
			ID: core.SessionID{Source: "codex", Native: "sub-1"}, Engine: "codex",
			Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindSubagent, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: t0.Add(8 * time.Minute), Role: core.RoleUser, Text: "quadtok betauser"},
				{Seq: 2, Time: t0.Add(9 * time.Minute), Role: core.RoleAssistant, Text: "quadtok betaasst"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "s%1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{{Seq: 1, Time: t0.Add(10 * time.Minute), Role: core.RoleUser, Text: "quadtok pct"}},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "s_1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{{Seq: 1, Time: t0.Add(11 * time.Minute), Role: core.RoleUser, Text: "quadtok under"}},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "sx1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Hour),
			Turns: []core.Turn{{Seq: 1, Time: t0.Add(12 * time.Minute), Role: core.RoleUser, Text: "quadtok plain"}},
		},
	})

	t.Chdir(alpha)

	// Help names all four options and valid kind/role values on stdout.
	code, helpOut, helpErr := searchRun(ctx, "-h")
	if code != ExitOK || helpErr != "" {
		t.Fatalf("search -h exit = %d, stderr = %q, want 0 and empty stderr", code, helpErr)
	}
	for _, want := range []string{"--kind", "--role", "--tool", "--session", "conversation", "job", "subagent", "user", "assistant", "tool_call", "tool_result", "system", "--role, --tool, --session, --since or --until"} {
		if !strings.Contains(helpOut, want) {
			t.Errorf("search -h missing %q:\n%s", want, helpOut)
		}
	}
	if strings.Contains(helpOut, "harness") {
		t.Errorf("search -h unexpectedly mentions harness:\n%s", helpOut)
	}

	// Filter flag without words lists matching newest turns.
	if code, out, errStr := searchRun(ctx, "--role", "user"); code != ExitOK || !strings.Contains(out, "quadtok user") {
		t.Errorf("search --role user without words = (%d, %q, %q), want exit 0 with user hit", code, out, errStr)
	}

	// Unknown kind and role exit 2 and list every valid value.
	code, _, errStr := searchRun(ctx, "-A", "--kind", "bogus", "quadtok")
	if code != ExitUsage {
		t.Errorf("unknown kind exit = %d, want 2", code)
	}
	for _, k := range []string{"conversation", "job", "subagent"} {
		if !strings.Contains(errStr, k) {
			t.Errorf("unknown kind error %q missing %q", errStr, k)
		}
	}
	code, _, errStr = searchRun(ctx, "-A", "--role", "bogus", "quadtok")
	if code != ExitUsage {
		t.Errorf("unknown role exit = %d, want 2", code)
	}
	for _, r := range []string{"user", "assistant", "tool_call", "tool_result", "system"} {
		if !strings.Contains(errStr, r) {
			t.Errorf("unknown role error %q missing %q", errStr, r)
		}
	}
	if strings.Contains(errStr, "harness") {
		t.Errorf("unknown role error %q unexpectedly mentions harness", errStr)
	}

	// Empty and whitespace values exit 2 for each option.
	for _, args := range [][]string{
		{"--kind=", "quadtok"},
		{"--kind", " ", "quadtok"},
		{"--role=", "quadtok"},
		{"--role", " ", "quadtok"},
		{"--tool=", "quadtok"},
		{"--tool", " ", "quadtok"},
		{"--session=", "quadtok"},
		{"--session", " ", "quadtok"},
	} {
		if code, _, _ := searchRun(ctx, args...); code != ExitUsage {
			t.Errorf("search %v exit = %d, want 2", args, code)
		}
	}

	// Each option alone narrows results properly (including full ID, prefix of full ID,
	// prefix without source, and %/_ literals).
	runJSON := func(args ...string) search.FindResult {
		t.Helper()
		c, o, e := searchRun(ctx, append([]string{"-A", "--json"}, args...)...)
		if c != ExitOK {
			t.Fatalf("search %v exit = %d, stderr = %q", args, c, e)
		}
		var res search.FindResult
		if err := json.Unmarshal([]byte(o), &res); err != nil {
			t.Fatalf("unmarshal %v: %v\nbody=%s", args, err, o)
		}
		return res
	}

	if r := runJSON("--kind", "job", "quadtok"); r.Total != 2 || r.Hits[0].Session.ID.String() != "claude:job-1" {
		t.Errorf("--kind job got %+v", r)
	}
	if r := runJSON("--kind", "subagent", "quadtok"); r.Total != 2 || r.Hits[0].Session.ID.String() != "codex:sub-1" {
		t.Errorf("--kind subagent got %+v", r)
	}
	if r := runJSON("--role", "tool_result", "quadtok"); r.Total != 2 {
		t.Errorf("--role tool_result total = %d, want 2", r.Total)
	}
	for _, roleArg := range []string{"system", "harness"} {
		r := runJSON("--role", roleArg, "quadtok")
		if r.Total != 1 || r.Hits[0].Role != core.RoleSystem || r.Hits[0].Seq != 5 {
			t.Errorf("--role %s with words got %+v, want 1 system hit at seq 5", roleArg, r)
		}
		rw := runJSON("--role", roleArg)
		if rw.Total != 1 || rw.Hits[0].Role != core.RoleSystem || rw.Hits[0].Seq != 5 {
			t.Errorf("--role %s without words got %+v, want 1 system hit at seq 5", roleArg, rw)
		}
	}
	if r := runJSON("--tool", "bAsH", "quadtok"); r.Total != 2 {
		t.Errorf("--tool bAsH total = %d, want 2", r.Total)
	}
	if r := runJSON("--session", "codex:sub-1", "quadtok"); r.Total != 2 || r.Hits[0].Session.ID.String() != "codex:sub-1" {
		t.Errorf("--session full id got %+v", r)
	}
	if r := runJSON("--session", "codex:su", "quadtok"); r.Total != 2 || r.Hits[0].Session.ID.String() != "codex:sub-1" {
		t.Errorf("--session full prefix got %+v", r)
	}
	if r := runJSON("--session", "job-", "quadtok"); r.Total != 2 || r.Hits[0].Session.ID.String() != "claude:job-1" {
		t.Errorf("--session native prefix got %+v", r)
	}
	if r := runJSON("--session", "s%", "quadtok"); r.Total != 1 || r.Hits[0].Session.ID.String() != "claude:s%1" {
		t.Errorf("--session s%% got %+v", r)
	}
	if r := runJSON("--session", "s_", "quadtok"); r.Total != 1 || r.Hits[0].Session.ID.String() != "claude:s_1" {
		t.Errorf("--session s_ got %+v", r)
	}

	// All four options together with --json return exactly one hit.
	combined := runJSON("--kind", "conversation", "--role", "tool_result", "--tool", "bash", "--session", "conv-", "quadtok")
	if combined.Total != 1 || len(combined.Hits) != 1 || combined.Hits[0].Session.ID.String() != "claude:conv-1" || combined.Hits[0].Seq != 4 {
		t.Errorf("combined four options got %+v", combined)
	}

	// --room with --role user counts only user hits in other folders (text and --json).
	code, out, errStr := searchRun(ctx, "--room", "alpha", "--role", "user", "quadtok")
	if code != ExitOK || !strings.Contains(out, "xs: 1 more hit in other folders; use -A instead of --folder") {
		t.Errorf("--room alpha --role user text = (%d, %q, %q)", code, out, errStr)
	}
	code, out, errStr = searchRun(ctx, "--room", "alpha", "--role", "user", "--json", "quadtok")
	if code != ExitOK {
		t.Fatalf("--room alpha --role user --json exit = %d, stderr = %q", code, errStr)
	}
	var roomRes search.FindResult
	if err := json.Unmarshal([]byte(out), &roomRes); err != nil {
		t.Fatalf("unmarshal roomRes: %v", err)
	}
	if roomRes.Total != 4 || roomRes.Elsewhere != 1 {
		t.Errorf("--room alpha --role user json Total=%d Elsewhere=%d, want 4 and 1", roomRes.Total, roomRes.Elsewhere)
	}
}

func TestSearchCollectedLineAndJSON(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	t0 := time.Date(2026, 12, 24, 11, 28, 0, 0, time.UTC)
	searchWriteHome(t, home, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "s1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "freshnessword"}},
		},
	})
	t.Chdir(alpha)
	now := withFakeClock(t, t0.Add(3*time.Minute))

	assertLine := func(label string, args []string, wantCode int, wantLine string) {
		t.Helper()
		code, out, errStr := searchRun(ctx, args...)
		if code != wantCode {
			t.Fatalf("%s exit = %d, want %d (stderr=%q)", label, code, wantCode, errStr)
		}
		lines := strings.Split(out, "\n")
		if len(lines) < 2 || lines[0] != "xs: "+core.Notice || lines[1] != wantLine {
			t.Errorf("%s first two lines = %q, want notice then %q", label, lines[:min(len(lines), 2)], wantLine)
		}
	}

	// Never collected (found and not found).
	assertLine("never_found", []string{"freshnessword"}, ExitOK, "xs: never collected completely. Run xs collect.")
	assertLine("never_missing", []string{"nosuchword"}, ExitFail, "xs: never collected completely. Run xs collect.")

	// --json when never collected has "collected": "" and no details/gone.
	code, out, _ := searchRun(ctx, "--json", "freshnessword")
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
	assertLine("3m_found", []string{"freshnessword"}, ExitOK, "xs: collected "+t0.Local().Format("15:04")+" (3m ago)")
	assertLine("3m_missing", []string{"nosuchword"}, ExitFail, "xs: collected "+t0.Local().Format("15:04")+" (3m ago)")

	// Exactly 1 hour.
	*now = t0.Add(time.Hour)
	assertLine("exact_1h", []string{"freshnessword"}, ExitOK, "xs: collected "+t0.Local().Format("15:04")+" (60m ago)")

	// Older than 1 hour (26h ago).
	*now = t0.Add(26 * time.Hour)
	assertLine("26h_found", []string{"freshnessword"}, ExitOK, "xs: last complete collect: "+t0.Local().Format("01-02 15:04")+" (26h ago). Run xs collect to see why.")
	assertLine("26h_missing", []string{"nosuchword"}, ExitFail, "xs: last complete collect: "+t0.Local().Format("01-02 15:04")+" (26h ago). Run xs collect to see why.")

	// Future time counts as 0m ago.
	*now = t0.Add(-10 * time.Minute)
	assertLine("future", []string{"freshnessword"}, ExitOK, "xs: collected "+t0.Local().Format("15:04")+" (0m ago)")

	// --json carries RFC 3339 collected time.
	code, out, _ = searchRun(ctx, "--json", "freshnessword")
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
	assertLine("damaged", []string{"freshnessword"}, ExitOK, "xs: never collected completely. Run xs collect.")
}

func TestSearchNoWords(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	beta := searchMkRoom(t, base, "beta", false)
	secret := searchMkRoom(t, base, "secretvault", true)

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	origFilterNow := filterNow
	filterNow = func() time.Time { return now }
	t.Cleanup(func() { filterNow = origFilterNow })

	longJP := strings.Repeat("検索結果テスト", 40) // 280 runes
	cleanSessions := []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "u-recent"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: now.Add(-48 * time.Hour), Ended: now.Add(-1 * time.Hour),
			Turns: []core.Turn{
				{Seq: 1, Time: now.Add(-1 * time.Hour), Role: core.RoleUser, Text: "newest user"},
				{Seq: 2, Time: now.Add(-2 * time.Hour), Role: core.RoleAssistant, Text: "recent assistant"},
				{Seq: 3, Time: now.Add(-10 * time.Hour), Role: core.RoleUser, Text: longJP},
				{Seq: 4, Time: now.Add(-24 * time.Hour), Role: core.RoleToolCall, Tool: "Bash", Text: "recent tool call"},
				{Seq: 5, Time: now.Add(-4 * 24 * time.Hour), Role: core.RoleUser, Text: "old user 4d ago"},
			},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "u-beta"}, Engine: "claude",
			Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindConversation, Finished: true,
			Started: now.Add(-6 * time.Hour), Ended: now.Add(-30 * time.Minute),
			Turns: []core.Turn{
				{Seq: 1, Time: now.Add(-30 * time.Minute), Role: core.RoleUser, Text: "beta recent user"},
				{Seq: 2, Time: now.Add(-5 * 24 * time.Hour), Role: core.RoleUser, Text: "beta old user"},
			},
		},
	}
	withSecret := append(append([]core.Session(nil), cleanSessions...), core.Session{
		ID: core.SessionID{Source: "claude", Native: "sec1"}, Engine: "claude",
		Room: secret, Cwd: secret, Cwds: []string{secret}, Title: "SecretTitle", Kind: core.KindConversation, Finished: true,
		Started: now.Add(-10 * time.Minute), Ended: now.Add(-5 * time.Minute),
		Turns: []core.Turn{
			{Seq: 1, Time: now.Add(-5 * time.Minute), Role: core.RoleUser, Text: "secret recent user"},
		},
	})

	homeWith := testkit.Env(t)
	searchWriteHome(t, homeWith, withSecret)
	homeWithout := t.TempDir()
	searchWriteHome(t, homeWithout, cleanSessions)

	t.Chdir(alpha)

	// Usage errors exit 2.
	code, _, errStr := searchRun(ctx)
	if code != ExitUsage {
		t.Errorf("no words no filter exit = %d, want 2", code)
	}
	for _, want := range []string{"--role", "--tool", "--session", "--since", "--until"} {
		if !strings.Contains(errStr, want) {
			t.Errorf("no-words error %q missing %q", errStr, want)
		}
	}
	for _, args := range [][]string{
		{"--room", "alpha"},
		{"-A"},
		{"--engine", "claude"},
		{"--kind", "conversation"},
		{"-W"},
		{"---"},
		{"--", "---"},
		{"--role", "user", "--", "---"},
	} {
		if c, _, e := searchRun(ctx, args...); c != ExitUsage {
			t.Errorf("search %v exit = %d, want 2 (stderr=%q)", args, c, e)
		}
	}

	// --role user --since 3d without words: only user turns in last 3 days, newest first, --limit holds.
	code, out, errStr := searchRun(ctx, "-A", "--role", "user", "--since", "3d", "--json")
	if code != ExitOK {
		t.Fatalf("-A --role user --since 3d --json exit = %d, stderr = %q", code, errStr)
	}
	var allRes search.FindResult
	if err := json.Unmarshal([]byte(out), &allRes); err != nil {
		t.Fatalf("unmarshal allRes: %v", err)
	}
	if allRes.Total != 3 || len(allRes.Hits) != 3 {
		t.Fatalf("got Total=%d len(Hits)=%d, want 3", allRes.Total, len(allRes.Hits))
	}
	wantOrder := []string{"beta recent user", "newest user", longJP}
	for i, h := range allRes.Hits {
		if h.Role != core.RoleUser {
			t.Errorf("hit %d role = %q, want user", i, h.Role)
		}
		if i < 2 && h.Snippet != wantOrder[i] {
			t.Errorf("hit %d snippet = %q, want %q", i, h.Snippet, wantOrder[i])
		}
	}
	jpSnip := allRes.Hits[2].Snippet
	if !utf8.ValidString(jpSnip) || utf8.RuneCountInString(jpSnip) > 200 || !strings.HasSuffix(jpSnip, "…") {
		t.Errorf("JP snippet invalid: valid=%v runes=%d snippet=%q", utf8.ValidString(jpSnip), utf8.RuneCountInString(jpSnip), jpSnip)
	}

	// --limit holds in text and JSON.
	code, out, errStr = searchRun(ctx, "-A", "--role", "user", "--since", "3d", "--limit", "2")
	if code != ExitOK {
		t.Fatalf("limit text exit = %d, stderr = %q", code, errStr)
	}
	if !strings.Contains(out, "xs: 2 of 3 hits shown; --limit shows more") || strings.Contains(out, "old user") || strings.Contains(out, "secret recent user") {
		t.Errorf("unexpected limited text output:\n%s", out)
	}
	code, out, errStr = searchRun(ctx, "-A", "--role", "user", "--since", "3d", "--limit", "2", "--json")
	if code != ExitOK {
		t.Fatalf("limit json exit = %d, stderr = %q", code, errStr)
	}
	var limRes search.FindResult
	if err := json.Unmarshal([]byte(out), &limRes); err != nil {
		t.Fatalf("unmarshal limRes: %v", err)
	}
	if len(limRes.Hits) != 2 || limRes.Total != 3 {
		t.Errorf("limit json len=%d Total=%d, want 2 and 3", len(limRes.Hits), limRes.Total)
	}

	// Left-out session turns are neither listed nor counted in Total or Elsewhere (with vs without).
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"all_text", []string{"-A", "--role", "user", "--since", "3d"}},
		{"all_json", []string{"-A", "--role", "user", "--since", "3d", "--json"}},
		{"room_alpha_text", []string{"--role", "user", "--since", "3d"}},
		{"room_alpha_json", []string{"--role", "user", "--since", "3d", "--json"}},
	} {
		t.Run("leftout_"+tc.name, func(t *testing.T) {
			searchSetHome(t, homeWith)
			cWith, oWith, eWith := searchRun(ctx, tc.args...)
			searchSetHome(t, homeWithout)
			cNone, oNone, eNone := searchRun(ctx, tc.args...)
			if cWith != cNone || oWith != oNone || eWith != eNone {
				t.Fatalf("mismatch:\nwith:    (%d, %q, %q)\nwithout: (%d, %q, %q)", cWith, oWith, eWith, cNone, oNone, eNone)
			}
			if strings.Contains(oWith, "secret recent user") || strings.Contains(oWith, "secretvault") || strings.Contains(oWith, "SecretTitle") {
				t.Errorf("leaked left-out session: %q", oWith)
			}
		})
	}
	searchSetHome(t, homeWith)

	// Each of the 5 filters alone works without words.
	for _, args := range [][]string{
		{"--role", "user"},
		{"--tool", "Bash"},
		{"--session", "u-recent"},
		{"--since", "3d"},
		{"--until", "3d"},
	} {
		if c, _, e := searchRun(ctx, args...); c != ExitOK {
			t.Errorf("search %v exit = %d, want 0 (stderr=%q)", args, c, e)
		}
	}
}

func TestSearchEmptyWorkerHint(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	searchWriteHome(t, home, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Minute),
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "ordinary word"}},
		},
	})
	t.Chdir(alpha)

	const (
		missingWord = "nowheretoken"
		wantWorker  = `xs: nothing found; -W searches only sources with "unattended": true in the settings`
		wantPlain   = "xs: nothing found. Try fewer words, or the start of one with a star: xs -A 'nowh*'"
	)

	hasLine := func(out, want string) bool {
		for _, line := range strings.Split(out, "\n") {
			if line == want {
				return true
			}
		}
		return false
	}

	for _, flagName := range []string{"-W", "--worker"} {
		code, out, errStr := searchRun(ctx, flagName, missingWord)
		if code != ExitFail {
			t.Errorf("%s exit = %d, want %d (stderr=%q)", flagName, code, ExitFail, errStr)
		}
		if !hasLine(out, wantWorker) {
			t.Errorf("%s output missing line %q:\n%s", flagName, wantWorker, out)
		}
		if !hasLine(out, "xs: "+core.Notice) {
			t.Errorf("%s output missing notice:\n%s", flagName, out)
		}
		if !strings.Contains(out, "xs: never collected completely. Run xs collect.") {
			t.Errorf("%s output missing collected line:\n%s", flagName, out)
		}
	}

	code, out, errStr := searchRun(ctx, missingWord)
	if code != ExitFail {
		t.Errorf("plain exit = %d, want %d (stderr=%q)", code, ExitFail, errStr)
	}
	if !hasLine(out, wantPlain) {
		t.Errorf("plain output missing exact line %q:\n%s", wantPlain, out)
	}
	if strings.Contains(out, "-W searches only") {
		t.Errorf("plain output unexpectedly contained worker hint:\n%s", out)
	}

	code, out, errStr = searchRun(ctx, "-W", "--json", missingWord)
	if code != ExitFail {
		t.Errorf("-W --json exit = %d, want %d (stderr=%q)", code, ExitFail, errStr)
	}
	if strings.Contains(out, "-W searches only") {
		t.Errorf("-W --json output unexpectedly contained text hint:\n%s", out)
	}
	var res search.FindResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("unmarshal -W --json: %v\nbody=%s", err, out)
	}
	if res.Notice != core.Notice || len(res.Hits) != 0 {
		t.Errorf("-W --json got Notice=%q Hits=%d, want notice and 0 hits", res.Notice, len(res.Hits))
	}
}

func TestSearchNothingFoundHint(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	searchWriteHome(t, home, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "a1"}, Engine: "claude",
			Room: alpha, Cwd: alpha, Cwds: []string{alpha}, Kind: core.KindConversation, Finished: true,
			Started: t0, Ended: t0.Add(time.Minute),
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "ordinary word"}},
		},
	})
	t.Chdir(alpha)

	hasLine := func(out, want string) bool {
		for _, line := range strings.Split(out, "\n") {
			if line == want {
				return true
			}
		}
		return false
	}

	const baseHint = "xs: nothing found. Try fewer words, or the start of one with a star"

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "meshvibe_default_room",
			args: []string{"meshvibe"},
			want: baseHint + ": xs -A 'mesh*'",
		},
		{
			name: "meshvibe_all_rooms",
			args: []string{"-A", "meshvibe"},
			want: baseHint + ": xs -A 'mesh*'",
		},
		{
			name: "three_letter_word",
			args: []string{"xyz"},
			want: baseHint + ": xs -A 'xyz*'",
		},
		{
			name: "skips_short_and_operator_for_valid_word",
			args: []string{"ab", "OR", "meshvibe"},
			want: baseHint + ": xs -A 'mesh*'",
		},
		{
			name: "quoted_phrase_no_example",
			args: []string{`"a b"`},
			want: baseHint,
		},
		{
			name: "or_operator_only_word_no_example",
			args: []string{"OR"},
			want: baseHint,
		},
		{
			name: "and_operator_no_example",
			args: []string{"AND"},
			want: baseHint,
		},
		{
			name: "not_operator_no_example",
			args: []string{"NOT"},
			want: baseHint,
		},
		{
			name: "escape_char_no_example",
			args: []string{"mesh\x1b[31mvibe"},
			want: baseHint,
		},
		{
			name: "wordless_filter_keeps_plain",
			args: []string{"--role", "tool_result"},
			want: "xs: nothing found",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errStr := searchRun(ctx, tc.args...)
			if code != ExitFail {
				t.Fatalf("args=%v exit=%d, want %d (err=%q out=%q)", tc.args, code, ExitFail, errStr, out)
			}
			if !hasLine(out, tc.want) {
				t.Errorf("args=%v output missing exact line %q:\n%s", tc.args, tc.want, out)
			}
			if strings.Contains(out, "\x1b") {
				t.Errorf("args=%v output leaked escape char:\n%q", tc.args, out)
			}
		})
	}

	t.Run("json_unchanged", func(t *testing.T) {
		code, out, errStr := searchRun(ctx, "--json", "meshvibe")
		if code != ExitFail {
			t.Fatalf("exit=%d, want %d (err=%q)", code, ExitFail, errStr)
		}
		if strings.Contains(out, "Try fewer words") {
			t.Errorf("json output contained text hint:\n%s", out)
		}
		var res search.FindResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("unmarshal json: %v\nbody=%s", err, out)
		}
		if res.Notice != core.Notice || len(res.Hits) != 0 {
			t.Errorf("json got Notice=%q Hits=%d, want notice and 0 hits", res.Notice, len(res.Hits))
		}
	})
}
