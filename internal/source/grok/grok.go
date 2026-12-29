package grok

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/source"
)

const (
	chatHistoryFile = "chat_history.jsonl"
	updatesFile     = "updates.jsonl"
	summaryFile     = "summary.json"
	maxSummaryBytes = 4 << 20
)

// Compile-time check that *Source satisfies source.Source.
var _ source.Source = (*Source)(nil)

// Source reads Grok CLI session transcripts from a configured root folder.
type Source struct {
	name   string
	root   string
	worker bool
}

// New returns a Grok Source configured with name, root folder, and worker trust flag.
func New(name, root string, worker bool) *Source {
	return &Source{
		name:   name,
		root:   root,
		worker: worker,
	}
}

// Name returns the configured source name.
func (s *Source) Name() string {
	return s.name
}

// List discovers Grok sessions under the configured root, newest first.
// Only ordinary files named chat_history.jsonl, updates.jsonl, or summary.json
// inside ENCODED-FOLDER/ID/ are included, and only when chat_history.jsonl exists.
// Symlinks and all other files are never followed, stated, or opened.
func (s *Source) List(ctx context.Context) ([]source.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("grok list %s: %w", s.root, err)
	}
	r, err := os.OpenRoot(s.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("grok list %s: %w: %w", s.root, source.ErrRoot, pathCause(err))
	}
	defer func() { _ = r.Close() }()

	rootDir, err := openListDir(r, ".")
	if err != nil {
		return nil, fmt.Errorf("grok list %s: %w: %w", s.root, source.ErrRoot, err)
	}
	if rootDir == nil {
		return nil, fmt.Errorf("grok list %s: %w", s.root, source.ErrRoot)
	}
	encEntries, err := rootDir.ReadDir(-1)
	_ = rootDir.Close()
	if err != nil {
		return nil, fmt.Errorf("grok list %s: %w: %w", s.root, source.ErrRoot, pathCause(err))
	}

	byID := map[string]*source.Item{}
	var errs []error
	for _, encEnt := range encEntries {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("grok list %s: %w", s.root, err)
		}
		if encEnt.Type()&os.ModeSymlink != 0 || !encEnt.Type().IsDir() {
			continue
		}
		encName := encEnt.Name()
		encDir, err := openListDir(r, encName)
		if err != nil {
			errs = append(errs, fmt.Errorf("grok list %s: %w", encName, err))
			continue
		}
		if encDir == nil {
			continue
		}
		idEntries, err := encDir.ReadDir(-1)
		_ = encDir.Close()
		if err != nil {
			errs = append(errs, fmt.Errorf("grok list %s: %w", encName, pathCause(err)))
			continue
		}
		for _, idEnt := range idEntries {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("grok list %s: %w", s.root, err)
			}
			if idEnt.Type()&os.ModeSymlink != 0 || !idEnt.Type().IsDir() {
				continue
			}
			id := idEnt.Name()
			if !(core.SessionID{Source: s.name, Native: id}).Valid() {
				continue
			}
			dirRel := encName + "/" + id
			sessDir, err := openListDir(r, dirRel)
			if err != nil {
				errs = append(errs, fmt.Errorf("grok list %s: %w", dirRel, err))
				continue
			}
			if sessDir == nil {
				continue
			}
			fileEntries, err := sessDir.ReadDir(-1)
			_ = sessDir.Close()
			if err != nil {
				errs = append(errs, fmt.Errorf("grok list %s: %w", dirRel, pathCause(err)))
				continue
			}

			var found []struct {
				rel  string
				info os.FileInfo
			}
			hasHistory := false
			for _, fe := range fileEntries {
				base := fe.Name()
				if !isAllowedBase(base) {
					continue
				}
				if fe.Type()&os.ModeSymlink != 0 || !fe.Type().IsRegular() {
					continue
				}
				rel := dirRel + "/" + base
				info, err := r.Lstat(rel)
				if err != nil {
					errs = append(errs, fmt.Errorf("grok list %s: %w", rel, pathCause(err)))
					continue
				}
				if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
					continue
				}
				found = append(found, struct {
					rel  string
					info os.FileInfo
				}{rel: rel, info: info})
				if base == chatHistoryFile {
					hasHistory = true
				}
			}
			if !hasHistory {
				continue
			}

			it, ok := byID[id]
			if !ok {
				it = &source.Item{ID: core.SessionID{Source: s.name, Native: id}}
				byID[id] = it
			}
			for _, f := range found {
				it.Files = append(it.Files, source.File{Rel: f.rel, Size: f.info.Size()})
				if f.info.ModTime().After(it.Modified) {
					it.Modified = f.info.ModTime()
				}
			}
		}
	}

	items := make([]source.Item, 0, len(byID))
	for _, it := range byID {
		sort.Slice(it.Files, func(i, j int) bool { return it.Files[i].Rel < it.Files[j].Rel })
		items = append(items, *it)
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].Modified.Equal(items[j].Modified) {
			return items[i].Modified.After(items[j].Modified)
		}
		return items[i].ID.Native < items[j].ID.Native
	})
	return items, errors.Join(errs...)
}

