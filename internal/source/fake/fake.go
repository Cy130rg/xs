package fake

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"time"

	"xs/internal/core"
	"xs/internal/source"
)

// Compile-time check that *Source satisfies source.Source.
var _ source.Source = (*Source)(nil)

// Entry holds one in-memory session item and the files associated with it.
type Entry struct {
	Native   string
	Modified time.Time
	Files    map[string][]byte
}

// Source is an in-memory implementation of source.Source for tests.
type Source struct {
	mu      sync.RWMutex
	name    string
	worker  bool
	entries map[string]Entry
}

// New creates a new in-memory Source with the given configured name and worker mark.
func New(name string, worker bool) *Source {
	return &Source{
		name:    name,
		worker:  worker,
		entries: map[string]Entry{},
	}
}

// AddSessions encodes sessions as JSON into a single file for nativeID and
// stores it in memory. The first session is treated as the main session and
// any remaining entries as subagents.
func (s *Source) AddSessions(nativeID string, modified time.Time, sessions ...core.Session) error {
	for i := range sessions {
		sessions[i].ID.Source = s.name
		sessions[i].Worker = s.worker
	}
	data, err := json.Marshal(sessions)
	if err != nil {
		return fmt.Errorf("fake add sessions %s: %w", nativeID, err)
	}
	s.AddRaw(nativeID, modified, map[string][]byte{
		nativeID + ".json": data,
	})
	return nil
}

// AddRaw stores raw file contents keyed by relative path for nativeID.
func (s *Source) AddRaw(nativeID string, modified time.Time, files map[string][]byte) {
	cp := make(map[string][]byte, len(files))
	for rel, b := range files {
		dup := make([]byte, len(b))
		copy(dup, b)
		cp[rel] = dup
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[nativeID] = Entry{
		Native:   nativeID,
		Modified: modified,
		Files:    cp,
	}
}

// Name returns the configured source name.
func (s *Source) Name() string {
	return s.name
}

// List returns all in-memory session items sorted newest first by Modified.
func (s *Source) List(ctx context.Context) ([]source.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("fake list %s: %w", s.name, err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	items := make([]source.Item, 0, len(s.entries))
	for _, e := range s.entries {
		files := make([]source.File, 0, len(e.Files))
		for rel, b := range e.Files {
			files = append(files, source.File{Rel: rel, Size: int64(len(b))})
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
		items = append(items, source.Item{
			ID:       core.SessionID{Source: s.name, Native: e.Native},
			Files:    files,
			Modified: e.Modified,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].Modified.Equal(items[j].Modified) {
			return items[i].Modified.After(items[j].Modified)
		}
		return items[i].ID.Native < items[j].ID.Native
	})
	return items, nil
}

// Open opens one stored file for it from memory.
func (s *Source) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("fake open %s: %w", f.Rel, err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.entries[it.ID.Native]
	if !ok {
		return nil, fmt.Errorf("fake open %s: %w", it.ID, os.ErrNotExist)
	}
	b, ok := e.Files[f.Rel]
	if !ok {
		return nil, fmt.Errorf("fake open %s/%s: %w", it.ID, f.Rel, os.ErrNotExist)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// Cwds returns every distinct folder recorded across the session and its
// subagents by reading through open. Placement is source.Unplaced if any
// session is unplaced or if no folders are recorded.
func (s *Source) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, source.Placement, error) {
	sessions, err := s.Parse(ctx, it, open)
	if err != nil {
		return nil, source.Unplaced, err
	}
	seen := map[string]bool{}
	var cwds []string
	unplaced := false
	for _, sess := range sessions {
		if sess.Unplaced {
			unplaced = true
		}
		for _, c := range sess.Cwds {
			if c != "" && !seen[c] {
				seen[c] = true
				cwds = append(cwds, c)
			}
		}
		if sess.Cwd != "" && !seen[sess.Cwd] {
			seen[sess.Cwd] = true
			cwds = append(cwds, sess.Cwd)
		}
	}
	sort.Strings(cwds)
	if unplaced || len(cwds) == 0 {
		return cwds, source.Unplaced, nil
	}
	return cwds, source.Placed, nil
}

// Parse reads and decodes the session and its subagents using open.
func (s *Source) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("fake parse %s: %w", it.ID, err)
	}
	if len(it.Files) == 0 {
		return nil, fmt.Errorf("fake parse %s: no files", it.ID)
	}
	var all []core.Session
	for _, f := range it.Files {
		rc, err := open(ctx, f)
		if err != nil {
			return nil, fmt.Errorf("fake parse %s/%s: %w", it.ID, f.Rel, err)
		}
		data, readErr := io.ReadAll(rc)
		closeErr := rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("fake parse %s/%s: read: %w", it.ID, f.Rel, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("fake parse %s/%s: close: %w", it.ID, f.Rel, closeErr)
		}
		var sessions []core.Session
		if err := json.Unmarshal(data, &sessions); err != nil {
			return nil, fmt.Errorf("fake parse %s/%s: decode: %w", it.ID, f.Rel, err)
		}
		for i := range sessions {
			sessions[i].ID.Source = s.name
			sessions[i].Worker = s.worker
		}
		all = append(all, sessions...)
	}
	return all, nil
}
