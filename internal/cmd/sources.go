package cmd

import (
	"fmt"

	"xs/internal/config"
	"xs/internal/source"
	"xs/internal/source/agy"
	"xs/internal/source/claude"
	"xs/internal/source/grok"
	"xs/internal/source/worker"
)

// BuildSources converts configured source entries into concrete Source values
// wrapped with cfg.Moved so moved folders are followed everywhere.
func BuildSources(cfg config.Config) ([]source.Source, error) {
	moved := append([]config.Move(nil), cfg.Moved...)
	follow := func(dir string) []string { return config.Follow(moved, dir) }
	out := make([]source.Source, 0, len(cfg.Sources))
	for _, s := range cfg.Sources {
		if s.Name == "" {
			return nil, fmt.Errorf("build sources: empty source name for kind %q", s.Kind)
		}
		var src source.Source
		switch s.Kind {
		case "claude":
			src = claude.New(s.Name, s.Path, s.Worker)
		case "agy":
			src = agy.New(s.Name, s.Path, s.Worker)
		case "grok":
			src = grok.New(s.Name, s.Path, s.Worker)
		case "worker", "session-format":
			src = worker.New(s.Name, s.Path, s.Worker)
		default:
			return nil, fmt.Errorf("build sources: unknown source kind %q for %q", s.Kind, s.Name)
		}
		out = append(out, source.WithMoved(src, follow))
	}
	return out, nil
}
