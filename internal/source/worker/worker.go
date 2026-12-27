package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/source"
)

// MaxFileSize is the maximum allowed size of a single worker transcript file.
const MaxFileSize = 64 << 20

const (
	maxIDLen           = 200
	maxRoomLen         = 200
	maxToolCallRunes   = 4000
	maxToolResultRunes = 2000
)

var _ source.Source = (*Source)(nil)

// Source reads untrusted worker transcripts from a configured drop folder.
type Source struct {
	name   string
	root   string
	worker bool
}

// New returns a worker drop-folder Source configured with name, root folder,
// and worker trust flag.
func New(name, root string, worker bool) *Source {
	return &Source{name: name, root: root, worker: worker}
}

// Name returns the configured source name.
func (s *Source) Name() string { return s.name }

// List discovers ordinary .jsonl transcript files under the drop folder,
// newest first. Links at any level, special files, and other endings
// (including .zst) are ignored. Oversized or refused .jsonl files and folders
// past the path limit are omitted and reported via the returned error. A
// missing drop folder returns nil, nil.
func (s *Source) List(ctx context.Context) ([]source.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("worker list %q: %w", s.root, err)
	}
	r, err := os.OpenRoot(s.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("worker list %q: %w: %w", s.root, source.ErrRoot, pathCause(err))
	}
	defer func() { _ = r.Close() }()

	var items []source.Item
	var errs []error
	var walk func(string)
	walk = func(dirRel string) {
		if ctx.Err() != nil {
			return
		}
		f, err := openListDir(r, dirRel)
		if err != nil {
			if dirRel == "." {
				cause := errors.Unwrap(err)
				if cause == nil {
					cause = err
				}
				errs = append(errs, fmt.Errorf("worker list %q: %w: %w", s.root, source.ErrRoot, cause))
			} else {
				errs = append(errs, err)
			}
			return
		}
		if f == nil {
			if dirRel == "." {
				errs = append(errs, fmt.Errorf("worker list %q: %w", s.root, source.ErrRoot))
			}
			return
		}
		entries, err := f.ReadDir(-1)
		_ = f.Close()
		if err != nil {
			if dirRel == "." {
				errs = append(errs, fmt.Errorf("worker list %q: %w: %w", s.root, source.ErrRoot, pathCause(err)))
			} else {
				errs = append(errs, fmt.Errorf("worker list %q: %w", dirRel, pathCause(err)))
			}
			return
		}
		for _, e := range entries {
			if ctx.Err() != nil {
				return
			}
			name, t := e.Name(), e.Type()
			rel := name
			if dirRel != "." {
				rel = dirRel + "/" + name
			}
			if t&os.ModeSymlink != 0 {
				continue
			}
			if t.IsDir() {
				if len(rel) > maxIDLen {
					errs = append(errs, fmt.Errorf("worker list %q: path exceeds limit %d", rel, maxIDLen))
					continue
				}
				walk(rel)
				continue
			}
			if !t.IsRegular() || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			info, err := r.Lstat(rel)
			if err != nil {
				errs = append(errs, fmt.Errorf("worker list %q: %w", rel, pathCause(err)))
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			native, ok := nativeID(rel)
			if !ok {
				errs = append(errs, fmt.Errorf("worker list %q: refused file name", rel))
				continue
			}
			if info.Size() > MaxFileSize {
				errs = append(errs, fmt.Errorf("worker list %q: size %d exceeds limit %d", rel, info.Size(), MaxFileSize))
				continue
			}
			items = append(items, source.Item{
				ID:       core.SessionID{Source: s.name, Native: native},
				Files:    []source.File{{Rel: rel, Size: info.Size()}},
				Modified: info.ModTime(),
			})
		}
	}
	walk(".")
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("worker list %q: %w", s.root, err)
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].Modified.Equal(items[j].Modified) {
			return items[i].Modified.After(items[j].Modified)
		}
		return items[i].ID.Native < items[j].ID.Native
	})
	return items, errors.Join(errs...)
}

// Open opens a regular transcript file at the drop folder and stops with an
// error if reading exceeds MaxFileSize.
func (s *Source) Open(ctx context.Context, _ source.Item, f source.File) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("worker open %q: %w", f.Rel, err)
	}
	if _, ok := nativeID(f.Rel); !ok {
		return nil, fmt.Errorf("worker open %q: refused file name", f.Rel)
	}
	file, err := fsx.OpenRegular(s.root, f.Rel)
	if err != nil {
		return nil, fmt.Errorf("worker open %q: %w", f.Rel, err)
	}
	return &limitReader{rc: file, rel: f.Rel, left: MaxFileSize}, nil
}

