package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/forget"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func seedCmdSession(t *testing.T, dataDir string, id core.SessionID, cwd, text string) {
	t.Helper()
	ctx := context.Background()
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	defer func() { _ = held.Release() }()

	src := fake.New(id.Source, false)
	src.AddRaw(id.Native, time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC), map[string][]byte{
		"proj/" + id.Native + ".jsonl": []byte(`{"text":"` + text + `"}` + "\n"),
	})
	items, err := src.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("src.List: %v len=%d", err, len(items))
	}
	if _, err := raw.Copy(ctx, held, dataDir, src, items[0], func(b []byte) ([]byte, error) { return b, nil }); err != nil {
		t.Fatalf("raw.Copy: %v", err)
	}
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.WriteSession(ctx, held, core.Session{
		ID:     id,
		Engine: "claude",
		Cwd:    cwd,
		Cwds:   []string{cwd},
		Kind:   core.KindConversation,
		Turns:  []core.Turn{{Seq: 1, Role: core.RoleUser, Text: text}},
	}); err != nil {
		t.Fatalf("WriteSession: %v", err)
	}
}

func TestForgetUsageAndHelp(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()

	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no_args", nil, ExitUsage},
		{"both_id_and_folder", []string{"--folder", "/tmp/x", "claude:s1"}, ExitUsage},
		{"empty_folder_and_id", []string{"--folder", "", "claude:s1"}, ExitUsage},
		{"empty_folder_eq_and_id", []string{"--folder=", "claude:s1"}, ExitUsage},
		{"empty_folder_only", []string{"--folder", ""}, ExitUsage},
		{"two_ids", []string{"claude:s1", "claude:s2"}, ExitUsage},
		{"empty_id", []string{""}, ExitUsage},
		{"unknown_flag", []string{"--nope"}, ExitUsage},
		{"help_short", []string{"-h"}, ExitOK},
		{"help_long", []string{"--help"}, ExitOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			if got := Forget(ctx, IO{Out: &out, Err: &errBuf}, tc.args); got != tc.want {
				t.Errorf("Forget(%v) = %d, want %d (stderr=%q)", tc.args, got, tc.want, errBuf.String())
			}
		})
	}
}

