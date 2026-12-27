package cmd

import (
	"context"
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

func createIndexWithVersion(t *testing.T, dataDir, version string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(dataDir, index.FileName)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove index: %v", err)
	}
	db, err := index.Open(ctx, path)
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	if version != "" {
		if _, err := db.SQL().ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = 'schema_version'`, version); err != nil {
			_ = db.Close()
			t.Fatalf("update schema_version: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close index: %v", err)
	}
}

func TestOpenIndex(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}

	// No index file.
	if _, _, _, _, err := openIndex(ctx, search.Filter{AllRooms: true}); err == nil || !strings.Contains(err.Error(), `nothing collected yet; run "xs setup"`) {
		t.Fatalf("missing index err = %v", err)
	}

	// Older index.
	createIndexWithVersion(t, dataDir, "0")
	if _, _, _, _, err := openIndex(ctx, search.Filter{AllRooms: true}); err == nil || !strings.Contains(err.Error(), `run "xs rebuild"`) {
		t.Fatalf("old index err = %v", err)
	}

	// Newer index.
	createIndexWithVersion(t, dataDir, "99")
	if _, _, _, _, err := openIndex(ctx, search.Filter{AllRooms: true}); err == nil || !strings.Contains(err.Error(), "newer xs") {
		t.Fatalf("newer index err = %v", err)
	}

	// Valid index for remaining cases.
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
	base := t.TempDir()
	roomDir := filepath.Join(base, "alpha")
	hiddenRoom := filepath.Join(base, "hidden")
	markedDir := filepath.Join(base, "marked")
	for _, d := range []string{roomDir, hiddenRoom, markedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			_ = held.Release()
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
		_ = held.Release()
		_ = db.Close()
		t.Fatal(err)
	}
	for _, s := range []core.Session{
		{
			ID:      core.SessionID{Source: "claude", Native: "s1"},
			Engine:  "claude",
			Room:    roomDir,
			Cwd:     roomDir,
			Cwds:    []string{roomDir},
			Kind:    core.KindConversation,
			Started: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "h1"},
			Engine:  "claude",
			Room:    hiddenRoom,
			Cwd:     hiddenRoom,
			Cwds:    []string{hiddenRoom},
			Kind:    core.KindConversation,
			Started: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
		},
		{
			ID:      core.SessionID{Source: "claude", Native: "h1.sub"},
			Engine:  "claude",
			Parent:  "claude:h1",
			Room:    markedDir,
			Cwd:     markedDir,
			Cwds:    []string{markedDir},
			Kind:    core.KindSubagent,
			Started: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
		},
	} {
		if err := db.WriteSession(ctx, held, s); err != nil {
			_ = held.Release()
			_ = db.Close()
			t.Fatal(err)
		}
	}
	_ = held.Release()
	_ = db.Close()

	// Unknown room returns error and nil db.
	gotDB, _, _, _, err := openIndex(ctx, search.Filter{Room: "no-such-room"})
	if err == nil || gotDB != nil {
		if gotDB != nil {
			_ = gotDB.Close()
		}
		t.Fatalf("unknown room = (%v, %v), want (nil, error)", gotDB, err)
	}

	// Room whose only session has a subagent in a marked folder looks nonexistent.
	gotDB, _, _, _, err = openIndex(ctx, search.Filter{Room: "hidden"})
	if gotDB != nil {
		_ = gotDB.Close()
		t.Fatal("expected nil db for room hidden via subagent")
	}
	if err == nil || err.Error() != `no folder called "hidden"` {
		t.Fatalf("hidden room err = %v, want %q", err, `no folder called "hidden"`)
	}

	// Valid call resolves room and returns open db + dataDir + markers.
	gotDB, gotData, resolved, markers, err := openIndex(ctx, search.Filter{Room: "alpha"})
	if err != nil {
		t.Fatalf("openIndex valid error = %v", err)
	}
	defer func() { _ = gotDB.Close() }()
	if gotData != dataDir || resolved.Room != roomDir {
		t.Errorf("got (data=%q, room=%q), want (%q, %q)", gotData, resolved.Room, dataDir, roomDir)
	}
	if len(markers) != 1 || markers[0] != ".xs-leave-out" {
		t.Errorf("markers = %v, want [.xs-leave-out]", markers)
	}

	// Damaged left-out list containing a relative folder name must not leak it.
	listPath := filepath.Join(dataDir, "left-out.json")
	if err := os.WriteFile(listPath, []byte(`["secret-rel-dir/vault"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, err = openIndex(ctx, search.Filter{AllRooms: true})
	const wantDamaged = "the leave-out list can't be read, so nothing is shown"
	if err == nil || err.Error() != wantDamaged {
		t.Fatalf("damaged list err = %v, want %q", err, wantDamaged)
	}
	if strings.Contains(err.Error(), "secret-rel-dir") || strings.Contains(err.Error(), "vault") {
		t.Fatalf("damaged list leaked folder name: %v", err)
	}
}
