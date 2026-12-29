package fake

import (
	"context"
	"io"
	"reflect"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/source"
)

func TestFakeSourceContract(t *testing.T) {
	ctx := context.Background()
	src := New("demo", true)
	if src.Name() != "demo" {
		t.Fatalf("Name() = %q, want demo", src.Name())
	}

	t1 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)

	if err := src.AddSessions("old", t1, core.Session{
		ID:       core.SessionID{Source: "spoofed", Native: "old"},
		Engine:   "example",
		Kind:     core.KindConversation,
		Unplaced: true,
	}); err != nil {
		t.Fatalf("AddSessions old: %v", err)
	}
	if err := src.AddSessions("new", t2,
		core.Session{
			ID:     core.SessionID{Source: "spoofed", Native: "new"},
			Engine: "example",
			Kind:   core.KindConversation,
			Cwd:    "/workspace/alpha",
			Cwds:   []string{"/workspace/alpha"},
			Turns:  []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "hello"}},
		},
		core.Session{
			ID:     core.SessionID{Source: "spoofed", Native: "new-sub"},
			Engine: "example",
			Parent: "new",
			Kind:   core.KindSubagent,
			Cwds:   []string{"/workspace/beta"},
		},
	); err != nil {
		t.Fatalf("AddSessions new: %v", err)
	}

	items, err := src.List(ctx)
	if err != nil {
		t.Fatalf("List(): %v", err)
	}
	if len(items) != 2 || items[0].ID.Native != "new" || items[1].ID.Native != "old" {
		t.Fatalf("List() order = %+v, want [new old]", items)
	}

	openerFor := func(it source.Item) source.Opener {
		return func(ctx context.Context, f source.File) (io.ReadCloser, error) {
			return src.Open(ctx, it, f)
		}
	}

	cwds, placement, err := src.Cwds(ctx, items[0], openerFor(items[0]))
	if err != nil {
		t.Fatalf("Cwds(new): %v", err)
	}
	if placement != source.Placed {
		t.Errorf("expected new session to be placed, got %v", placement)
	}
	wantCwds := []string{"/workspace/alpha", "/workspace/beta"}
	if !reflect.DeepEqual(cwds, wantCwds) {
		t.Errorf("Cwds(new) = %v, want %v", cwds, wantCwds)
	}

	sessions, err := src.Parse(ctx, items[0], openerFor(items[0]))
	if err != nil {
		t.Fatalf("Parse(new): %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("Parse(new) len = %d, want 2", len(sessions))
	}
	for _, s := range sessions {
		if s.ID.Source != "demo" {
			t.Errorf("session source = %q, want configured source demo", s.ID.Source)
		}
		if !s.Worker {
			t.Errorf("expected Worker=true from source configuration")
		}
	}

	_, oldPlacement, err := src.Cwds(ctx, items[1], openerFor(items[1]))
	if err != nil {
		t.Fatalf("Cwds(old): %v", err)
	}
	if oldPlacement != source.Unplaced {
		t.Errorf("expected old session to be unplaced, got %v", oldPlacement)
	}
}