// Open opens one of the three allowed ordinary files (chat_history.jsonl,
// updates.jsonl, or summary.json) belonging to a Grok session at the source.
func (s *Source) Open(ctx context.Context, _ source.Item, f source.File) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("grok open %s: %w", f.Rel, err)
	}
	if !isAllowedSourceRel(f.Rel) {
		return nil, fmt.Errorf("grok open %s: refused file name", f.Rel)
	}
	rc, err := fsx.OpenRegular(s.root, f.Rel)
	if err != nil {
		return nil, fmt.Errorf("grok open %s: %w", f.Rel, err)
	}
	return rc, nil
}

// Cwds returns every folder referenced by it: both the percent-decoded session
// directory name (when absolute) and info.cwd from summary.json. Placement is
// source.Unplaced when summary.json is missing, invalid, lacks info.cwd, marks
// session_kind as "subagent", or when neither gives an absolute path or no chat
// history file is present.
func (s *Source) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, source.Placement, error) {
	if err := ctx.Err(); err != nil {
		return nil, source.Unplaced, fmt.Errorf("grok cwds %s: %w", it.ID, err)
	}
	if open == nil {
		return nil, source.Unplaced, fmt.Errorf("grok cwds %s: nil opener", it.ID)
	}

	var (
		folderCwds  []string
		summaryCwds []string
		seenFolder  = map[string]bool{}
		seenSummary = map[string]bool{}
		hasHistory  bool
		hasSummary  bool
		unplaced    bool
		errs        []error
	)

	for _, f := range it.Files {
		encFolder, _, base, ok := splitSessionRel(f.Rel)
		if !ok || !isRecognizedFile(base) {
			continue
		}
		if isChatHistoryOrPrev(base) {
			hasHistory = true
		}
		if dir, ok := decodeFolder(encFolder); ok && !seenFolder[dir] {
			seenFolder[dir] = true
			folderCwds = append(folderCwds, dir)
		}
		if base != summaryFile {
			continue
		}
		hasSummary = true
		if err := ctx.Err(); err != nil {
			return mergeCwds(summaryCwds, folderCwds), source.Unplaced, fmt.Errorf("grok cwds %s: %w", it.ID, err)
		}
		sum, valid, err := readSummary(ctx, open, f)
		if err != nil {
			unplaced = true
			errs = append(errs, fmt.Errorf("grok cwds %s/%s: %w", it.ID, f.Rel, err))
			continue
		}
		if !valid {
			unplaced = true
			continue
		}
		if sum.SessionKind == "subagent" {
			unplaced = true
		}
		if sum.Info == nil || strings.TrimSpace(sum.Info.Cwd) == "" {
			unplaced = true
			continue
		}
		if filepath.IsAbs(sum.Info.Cwd) && !strings.ContainsRune(sum.Info.Cwd, 0) {
			if !seenSummary[sum.Info.Cwd] {
				seenSummary[sum.Info.Cwd] = true
				summaryCwds = append(summaryCwds, sum.Info.Cwd)
			}
		} else {
			unplaced = true
		}
	}

	cwds := mergeCwds(summaryCwds, folderCwds)
	if !hasSummary || !hasHistory || len(cwds) == 0 || unplaced {
		return cwds, source.Unplaced, errors.Join(errs...)
	}
	return cwds, source.Placed, errors.Join(errs...)
}

