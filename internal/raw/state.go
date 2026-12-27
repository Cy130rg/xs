package raw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/lock"
)

const headSize = 4096

// FileProgress records how far a source file was read, the byte length of xs's
// scrubbed copy, the SHA-256 hash and length of the first 4,096 source bytes,
// and (for side files) the SHA-256 of the whole source file before scrubbing.
// NewLength and NewHash announce a pending Rewrite until it commits or rolls back.
type FileProgress struct {
	Rel          string `json:"rel"`
	SourceOffset int64  `json:"source_offset"`
	CopyLength   int64  `json:"copy_length"`
	HeadHash     string `json:"head_hash,omitempty"`
	HeadLen      int    `json:"head_len,omitempty"`
	Sum          string `json:"sum,omitempty"`
	NewLength    int64  `json:"new_length,omitempty"`
	NewHash      string `json:"new_hash,omitempty"`
}

// Placement records left-out folders or unplaced status on a session's state.
type Placement struct {
	Cwds     []string `json:"cwds,omitempty"`
	Unplaced bool     `json:"unplaced,omitempty"`
}

// State tracks incremental copy progress for a single session in state/.
// Seen records each source file Rel not read to its listed end and the
// source.File.Size observed at the last look; it never holds file text.
type State struct {
	ID      core.SessionID   `json:"id"`
	Files   []FileProgress   `json:"files"`
	Seen    map[string]int64 `json:"seen,omitempty"`
	Packed  bool             `json:"packed,omitempty"`
	Updated time.Time        `json:"updated"`
	LeftOut *Placement       `json:"left_out,omitempty"`
}

// LoadState reads the copy-progress state file for id from dataDir/state/.
// When no state file exists yet, it returns State{ID: id} with a nil error.
// Entries carrying NewHash are resolved in memory against the plain file
// without modifying the state file on disk.
func LoadState(ctx context.Context, dataDir string, id core.SessionID) (State, error) {
	st, _, err := loadStateResolved(ctx, dataDir, id)
	return st, err
}

func loadStateResolved(ctx context.Context, dataDir string, id core.SessionID) (State, bool, error) {
	if err := ctx.Err(); err != nil {
		return State{}, false, fmt.Errorf("raw load state: %w", err)
	}
	if dataDir == "" || !id.Valid() {
		return State{}, false, fmt.Errorf("raw load state: invalid data dir or session id %q", id)
	}
	st, err := readStateFile(dataDir, stateFileName(id))
	if errors.Is(err, os.ErrNotExist) {
		return State{ID: id}, false, nil
	}
	if err != nil {
		return State{}, false, fmt.Errorf("raw load state %s: %w", id, err)
	}
	if st.ID != id {
		return State{}, false, fmt.Errorf("raw load state %s: id mismatch %s", id, st.ID)
	}
	resolved := false
	for i := range st.Files {
		fp := &st.Files[i]
		if fp.NewHash == "" {
			fp.NewLength = 0
			continue
		}
		resolved = true
		ok, err := plainFileMatches(ctx, dataDir, id, *fp)
		if err != nil {
			return State{}, false, fmt.Errorf("raw load state %s/%s: %w", id, fp.Rel, err)
		}
		if ok {
			fp.CopyLength = fp.NewLength
		}
		fp.NewLength, fp.NewHash = 0, ""
	}
	return st, resolved, nil
}

