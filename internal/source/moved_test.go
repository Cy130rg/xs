package source

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"xs/internal/core"
)

type stubSource struct {
	name      string
	items     []Item
	listErr   error
	openBody  string
	openErr   error
	cwds      []string
	placement Placement
	cwdsErr   error
	sessions  []core.Session
	parseErr  error
}

func (s *stubSource) Name() string                         { return s.name }
func (s *stubSource) List(context.Context) ([]Item, error) { return s.items, s.listErr }
func (s *stubSource) Open(context.Context, Item, File) (io.ReadCloser, error) {
	if s.openErr != nil {
		return nil, s.openErr
	}
	return io.NopCloser(bytes.NewBufferString(s.openBody)), nil
}
func (s *stubSource) Cwds(context.Context, Item, Opener) ([]string, Placement, error) {
	return s.cwds, s.placement, s.cwdsErr
}
func (s *stubSource) Parse(context.Context, Item, Opener) ([]core.Session, error) {
	return s.sessions, s.parseErr
}

func TestWithMovedNilGuards(t *testing.T) {
	noop := func(string) []string { return nil }
	st := &stubSource{name: "s"}
	if got := WithMoved(nil, noop); got != nil {
		t.Fatalf("WithMoved(nil, fn) = %v, want nil", got)
	}
	if got := WithMoved(st, nil); got != st {
		t.Fatalf("WithMoved(st, nil) = %v, want original source", got)
	}
}

func TestWithMovedDelegatesAndExpands(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	it := Item{ID: core.SessionID{Source: "claude", Native: "s1"}, Modified: now}
	partialErr := errors.New("partial read")

	follow := func(dir string) []string {
		switch dir {
		case "/a":
			return []string{"/b", "/c"}
		case "/b":
			return []string{"/c"}
		case "/sub/a":
			return []string{"/sub/b"}
		default:
			return nil
		}
	}

	turns := []core.Turn{
		{Seq: 1, Time: now, Role: core.RoleUser, Cwd: "/a", Text: "hello"},
	}
	st := &stubSource{
		name:      "claude",
		items:     []Item{it},
		openBody:  "payload",
		cwds:      []string{"/a", "/b", "/other"},
		placement: Unplaced,
		cwdsErr:   partialErr,
		sessions: []core.Session{
			{
				ID:    it.ID,
				Cwd:   "/a",
				Cwds:  []string{"/other"},
				Kind:  core.KindConversation,
				Turns: append([]core.Turn(nil), turns...),
			},
			{
				ID:    core.SessionID{Source: "claude", Native: "s1.sub"},
				Cwd:   "/sub/a",
				Cwds:  nil,
				Kind:  core.KindSubagent,
				Turns: []core.Turn{{Seq: 1, Time: now, Role: core.RoleAssistant, Cwd: "/sub/a", Text: "sub"}},
			},
			{
				ID:    core.SessionID{Source: "claude", Native: "s1.unmoved"},
				Cwd:   "/stay",
				Cwds:  nil,
				Kind:  core.KindSubagent,
				Turns: []core.Turn{{Seq: 1, Time: now, Role: core.RoleAssistant, Cwd: "/stay", Text: "stay"}},
			},
		},
	}

	wrapped := WithMoved(st, follow)
	if wrapped.Name() != "claude" {
		t.Errorf("Name() = %q, want claude", wrapped.Name())
	}
	if items, err := wrapped.List(ctx); err != nil || !reflect.DeepEqual(items, st.items) {
		t.Errorf("List() = %+v, %v", items, err)
	}
	rc, err := wrapped.Open(ctx, it, File{Rel: "s1.jsonl"})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(body) != "payload" {
		t.Errorf("Open() body = %q, err = %v", body, err)
	}

	cwds, placement, err := wrapped.Cwds(ctx, it, nil)
	wantCwds := []string{"/a", "/b", "/other", "/c"}
	if !reflect.DeepEqual(cwds, wantCwds) {
		t.Errorf("Cwds() = %v, want %v", cwds, wantCwds)
	}
	if placement != Unplaced || !errors.Is(err, partialErr) {
		t.Errorf("Cwds() placement=%v err=%v, want Unplaced, %v", placement, err, partialErr)
	}
	st.placement = MainGone
	if gotCwds, gotPlacement, gotErr := wrapped.Cwds(ctx, it, nil); !reflect.DeepEqual(gotCwds, wantCwds) || gotPlacement != MainGone || !errors.Is(gotErr, partialErr) {
		t.Errorf("Cwds(MainGone) = (%v, %v, %v), want (%v, MainGone, %v)", gotCwds, gotPlacement, gotErr, wantCwds, partialErr)
	}

	sessions, err := wrapped.Parse(ctx, it, nil)
	if err != nil {
		t.Fatalf("Parse(): %v", err)
	}
	if len(sessions) != 3 {
		t.Fatalf("len(sessions) = %d, want 3", len(sessions))
	}
	if sessions[0].Cwd != "/a" {
		t.Errorf("main Cwd = %q, want /a", sessions[0].Cwd)
	}
	if wantMain := []string{"/other", "/a", "/b", "/c"}; !reflect.DeepEqual(sessions[0].Cwds, wantMain) {
		t.Errorf("main Cwds = %v, want %v", sessions[0].Cwds, wantMain)
	}
	if !reflect.DeepEqual(sessions[0].Turns, turns) {
		t.Errorf("main Turns mutated: %+v, want %+v", sessions[0].Turns, turns)
	}
	if sessions[1].Cwd != "/sub/a" {
		t.Errorf("sub Cwd = %q, want /sub/a", sessions[1].Cwd)
	}
	if wantSub := []string{"/sub/a", "/sub/b"}; !reflect.DeepEqual(sessions[1].Cwds, wantSub) {
		t.Errorf("sub Cwds = %v, want %v", sessions[1].Cwds, wantSub)
	}
	if sessions[1].Turns[0].Cwd != "/sub/a" {
		t.Errorf("sub Turn.Cwd = %q, want /sub/a", sessions[1].Turns[0].Cwd)
	}
	if sessions[2].Cwd != "/stay" || len(sessions[2].Cwds) != 0 {
		t.Errorf("unmoved session Cwd=%q Cwds=%v, want /stay and empty", sessions[2].Cwd, sessions[2].Cwds)
	}
}