func mergeCwds(summaryCwds, folderCwds []string) []string {
	seen := make(map[string]bool, len(summaryCwds)+len(folderCwds))
	var out []string
	for _, list := range [][]string{summaryCwds, folderCwds} {
		for _, c := range list {
			if c == "" || seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

func readSummary(ctx context.Context, open source.Opener, f source.File) (summaryDoc, bool, error) {
	rc, err := open(ctx, f)
	if err != nil {
		return summaryDoc{}, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, maxSummaryBytes+1))
	closeErr := rc.Close()
	if readErr != nil {
		return summaryDoc{}, false, readErr
	}
	if closeErr != nil {
		return summaryDoc{}, false, closeErr
	}
	if len(data) > maxSummaryBytes {
		return summaryDoc{}, false, nil
	}
	var sum summaryDoc
	if json.Unmarshal(data, &sum) != nil {
		return summaryDoc{}, false, nil
	}
	return sum, true, nil
}

func isAllowedBase(base string) bool {
	return base == chatHistoryFile || base == updatesFile || base == summaryFile
}

func isAllowedSourceRel(rel string) bool {
	_, _, base, ok := splitSessionRel(rel)
	return ok && isAllowedBase(base)
}

func splitSessionRel(rel string) (encFolder, id, base string, ok bool) {
	if strings.ContainsAny(rel, "\\\x00") {
		return "", "", "", false
	}
	parts := strings.Split(rel, "/")
	if len(parts) != 3 {
		return "", "", "", false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", "", "", false
		}
	}
	return parts[0], parts[1], parts[2], true
}

func isChatHistoryOrPrev(base string) bool {
	if base == chatHistoryFile {
		return true
	}
	prefix := chatHistoryFile + ".prev-"
	return strings.HasPrefix(base, prefix) && isDigits(base[len(prefix):])
}

func isUpdatesOrPrev(base string) bool {
	if base == updatesFile {
		return true
	}
	prefix := updatesFile + ".prev-"
	return strings.HasPrefix(base, prefix) && isDigits(base[len(prefix):])
}

func isRecognizedFile(base string) bool {
	return base == summaryFile || isChatHistoryOrPrev(base) || isUpdatesOrPrev(base)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func decodeFolder(enc string) (string, bool) {
	dec, err := url.PathUnescape(enc)
	if err != nil || dec == "" || !filepath.IsAbs(dec) || strings.ContainsRune(dec, 0) {
		return "", false
	}
	return dec, true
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
		return nil, pathCause(err)
	}
	if dirRel != "." {
		lfi, lerr := r.Lstat(dirRel)
		if lerr != nil {
			_ = f.Close()
			if errors.Is(lerr, syscall.ELOOP) || errors.Is(lerr, syscall.ENOTDIR) {
				return nil, nil
			}
			return nil, pathCause(lerr)
		}
		if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
			_ = f.Close()
			return nil, nil
		}
		fi, ferr := f.Stat()
		if ferr != nil {
			_ = f.Close()
			return nil, pathCause(ferr)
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

func readJSONLLines(r io.Reader, fn func(line []byte, hasNL bool)) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if err == nil {
			fn(line, true)
			continue
		}
		if err == io.EOF {
			if len(line) > 0 {
				fn(line, false)
			}
			return nil
		}
		return err
	}
}
