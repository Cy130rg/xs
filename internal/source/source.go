package source

import (
	"context"
	"errors"
	"io"
	"time"

	"xs/internal/core"
)

// ErrRoot reports that a source's own root folder could not be opened or listed.
var ErrRoot = errors.New("source root folder unreadable")

// File describes one file belonging to a session item.
// Sum is the lowercase hex SHA-256 of the file's content before scrubbing,
// set only for files synthesized by the source itself; other files leave it empty.
type File struct {
	Rel  string
	Size int64
	Sum  string
}

// Item describes one session discovered at a source or in xs's raw store.
type Item struct {
	ID       core.SessionID
	Files    []File
	Modified time.Time
}

// Opener opens one file of an Item: from the source, or from xs's own copy.
type Opener func(ctx context.Context, f File) (io.ReadCloser, error)

// Source discovers, opens, and parses sessions for a configured source entry.
type Source interface {
	// Name returns the configured source name from settings.
	Name() string
	// List returns the sessions that exist now, newest first. It copies nothing.
	List(ctx context.Context) ([]Item, error)
	// Open opens a file at the source. Only raw's copy and the check before copying use it.
	Open(ctx context.Context, it Item, f File) (io.ReadCloser, error)
	// Cwds returns every folder the session was in, subagents included. unplaced is true when that can't be told.
	Cwds(ctx context.Context, it Item, open Opener) (cwds []string, unplaced bool, err error)
	// Parse returns the session and its subagents' sessions. It is given an Opener for xs's own copy.
	Parse(ctx context.Context, it Item, open Opener) ([]core.Session, error)
}
