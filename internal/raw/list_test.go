package raw

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func identityScrub(b []byte) ([]byte, error) {
	out := make([]byte, len(b))
	copy(out, b)
	return out, nil
}

func TestListEmptyAndAfterSourceGone(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()

	items, err := List(ctx, dataDir)
	if err != nil || len(items) != 0 {
		t.Fatalf("List empty = %v, %v; want nil, nil", items, err)
	}

	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	t1 := time.Date(2026, 1, 10, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 1, 11, 10, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 1, 12, 10, 0, 0, 0, time.UTC)

	src.AddRaw("s1", t1, map[string][]byte{"proj/s1.jsonl": []byte("{\"n\":1}\n{\"n\":2}\n")})
	src.AddRaw("s2", t2, map[string][]byte{"proj/s2.jsonl": []byte("{\"m\":1}\n")})
	srcItems, err := src.List(ctx)
	if err != nil {
		t.Fatalf("src.List: %v", err)
	}
	for _, it := range srcItems {
		if _, err := Copy(ctx, held, dataDir, src, it, identityScrub); err != nil {
			t.Fatalf("Copy %s: %v", it.ID, err)
		}
	}

	// Rewrite s1 so it produces a .prev-1 file.
	src.AddRaw("s1", t3, map[string][]byte{"proj/s1.jsonl": []byte("{\"n\":9}\n")})
	srcItems, _ = src.List(ctx)
	for _, it := range srcItems {
		if it.ID.Native == "s1" {
			if _, err := Copy(ctx, held, dataDir, src, it, identityScrub); err != nil {
				t.Fatalf("Copy rewrite s1: %v", err)
			}
		}
	}

	// Drop the source completely; List must read only state/.
	src = fake.New("alpha", false)
	_ = src

	got, err := List(ctx, dataDir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("List len = %d, want 2: %+v", len(got), got)
	}
	if got[0].ID.Native != "s1" || !got[0].Modified.Equal(t3) {
		t.Errorf("got[0] = %+v, want s1 at %v", got[0], t3)
	}
	if got[1].ID.Native != "s2" || !got[1].Modified.Equal(t2) {
		t.Errorf("got[1] = %+v, want s2 at %v", got[1], t2)
	}
	hasPrev := false
	for _, f := range got[0].Files {
		if f.Rel == "proj/s1.jsonl.prev-1" && f.Size == int64(len("{\"n\":1}\n{\"n\":2}\n")) {
			hasPrev = true
		}
	}
	if !hasPrev {
		t.Errorf("expected proj/s1.jsonl.prev-1 with old size in %+v", got[0].Files)
	}
}

func TestListWithBrokenStateFile(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)

	src := fake.New("alpha", false)
	ts := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	src.AddRaw("s1", ts, map[string][]byte{"s1.jsonl": []byte("{\"ok\":true}\n")})
	items, err := src.List(ctx)
	if err != nil {
		t.Fatalf("src.List: %v", err)
	}
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy: %v", err)
	}

	badPath := filepath.Join(dataDir, "state", "broken.json")
	if err := os.WriteFile(badPath, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write broken state: %v", err)
	}

	got, err := List(ctx, dataDir)
	if err == nil || !strings.Contains(err.Error(), "broken.json") {
		t.Fatalf("List err = %v, want error naming broken.json", err)
	}
	if len(got) != 1 || got[0].ID.Native != "s1" {
		t.Fatalf("List items = %+v, want [s1]", got)
	}
}