type limitReader struct {
	rc   io.ReadCloser
	rel  string
	left int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.left < 0 {
		return 0, fmt.Errorf("worker open %q: file exceeds limit %d", l.rel, MaxFileSize)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if l.left == 0 {
		var probe [1]byte
		if n, err := l.rc.Read(probe[:]); n > 0 {
			l.left = -1
			return 0, fmt.Errorf("worker open %q: file exceeds limit %d", l.rel, MaxFileSize)
		} else {
			return 0, err
		}
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.rc.Read(p)
	l.left -= int64(n)
	return n, err
}

func (l *limitReader) Close() error { return l.rc.Close() }

// Cwds returns the first-line cwd of each .jsonl and .jsonl.prev-N file in it.
// Missing, relative, or invalid first lines set unplaced to true.
func (s *Source) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, true, fmt.Errorf("worker cwds %q: %w", it.ID.String(), err)
	}
	if open == nil {
		return nil, true, fmt.Errorf("worker cwds %q: nil opener", it.ID.String())
	}
	seen := map[string]bool{}
	var cwds []string
	var errs []error
	unplaced := false
	for _, f := range it.Files {
		if !isJSONLOrPrev(f.Rel) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return cwds, true, fmt.Errorf("worker cwds %q: %w", it.ID.String(), err)
		}
		rc, err := open(ctx, f)
		if err != nil {
			unplaced = true
			errs = append(errs, fmt.Errorf("worker cwds %q: %w", f.Rel, err))
			continue
		}
		line, readErr := bufio.NewReader(rc).ReadBytes('\n')
		closeErr := rc.Close()
		if readErr != nil && readErr != io.EOF {
			unplaced = true
			errs = append(errs, fmt.Errorf("worker cwds %q: %w", f.Rel, readErr))
		}
		if closeErr != nil {
			unplaced = true
			errs = append(errs, fmt.Errorf("worker cwds %q: close: %w", f.Rel, closeErr))
		}
		if readErr != nil && readErr != io.EOF {
			continue
		}
		hdr, err := parseHeader(line, f.Rel)
		if err != nil {
			unplaced = true
			continue
		}
		if !seen[hdr.Cwd] {
			seen[hdr.Cwd] = true
			cwds = append(cwds, hdr.Cwd)
		}
	}
	return cwds, unplaced || len(cwds) == 0, errors.Join(errs...)
}

type record struct {
	Type    string `json:"type"`
	Version *int   `json:"version"`
	Engine  string `json:"engine"`
	Project string `json:"project"`
	Cwd     string `json:"cwd"`
	Title   string `json:"title"`
	Job     string `json:"job"`
	Started string `json:"started"`
	Time    string `json:"time"`
	Role    string `json:"role"`
	Text    string `json:"text"`
	Tool    string `json:"tool"`
	Model   string `json:"model"`
	IsError bool   `json:"is_error"`
}

// Parse parses a worker session transcript from open. Source prefix and Worker
// trust come exclusively from Source settings, never from file contents.
func (s *Source) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("worker parse %q: %w", it.ID.String(), err)
	}
	if open == nil {
		return nil, fmt.Errorf("worker parse %q: nil opener", it.ID.String())
	}
	var mainFile *source.File
	for i := range it.Files {
		if strings.HasSuffix(it.Files[i].Rel, ".jsonl") {
			mainFile = &it.Files[i]
			break
		}
	}
	if mainFile == nil {
		return nil, fmt.Errorf("worker parse %q: no .jsonl file", it.ID.String())
	}
	rc, err := open(ctx, *mainFile)
	if err != nil {
		return nil, fmt.Errorf("worker parse %q: %w", mainFile.Rel, err)
	}
	defer func() {
		if rc != nil {
			_ = rc.Close()
		}
	}()

	br := bufio.NewReader(rc)
	line, readErr := br.ReadBytes('\n')
	if readErr != nil && readErr != io.EOF {
		return nil, fmt.Errorf("worker parse %q: %w", mainFile.Rel, readErr)
	}
	hdr, err := parseHeader(line, mainFile.Rel)
	if err != nil {
		return nil, err
	}
	room, title := hdr.Project, hdr.Title
	if len(room) > maxRoomLen {
		room = room[:maxRoomLen]
	}
	if title == "" {
		title = hdr.Job
	}
	sess := core.Session{
		ID:     core.SessionID{Source: s.name, Native: it.ID.Native},
		Engine: hdr.Engine, Room: room, Cwd: hdr.Cwd, Title: title,
		Kind: core.KindJob, Worker: s.worker, Cwds: []string{hdr.Cwd},
	}
	trackTime(&sess, hdr.Started)
	for lineNum := 1; readErr != io.EOF; lineNum++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("worker parse %q: %w", mainFile.Rel, err)
		}
		line, readErr = br.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return nil, fmt.Errorf("worker parse %q: %w", mainFile.Rel, readErr)
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var rec record
		if trimmed[0] != '{' || json.Unmarshal(trimmed, &rec) != nil {
			sess.Skipped++
			continue
		}
		switch rec.Type {
		case "turn":
			role := core.Role(rec.Role)
			if !role.Valid() {
				sess.Skipped++
				continue
			}
			ts := trackTime(&sess, rec.Time)
			model, text := rec.Model, rec.Text
			if model == "" {
				model = hdr.Model
			}
			if role == core.RoleToolCall {
				text = truncateRunes(text, maxToolCallRunes)
			} else if role == core.RoleToolResult {
				text = truncateRunes(text, maxToolResultRunes)
			}
			sess.Turns = append(sess.Turns, core.Turn{
				Seq: lineNum, Time: ts, Role: role, Tool: rec.Tool, Model: model, Text: text, IsError: rec.IsError,
			})
		case "end":
			sess.Finished = true
			trackTime(&sess, rec.Time)
		default:
			sess.Skipped++
		}
	}
	closeErr := rc.Close()
	rc = nil
	if closeErr != nil {
		return nil, fmt.Errorf("worker parse %q: close: %w", mainFile.Rel, closeErr)
	}
	return []core.Session{sess}, nil
}

