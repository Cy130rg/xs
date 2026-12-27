package forget

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"xs/internal/core"
)

func TestForgetFolderRealLinuxSeparateCase(t *testing.T) {
	ctx := context.Background()
	dataDir, held, db := openFixture(t)
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	upper := filepath.Join(base, "Private")
	lower := filepath.Join(base, "private")
	for _, dir := range []string{upper, lower} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	sUpper := core.SessionID{Source: "claude", Native: "s-upper"}
	sLower := core.SessionID{Source: "claude", Native: "s-lower"}
	seedSameSession(t, held, dataDir, db, sUpper, upper, "upper keep")
	seedSameSession(t, held, dataDir, db, sLower, lower, "lower erase")

	n, err := Folder(ctx, held, dataDir, db, lower)
	if err != nil {
		t.Fatalf("Folder(lower): %v", err)
	}
	if n != 1 {
		t.Fatalf("erased %d sessions, want 1", n)
	}
	if got := sameIndexedIDs(t, db); !slices.Equal(got, []string{sUpper.String()}) {
		t.Fatalf("remaining index = %v, want [%s]", got, sUpper)
	}
}