// plainFileMatches reports whether the plain file is at least fp.NewLength
// bytes long and its first fp.NewLength bytes match fp.NewHash. Trailing bytes
// may exist if a Copy appended after the pending Rewrite and stopped before
// committing; the next Copy or Rewrite drops that tail.
func plainFileMatches(ctx context.Context, dataDir string, id core.SessionID, fp FileProgress) (bool, error) {
	rel, err := rawRel(id, fp.Rel)
	if fp.NewLength < 0 || err != nil {
		return false, err
	}
	f, err := fsx.OpenRegular(dataDir, rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || fi.Size() < fp.NewLength {
		return false, err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(ctxReader{ctx: ctx, r: f}, fp.NewLength))
	return n == fp.NewLength && err == nil && hex.EncodeToString(h.Sum(nil)) == fp.NewHash, err
}

// SaveState writes st to dataDir/state/ with mode 0600 under the caller's held lock.
func SaveState(ctx context.Context, held *lock.Held, dataDir string, st State) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("raw save state: %w", err)
	}
	if held == nil || dataDir == "" || !st.ID.Valid() {
		return fmt.Errorf("raw save state: nil lock, empty data dir, or invalid id %q", st.ID)
	}
	for _, fp := range st.Files {
		if err := validRel(fp.Rel); err != nil {
			return fmt.Errorf("raw save state %s: %w", st.ID, err)
		}
	}
	for rel := range st.Seen {
		if err := validRel(rel); err != nil {
			return fmt.Errorf("raw save state %s: %w", st.ID, err)
		}
	}
	stateDir := filepath.Join(dataDir, "state")
	if err := fsx.MkdirPrivate(dataDir); err != nil {
		return fmt.Errorf("raw save state: %w", err)
	}
	if err := fsx.MkdirPrivate(stateDir); err != nil {
		return fmt.Errorf("raw save state: %w", err)
	}
	path := filepath.Join(stateDir, stateFileName(st.ID))
	if fi, err := os.Lstat(path); err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular()) {
		return fmt.Errorf("raw save state %s: target is not a regular file", st.ID)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("raw save state %s: %w", st.ID, err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("raw save state %s: %w", st.ID, err)
	}
	return fsx.WriteAtomic(path, func(w io.Writer) error { _, err := w.Write(append(data, '\n')); return err })
}

// Note sets or clears (with nil) LeftOut on id's existing state file under held.
func Note(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, p *Placement) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("raw note: %w", err)
	}
	if held == nil || dataDir == "" || !id.Valid() {
		return fmt.Errorf("raw note: nil lock, empty data dir, or invalid id %q", id)
	}
	st, err := readStateFile(dataDir, stateFileName(id))
	if err != nil {
		return fmt.Errorf("raw note %s: %w", id, err)
	}
	if st.ID != id {
		return fmt.Errorf("raw note %s: id mismatch %s", id, st.ID)
	}
	if (st.LeftOut == nil && p == nil) || (st.LeftOut != nil && p != nil && st.LeftOut.Unplaced == p.Unplaced && slices.Equal(st.LeftOut.Cwds, p.Cwds)) {
		return nil
	}
	st.LeftOut = p
	return SaveState(ctx, held, dataDir, st)
}

func sha256Hex(b []byte) string              { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func stateFileName(id core.SessionID) string { return sha256Hex([]byte(id.String())) + ".json" }

func rawRel(id core.SessionID, rel string) (string, error) {
	if !id.Valid() {
		return "", fmt.Errorf("invalid session id %q", id)
	}
	if err := validRel(rel); err != nil {
		return "", err
	}
	return filepath.Join("raw", id.Source, filepath.FromSlash(rel)), nil
}

func validRel(rel string) error {
	if !filepath.IsLocal(rel) || strings.ContainsRune(rel, 0) ||
		strings.HasSuffix(rel, "/") || strings.HasSuffix(rel, `\`) || filepath.Clean(rel) == "." {
		return fmt.Errorf("invalid relative path %q", rel)
	}
	for _, part := range strings.Split(rel, "/") {
		if part == ".." {
			return fmt.Errorf("invalid relative path %q", rel)
		}
	}
	return nil
}

func readStateFile(dataDir, name string) (State, error) {
	f, err := fsx.OpenRegular(dataDir, filepath.Join("state", name))
	if err != nil {
		return State{}, err
	}
	data, readErr := io.ReadAll(f)
	if closeErr := f.Close(); readErr != nil {
		return State{}, readErr
	} else if closeErr != nil {
		return State{}, closeErr
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, err
	}
	if !st.ID.Valid() {
		return State{}, fmt.Errorf("invalid session id %q", st.ID)
	}
	for _, fp := range st.Files {
		if err := validRel(fp.Rel); err != nil {
			return State{}, err
		}
	}
	for rel := range st.Seen {
		if err := validRel(rel); err != nil {
			return State{}, err
		}
	}
	return st, nil
}

func findFile(st State, rel string) int {
	for i := range st.Files {
		if st.Files[i].Rel == rel {
			return i
		}
	}
	return -1
}
