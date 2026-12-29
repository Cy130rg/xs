package leaveout

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"testing"

	"xs/internal/source"
	"xs/internal/testkit"
)

func TestRealLinuxSeparateCaseLeaveOut(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	dataDir := filepath.Join(home, "data")
	held := takeTestLock(t, dataDir)

	upper := filepath.Join(home, "Private")
	lower := filepath.Join(home, "private")
	lowerChild := filepath.Join(lower, "x")
	mustMkdir(t, upper)
	mustMkdir(t, lowerChild)

	if err := Add(ctx, held, dataDir, upper); err != nil {
		t.Fatalf("Add(upper): %v", err)
	}
	if left, err := Judge(ctx, dataDir, []string{lower}, source.Placed, Markers(nil)); left || err != nil {
		t.Fatalf("Judge(lower) = (%v, %v), want (false, nil)", left, err)
	}
	if left, err := Judge(ctx, dataDir, []string{lowerChild}, source.Placed, Markers(nil)); left || err != nil {
		t.Fatalf("Judge(lowerChild) = (%v, %v), want (false, nil)", left, err)
	}
	var out bytes.Buffer
	if err := Readmit(ctx, held, dataDir, lower, Markers(nil), &out); err == nil {
		t.Fatalf("Readmit(lower) succeeded on Linux, want error")
	}
	list, err := List(ctx, dataDir)
	if err != nil || !slices.Equal(list, []string{upper}) {
		t.Fatalf("List = (%v, %v), want [%s] untouched", list, err, upper)
	}
}
