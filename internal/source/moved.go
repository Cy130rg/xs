package source

import (
	"context"
	"io"

	"xs/internal/core"
)

type movedSource struct {
	src    Source
	follow func(string) []string
}

var _ Source = (*movedSource)(nil)

// WithMoved wraps src so Cwds and Parse also include every folder returned by
// follow for each session folder. Session.Cwd and Turns stay unchanged.
func WithMoved(src Source, follow func(string) []string) Source {
	if src == nil || follow == nil {
		return src
	}
	return &movedSource{src: src, follow: follow}
}

func (m *movedSource) Name() string {
	return m.src.Name()
}

func (m *movedSource) List(ctx context.Context) ([]Item, error) {
	return m.src.List(ctx)
}

func (m *movedSource) Open(ctx context.Context, it Item, f File) (io.ReadCloser, error) {
	return m.src.Open(ctx, it, f)
}

func (m *movedSource) Cwds(ctx context.Context, it Item, open Opener) ([]string, Placement, error) {
	cwds, placement, err := m.src.Cwds(ctx, it, open)
	return expandCwds(cwds, "", m.follow), placement, err
}

func (m *movedSource) Parse(ctx context.Context, it Item, open Opener) ([]core.Session, error) {
	sessions, err := m.src.Parse(ctx, it, open)
	if err != nil {
		return sessions, err
	}
	for i := range sessions {
		sessions[i].Cwds = expandCwds(sessions[i].Cwds, sessions[i].Cwd, m.follow)
	}
	return sessions, nil
}

func expandCwds(cwds []string, cwd string, follow func(string) []string) []string {
	if len(cwds) == 0 && cwd == "" {
		return cwds
	}
	seen := make(map[string]bool, len(cwds)+1)
	var out []string
	add := func(d string) {
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		out = append(out, d)
	}
	for _, d := range cwds {
		add(d)
	}
	inCwds := cwd != "" && seen[cwd]
	orig := len(out)
	for _, d := range out[:orig] {
		for _, next := range follow(d) {
			add(next)
		}
	}
	if cwd != "" && !inCwds {
		if steps := follow(cwd); len(steps) > 0 {
			add(cwd)
			for _, next := range steps {
				add(next)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
