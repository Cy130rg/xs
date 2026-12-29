package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"xs/internal/core"
)

// Placement reports how well a session's folders are known.
// Its zero value is Unplaced so an unset value fails closed.
type Placement int

const (
	// Unplaced means the session's folders could not be determined.
	Unplaced Placement = iota
	// Placed means all session files and folders were read and placed.
	Placed
	// MainGone means the main conversation file is gone, but every remaining
	// file was read and placed.
	MainGone
)

// String returns the name of p.
func (p Placement) String() string {
	switch p {
	case Unplaced:
		return "unplaced"
	case Placed:
		return "placed"
	case MainGone:
		return "main-gone"
	default:
		return fmt.Sprintf("Placement(%d)", int(p))
	}
}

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
	// Cwds returns every folder the session was in, subagents included, and how well that is known.
	Cwds(ctx context.Context, it Item, open Opener) (cwds []string, placement Placement, err error)
	// Parse returns the session and its subagents' sessions. It is given an Opener for xs's own copy.
	Parse(ctx context.Context, it Item, open Opener) ([]core.Session, error)
}
