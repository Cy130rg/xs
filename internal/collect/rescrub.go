package collect

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/raw"
	"xs/internal/rebuild"
	"xs/internal/scrub"
	"xs/internal/source"
)

const memoryFile = "collect.json"

var iterations = 1_000_000

// memory is what one run leaves for the next, in collect.json.
type memory struct {
	Salt    []byte          `json:"salt"`
	Rules   []byte          `json:"rules"`
	Moved   []config.Move   `json:"moved,omitempty"`
	Partial bool            `json:"partial,omitempty"`
	Redo    map[string]bool `json:"redo"`
	Empty   map[string]bool `json:"empty,omitempty"`
}

// loadMemory returns an empty memory, so that everything is scrubbed again, when the file is missing or unreadable.
func loadMemory(dataDir string) memory {
	var m memory
	if f, err := fsx.OpenRegular(dataDir, memoryFile); err == nil {
		if json.NewDecoder(f).Decode(&m) != nil {
			m = memory{}
		}
		_ = f.Close()
	}
	if m.Redo == nil {
		m.Redo = map[string]bool{}
	}
	if m.Empty == nil {
		m.Empty = map[string]bool{}
	}
	return m
}

func (r *run) save() error {
	if b, err := json.Marshal(r.mem); err != nil || fsx.WriteAtomic(filepath.Join(r.cfg.DataDir, memoryFile), func(w io.Writer) error { _, err := w.Write(b); return err }) != nil {
		return errors.New("collect: can't save " + memoryFile)
	}
	return nil
}

func fingerprint(secrets []string, salt []byte, version int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, fmt.Sprintf("%d %q", version, slices.Sorted(slices.Values(secrets))), salt, iterations, 32)
}

func (r *run) scrub(b []byte) ([]byte, error) {
	b, err := scrub.Known(b)
	if err == nil {
		b, err = scrub.Secrets(b, r.secrets)
	}
	return b, err
}

// placement returns the note for a left-out session; a folder name that holds a secret is never written down.
func (r *run) placement(cwds []string, unplaced bool) *raw.Placement {
	for _, c := range cwds {
		b, err := r.scrub([]byte(c))
		unplaced = unplaced || err != nil || string(b) != c
	}
	if unplaced || len(cwds) == 0 {
		return &raw.Placement{Unplaced: true}
	}
	return &raw.Placement{Cwds: cwds}
}

// rewrite scrubs the copy of it again, and its note.
func (r *run) rewrite(ctx context.Context, it source.Item) error {
	id := it.ID
	// Judge before the copy changes: a folder name that is scrubbed no longer fits the leave-out list.
	if si := r.sourceOf(id); si >= 0 {
		cwds, placement, err := r.sources[si].Cwds(ctx, it, raw.Open(r.cfg.DataDir, id))
		if err != nil {
			placement = source.Placed // a file that can't be read isn't scrubbed; judge by the others, which are
		}
		if len(cwds) > 0 && r.placement(cwds, placement == source.Unplaced).Unplaced {
			out, err := leaveout.Judge(ctx, r.cfg.DataDir, cwds, placement, leaveout.Markers(r.cfg.LeaveOutMarkers))
			if err == nil && out {
				err = raw.Note(ctx, r.held, r.cfg.DataDir, id, &raw.Placement{Unplaced: true})
			}
			if err != nil {
				return err
			}
		}
	}
	rErr := raw.Rewrite(ctx, r.held, r.cfg.DataDir, id, r.scrub)
	st, err := raw.LoadState(ctx, r.cfg.DataDir, id)
	if err != nil || st.LeftOut == nil {
		return errors.Join(rErr, err)
	}
	return errors.Join(rErr, raw.Note(ctx, r.held, r.cfg.DataDir, id, r.placement(st.LeftOut.Cwds, st.LeftOut.Unplaced)))
}

func (r *run) sourceOf(id core.SessionID) int {
	return slices.IndexFunc(r.sources, func(s source.Source) bool { return s.Name() == id.Source })
}

// rules scrubs every copy again and rebuilds the index when the secrets or the rules changed,
// rebuilds without rescrubbing when moved changed, or rebuilds when there is no index.
func (r *run) rules(ctx context.Context) error {
	items, listErr := raw.List(ctx, r.cfg.DataDir)
	if listErr != nil && len(items) == 0 {
		return errors.Join(ctx.Err(), errors.New("collect: can't read the state files"))
	}
	if len(r.mem.Salt) == 0 {
		r.mem.Salt = make([]byte, 16)
		_, _ = rand.Read(r.mem.Salt) // never fails
	}
	fp, err := fingerprint(r.secrets, r.mem.Salt, scrub.RulesVersion)
	if err != nil {
		return errors.New("collect: can't make the fingerprint")
	}
	changed := !slices.Equal(fp, r.mem.Rules) || r.mem.Partial && listErr == nil
	movedChanged := !slices.Equal(r.mem.Moved, r.cfg.Moved)
	_, statErr := os.Lstat(filepath.Join(r.cfg.DataDir, index.FileName))
	if !changed && !movedChanged && statErr == nil {
		return nil
	}
	if changed {
		r.mem.Rules, r.mem.Partial = fp, listErr != nil
		for _, it := range items {
			if err := r.rewrite(ctx, it); ctx.Err() != nil {
				return ctx.Err()
			} else if err != nil {
				r.mem.Redo[it.ID.String()] = true
			}
		}
		if r.after != nil {
			if err := r.after("rewrite"); err != nil {
				return err
			}
		}
	}
	var skipped *rebuild.SkippedError
	if err := rebuild.Run(ctx, r.held, r.cfg, r.sources); err != nil && !errors.As(err, &skipped) {
		return errors.Join(ctx.Err(), errors.New("collect: can't rebuild the index; see xs rebuild"))
	}
	// Old text may be in a file that could not be deleted: then the next run starts again.
	left, err := fsx.Leftovers(r.cfg.DataDir)
	entries, dirErr := os.ReadDir(r.cfg.DataDir)
	if err != nil || dirErr != nil || len(left) > 0 || slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), index.FileName+".") }) {
		return errors.New("collect: a leftover file can't be deleted")
	}
	r.mem.Moved = slices.Clone(r.cfg.Moved)
	return r.save()
}
