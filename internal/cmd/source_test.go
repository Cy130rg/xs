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
	"xs/internal/search"
	"xs/internal/testkit"
)

func TestFormatHiddenLineAndUnknownSourceSuffix(t *testing.T) {
	cases := []struct {
		name         string
		hidden       []search.HiddenCount
		hasOtherHits bool
		want         string
	}{
		{
			name:         "one_source_one_hit_no_other",
			hidden:       []search.HiddenCount{{Source: "ci", Hits: 1}},
			hasOtherHits: false,
			want:         "xs: 1 hit in hidden sources; add --source ci (1)",
		},
		{
			name:         "one_source_plural_more",
			hidden:       []search.HiddenCount{{Source: "ci", Hits: 3}},
			hasOtherHits: true,
			want:         "xs: 3 more hits in hidden sources; add --source ci (3)",
		},
		{
			name:         "two_sources_no_other",
			hidden:       []search.HiddenCount{{Source: "ci", Hits: 3}, {Source: "quiet", Hits: 2}},
			hasOtherHits: false,
			want:         "xs: 5 hits in hidden sources; add --source ci (3) or --source quiet (2)",
		},
		{
			name: "three_sources_more",
			hidden: []search.HiddenCount{
				{Source: "a", Hits: 1},
				{Source: "b", Hits: 2},
				{Source: "c", Hits: 3},
			},
			hasOtherHits: true,
			want:         "xs: 6 more hits in hidden sources; add --source a (1), --source b (2) or --source c (3)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatHiddenLine(tc.hidden, tc.hasOtherHits); got != tc.want {
				t.Errorf("formatHiddenLine() = %q, want %q", got, tc.want)
			}
		})
	}

	if got, want := unknownSourceSuffix("typo", nil), `; the settings name no source "typo"`; got != want {
		t.Errorf("empty configured = %q, want %q", got, want)
	}
	if got, want := unknownSourceSuffix("ty\x1b[31mpo", []string{"zeta", "claude"}), `; the settings name no source "typo" (they name zeta, claude)`; got != want {
		t.Errorf("sanitized settings order = %q, want %q", got, want)
	}
}

func TestAttendedTitleWithUnattendedLiteralAndJSONFields(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteSessionLine(&buf, core.SessionSummary{
		ID:        core.SessionID{Source: "attended", Native: "s1"},
		Engine:    "claude",
		Title:     "Fix [unattended] check",
		Worker:    false,
		TurnCount: 2,
	}); err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(buf.String())
	if !strings.HasPrefix(line, "SESSION attended:s1 ") {
		t.Fatalf("attended session got unquoted label: %q", line)
	}
	if !strings.Contains(line, `title="Fix [unattended] check"`) {
		t.Fatalf("title not quoted cleanly: %q", line)
	}

	// Attended JSON omits worker, unattended, and untrusted.
	attSum, err := json.Marshal(core.SessionSummary{ID: core.SessionID{Source: "a", Native: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"worker", "unattended", "untrusted"} {
		if strings.Contains(string(attSum), `"`+field+`"`) {
			t.Errorf("attended summary JSON unexpectedly has %q: %s", field, attSum)
		}
	}

	// Unattended Session JSON has worker and unattended side by side.
	wSess, err := json.Marshal(core.Session{ID: core.SessionID{Source: "w", Native: "1"}, Worker: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wSess), `"worker":true,"unattended":true`) {
		t.Errorf("unattended session JSON = %s, want worker and unattended side by side", wSess)
	}
}

func TestSearchHiddenCountLineWithElsewhere(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	alpha := searchMkRoom(t, base, "alpha", false)
	beta := searchMkRoom(t, base, "beta", false)
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	searchWriteSettings(t, home, []map[string]any{
		{"name": "claude", "kind": "claude", "path": filepath.Join(base, "c")},
		{"name": "ci", "kind": "session-format", "path": filepath.Join(base, "ci"), "unattended": true, "hidden": true},
	})
	searchWriteHome(t, home, []core.Session{
		{
			ID: core.SessionID{Source: "claude", Native: "b1"}, Engine: "claude",
			Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "elsewhereword beta1"}},
		},
		{
			ID: core.SessionID{Source: "claude", Native: "b2"}, Engine: "claude",
			Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "elsewhereword beta2"}},
		},
		{
			ID: core.SessionID{Source: "ci", Native: "c1"}, Engine: "example",
			Room: beta, Cwd: beta, Cwds: []string{beta}, Kind: core.KindJob, Worker: true,
			Turns: []core.Turn{{Seq: 1, Time: t0, Role: core.RoleUser, Text: "elsewhereword ci1"}},
		},
	})
	t.Chdir(alpha)
	code, out, errStr := searchRun(ctx, "elsewhereword")
	if code != ExitFail {
		t.Fatalf("exit=%d, want 1 (stderr=%q)", code, errStr)
	}
	wantOther := "xs: nothing here, 2 hits in other folders; add -A"
	wantHidden := "xs: 1 more hit in hidden sources; add --source ci (1)"
	if !strings.Contains(out, wantOther) || !strings.HasSuffix(strings.TrimSpace(out), wantHidden) {
		t.Errorf("unexpected output:\n%s", out)
	}
	// With explicit --folder alpha, ci hit in beta is not counted.
	code, out, _ = searchRun(ctx, "elsewhereword", "--folder", "alpha")
	if code != ExitFail || strings.Contains(out, "hidden sources") {
		t.Errorf("--folder alpha unexpectedly counted hidden hit outside alpha:\n%s", out)
	}
}

func TestOpenIndexLoadsSources(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	createIndexWithVersion(t, dataDir, "1")
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = held.Release()
	_ = db.Close()

	searchWriteSettings(t, home, []map[string]any{
		{"name": "zeta", "kind": "claude", "path": filepath.Join(t.TempDir(), "z")},
		{"name": "alpha", "kind": "session-format", "path": filepath.Join(t.TempDir(), "a"), "hidden": true},
	})
	gotDB, _, resolved, _, err := openIndex(ctx, search.Filter{AllRooms: true})
	if err != nil {
		t.Fatalf("openIndex: %v", err)
	}
	defer func() { _ = gotDB.Close() }()
	if got := strings.Join(resolved.SourceNames(), ","); got != "zeta,alpha" {
		t.Errorf("SourceNames() = %q, want zeta,alpha", got)
	}
}