func TestWithMovedParseError(t *testing.T) {
	wantErr := errors.New("parse boom")
	st := &stubSource{name: "claude", parseErr: wantErr}
	wrapped := WithMoved(st, func(string) []string { return []string{"/b"} })
	if _, err := wrapped.Parse(context.Background(), Item{}, nil); !errors.Is(err, wantErr) {
		t.Fatalf("Parse() err = %v, want %v", err, wantErr)
	}
}

func TestWithMovedFollowsCwdProducedByCwds(t *testing.T) {
	calls := make(map[string]int)
	follow := func(dir string) []string {
		calls[dir]++
		switch dir {
		case "/a/x":
			return []string{"/b/x", "/a/y"}
		case "/a/y":
			return []string{"/b/y"}
		default:
			return nil
		}
	}
	st := &stubSource{
		name: "claude",
		sessions: []core.Session{
			{
				ID:   core.SessionID{Source: "claude", Native: "s1"},
				Cwd:  "/a/y",
				Cwds: []string{"/a/x"},
			},
			{
				ID:   core.SessionID{Source: "claude", Native: "s2"},
				Cwd:  "/a/x",
				Cwds: []string{"/a/x"},
			},
		},
	}

	sessions, err := WithMoved(st, follow).Parse(context.Background(), Item{}, nil)
	if err != nil {
		t.Fatalf("Parse(): %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("len(sessions) = %d, want 2", len(sessions))
	}
	if sessions[0].Cwd != "/a/y" {
		t.Errorf("s1 Cwd = %q, want /a/y", sessions[0].Cwd)
	}
	wantS1 := []string{"/a/x", "/b/x", "/a/y", "/b/y"}
	if !reflect.DeepEqual(sessions[0].Cwds, wantS1) {
		t.Errorf("s1 Cwds = %v, want %v", sessions[0].Cwds, wantS1)
	}
	if sessions[1].Cwd != "/a/x" {
		t.Errorf("s2 Cwd = %q, want /a/x", sessions[1].Cwd)
	}
	wantS2 := []string{"/a/x", "/b/x", "/a/y"}
	if !reflect.DeepEqual(sessions[1].Cwds, wantS2) {
		t.Errorf("s2 Cwds = %v, want %v", sessions[1].Cwds, wantS2)
	}
	if calls["/a/x"] != 2 {
		t.Errorf("follow(/a/x) called %d times, want 2 (once per session)", calls["/a/x"])
	}
	if calls["/a/y"] != 1 {
		t.Errorf("follow(/a/y) called %d times, want 1", calls["/a/y"])
	}
}
