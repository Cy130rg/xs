package source

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"xs/internal/core"
)

func TestItemAndFileValues(t *testing.T) {
	now := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	it := Item{
		ID:       core.SessionID{Source: "claude", Native: "s1"},
		Files:    []File{{Rel: "s1.jsonl", Size: 128}},
		Modified: now,
	}
	if it.ID.String() != "claude:s1" {
		t.Errorf("ID.String() = %q, want claude:s1", it.ID.String())
	}
	if len(it.Files) != 1 || it.Files[0].Rel != "s1.jsonl" || it.Files[0].Size != 128 {
		t.Errorf("unexpected Files: %+v", it.Files)
	}
	if !it.Modified.Equal(now) {
		t.Errorf("Modified = %v, want %v", it.Modified, now)
	}
}

func TestErrRoot(t *testing.T) {
	if ErrRoot == nil {
		t.Fatal("ErrRoot is nil")
	}
	wrapped := fmt.Errorf("wrap: %w", ErrRoot)
	if !errors.Is(wrapped, ErrRoot) {
		t.Errorf("errors.Is(%v, ErrRoot) = false, want true", wrapped)
	}
}
