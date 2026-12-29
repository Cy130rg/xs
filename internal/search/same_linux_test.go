package search

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/leaveout"
)

func TestSearchRealLinuxSeparateCase(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	upper := filepath.Join(base, "Private")
	lower := filepath.Join(base, "private")
	for _, dir := range []string{filepath.Join(upper, ".git"), filepath.Join(lower, ".git")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	mk := func(id, room string, off int) core.Session {
		return core.Session{
			ID:      core.SessionID{Source: "claude", Native: id},
			Engine:  "claude",
			Room:    room,
			Cwd:     room,
			Cwds:    []string{room},
			Kind:    core.KindConversation,
			Started: t0.Add(time.Duration(off) * time.Minute),
			Ended:   t0.Add(time.Duration(off+1) * time.Minute),
			Turns:   []core.Turn{{Seq: 1, Time: t0.Add(time.Duration(off) * time.Minute), Role: core.RoleUser, Text: "linuxtok " + id}},
		}
	}
	db := openTestIndex(t, []core.Session{
		mk("s-upper", upper, 1),
		mk("s-lower", lower, 2),
	})
	markers := leaveout.Markers(nil)

	// Plain name stays ambiguous on Linux.
	if _, err := withSrc(Filter{Room: "private"}).WithRoom(ctx, db, dataDir, base, nil, markers); err == nil || !strings.Contains(err.Error(), "is not the name of one folder") {
		t.Errorf("WithRoom(private) on Linux err = %v, want ambiguous error", err)
	}

	// Path search only finds lower; upper is elsewhere.
	fPath, err := withSrc(Filter{Room: lower}).WithRoom(ctx, db, dataDir, base, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(lower path): %v", err)
	}
	resPath, err := Find(ctx, db, dataDir, "linuxtok", fPath, 20, markers)
	if err != nil {
		t.Fatalf("Find(lower path): %v", err)
	}
	if got := findHitKeys(resPath.Hits); !slices.Equal(got, []string{"claude:s-lower:1"}) || resPath.Elsewhere != 1 {
		t.Errorf("Find(lower path) hits=%v elsewhere=%d, want [s-lower] 1", got, resPath.Elsewhere)
	}

	// Search inside lower only finds lower; upper is elsewhere.
	fHere, err := withSrc(Filter{}).WithRoom(ctx, db, dataDir, lower, nil, markers)
	if err != nil {
		t.Fatalf("WithRoom(cwd=lower): %v", err)
	}
	resHere, err := Find(ctx, db, dataDir, "linuxtok", fHere, 20, markers)
	if err != nil {
		t.Fatalf("Find(cwd=lower): %v", err)
	}
	if got := findHitKeys(resHere.Hits); !slices.Equal(got, []string{"claude:s-lower:1"}) || resHere.Elsewhere != 1 {
		t.Errorf("Find(cwd=lower) hits=%v elsewhere=%d, want [s-lower] 1", got, resHere.Elsewhere)
	}
}