func parseHeader(line []byte, rel string) (record, error) {
	trimmed := bytes.TrimSpace(line)
	var h record
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &h) != nil || h.Type != "session" {
		return record{}, fmt.Errorf("worker %q: invalid first line", rel)
	}
	if h.Version == nil {
		return record{}, fmt.Errorf("worker %q: invalid first line: missing version", rel)
	}
	if *h.Version != 1 {
		return record{}, fmt.Errorf("worker %q: unsupported version %d", rel, *h.Version)
	}
	if !isTokenChars(h.Engine, true) || !isTokenChars(h.Project, true) || !filepath.IsAbs(h.Cwd) || strings.ContainsRune(h.Cwd, 0) {
		return record{}, fmt.Errorf("worker %q: invalid first line", rel)
	}
	return h, nil
}

func nativeID(rel string) (string, bool) {
	stem, ok := strings.CutSuffix(rel, ".jsonl")
	if !ok || stem == "" || len(stem) > maxIDLen {
		return "", false
	}
	for _, part := range strings.Split(stem, "/") {
		if part == "" || part[0] == '.' || !isTokenChars(part, false) {
			return "", false
		}
	}
	return strings.ReplaceAll(stem, "/", "~"), true
}

func isTokenChars(s string, allowSlash bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || (allowSlash && c == '/')
		if !ok {
			return false
		}
	}
	return true
}

func isJSONLOrPrev(rel string) bool {
	if strings.HasSuffix(rel, ".jsonl") {
		return true
	}
	idx := strings.LastIndex(rel, ".jsonl.prev-")
	if idx < 0 {
		return false
	}
	digits := rel[idx+len(".jsonl.prev-"):]
	return digits != "" && strings.Trim(digits, "0123456789") == ""
}

func trackTime(s *core.Session, raw string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	t = t.UTC()
	if s.Started.IsZero() || t.Before(s.Started) {
		s.Started = t
	}
	if s.Ended.IsZero() || t.After(s.Ended) {
		s.Ended = t
	}
	return t
}

func openListDir(r *os.Root, dirRel string) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_DIRECTORY
	if dirRel != "." {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := r.OpenFile(dirRel, flags, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return nil, nil
		}
		if dirRel != "." {
			if lfi, lerr := r.Lstat(dirRel); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
				return nil, nil
			}
		}
		return nil, fmt.Errorf("worker list %q: %w", dirRel, pathCause(err))
	}
	if dirRel != "." {
		lfi, lerr := r.Lstat(dirRel)
		if lerr != nil {
			_ = f.Close()
			if errors.Is(lerr, syscall.ELOOP) || errors.Is(lerr, syscall.ENOTDIR) {
				return nil, nil
			}
			return nil, fmt.Errorf("worker list %q: %w", dirRel, pathCause(lerr))
		}
		if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
			_ = f.Close()
			return nil, nil
		}
		fi, ferr := f.Stat()
		if ferr != nil {
			_ = f.Close()
			return nil, fmt.Errorf("worker list %q: %w", dirRel, pathCause(ferr))
		}
		if !os.SameFile(lfi, fi) {
			_ = f.Close()
			return nil, nil
		}
	}
	return f, nil
}

func pathCause(err error) error {
	for {
		var pe *os.PathError
		if !errors.As(err, &pe) || pe.Err == nil || pe.Err == err {
			return err
		}
		err = pe.Err
	}
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}