func TestForgetBusyLock(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	held, err := lock.Take(context.Background(), dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	defer func() { _ = held.Release() }()

	origWait := forgetLockWait
	forgetLockWait = 50 * time.Millisecond
	t.Cleanup(func() { forgetLockWait = origWait })

	var out, errBuf bytes.Buffer
	code := Forget(context.Background(), IO{Out: &out, Err: &errBuf}, []string{"claude:s1"})
	if code != ExitFail {
		t.Fatalf("Forget(busy) exit = %d, want %d", code, ExitFail)
	}
	if !strings.Contains(errBuf.String(), "busy") {
		t.Errorf("stderr = %q, want busy message", errBuf.String())
	}
}

func TestForgetByIDAndRelativeFolder(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	ctx := context.Background()

	id1 := core.SessionID{Source: "claude", Native: "cmd-1"}
	id2 := core.SessionID{Source: "claude", Native: "cmd-2"}
	projDir := filepath.Join(home, "proj-rel")
	seedCmdSession(t, dataDir, id1, filepath.Join(home, "proj-one"), "cmdsecretone")
	seedCmdSession(t, dataDir, id2, projDir, "cmdsecrettwo")

	var out, errBuf bytes.Buffer
	if code := Forget(ctx, IO{Out: &out, Err: &errBuf}, []string{id1.String()}); code != ExitOK {
		t.Fatalf("Forget(id1) exit = %d, stderr = %q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Erased 1 session.") || !strings.Contains(out.String(), "~/.claude/projects") {
		t.Errorf("unexpected stdout: %q", out.String())
	}
	testkit.NoSecretIn(t, dataDir, "cmdsecretone")

	// Decline relative --folder prompt: nothing erased.
	t.Chdir(home)
	out.Reset()
	errBuf.Reset()
	if code := Forget(ctx, IO{In: strings.NewReader("n\n"), Out: &out, Err: &errBuf}, []string{"--folder", "proj-rel"}); code != ExitOK {
		t.Fatalf("Forget(decline) exit = %d, stderr = %q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Nothing was erased.") {
		t.Errorf("expected Nothing was erased, got %q", out.String())
	}

	// Accept relative --folder with --yes.
	out.Reset()
	errBuf.Reset()
	if code := Forget(ctx, IO{Out: &out, Err: &errBuf}, []string{"--folder", "proj-rel", "--yes"}); code != ExitOK {
		t.Fatalf("Forget(--yes) exit = %d, stderr = %q", code, errBuf.String())
	}
	testkit.NoSecretIn(t, dataDir, "cmdsecrettwo")

	got, err := forget.List(ctx, dataDir)
	if err != nil {
		t.Fatalf("forget.List: %v", err)
	}
	if len(got) != 2 || got[0] != id1 || got[1] != id2 {
		t.Errorf("forgotten list = %v, want [%v %v]", got, id1, id2)
	}
}

func TestForgetEmptyFolderDoesNotEraseID(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	ctx := context.Background()

	id := core.SessionID{Source: "claude", Native: "keep-me"}
	seedCmdSession(t, dataDir, id, filepath.Join(home, "proj-keep"), "keepsecret")

	for _, args := range [][]string{
		{"--folder", "", id.String()},
		{"--folder=", id.String()},
	} {
		var out, errBuf bytes.Buffer
		if code := Forget(ctx, IO{Out: &out, Err: &errBuf}, args); code != ExitUsage {
			t.Errorf("Forget(%v) = %d, want %d (stderr=%q)", args, code, ExitUsage, errBuf.String())
		}
	}

	got, err := forget.List(ctx, dataDir)
	if err != nil {
		t.Fatalf("forget.List: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("forgotten list = %v, want empty", got)
	}

	db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		t.Fatalf("index.OpenRead: %v", err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, id.String()).Scan(&n); err != nil || n != 1 {
		t.Errorf("session count = %d (err=%v), want 1", n, err)
	}
}

func TestForgetLoadsCustomLeaveOutMarkersForParentReport(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	cfgDir := filepath.Join(home, ".config", "xs")
	ctx := context.Background()

	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"leave_out_markers":[".priv"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	openDir := filepath.Join(home, "open")
	privDir := filepath.Join(home, "priv")
	if err := os.MkdirAll(privDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(privDir, ".priv"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	parentID := core.SessionID{Source: "claude", Native: "p1"}
	seedCmdSession(t, dataDir, parentID, openDir, "parent")

	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
	if err != nil {
		_ = held.Release()
		t.Fatal(err)
	}
	for _, c := range []struct {
		id  core.SessionID
		cwd string
	}{
		{core.SessionID{Source: "runs", Native: "open-child"}, openDir},
		{core.SessionID{Source: "runs", Native: "priv-child"}, privDir},
	} {
		if err := db.WriteSession(ctx, held, core.Session{
			ID: c.id, Engine: "e", Parent: parentID.String(), Cwd: c.cwd, Cwds: []string{c.cwd}, Kind: core.KindJob,
			Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "c"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	_ = held.Release()

	var out, errBuf bytes.Buffer
	if code := Forget(ctx, IO{Out: &out, Err: &errBuf}, []string{parentID.String()}); code != ExitOK {
		t.Fatalf("Forget exit=%d stderr=%q", code, errBuf.String())
	}
	want := "1 session names it as its parent and stays: runs:open-child.\n"
	if !strings.HasSuffix(out.String(), want) || strings.Contains(out.String(), "priv-child") {
		t.Errorf("unexpected stdout: %q", out.String())
	}
}
