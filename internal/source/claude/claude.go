package claude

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

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/source"
)

// Compile-time check that *Source satisfies source.Source.
var _ source.Source = (*Source)(nil)

// Source reads Claude Code session transcripts from a configured root folder.
type Source struct {
	name   string
	root   string
	worker bool
}

// New returns a Claude Code Source configured with name, root folder, and
// worker trust flag.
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

// List discovers Claude Code sessions under the configured root, newest first.
// Only ordinary files matching session transcripts, subagent files, metadata,
// and tool results are included; symlinks and other files are never followed or opened.
func (s *Source) List(ctx context.Context) ([]source.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("claude list %s: %w", s.root, err)
	}
	projects, err := os.ReadDir(s.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("claude list %s: %w: %w", s.root, source.ErrRoot, err)
	}

	byStem := map[string]*source.Item{}
	addFile := func(stem, rel string, info os.FileInfo) {
		it, ok := byStem[stem]
		if !ok {
			it = &source.Item{ID: core.SessionID{Source: s.name, Native: stem}}
			byStem[stem] = it
		}
		it.Files = append(it.Files, source.File{Rel: rel, Size: info.Size()})
		if info.ModTime().After(it.Modified) {
			it.Modified = info.ModTime()
		}
	}

	var errs []error
	for _, pe := range projects {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("claude list %s: %w", s.root, err)
		}
		if !pe.Type().IsDir() || pe.Name() == "memory" {
			continue
		}
		projName := pe.Name()
		projPath := filepath.Join(s.root, projName)
		entries, err := os.ReadDir(projPath)
		if err != nil {
			errs = append(errs, fmt.Errorf("claude list %s: %w", projPath, err))
			continue
		}
		for _, e := range entries {
			t := e.Type()
			if t&os.ModeSymlink != 0 {
				continue
			}
			name := e.Name()
			if t.IsRegular() {
				if !strings.HasSuffix(name, ".jsonl") {
					continue
				}
				stem := strings.TrimSuffix(name, ".jsonl")
				if !(core.SessionID{Source: s.name, Native: stem}).Valid() {
					continue
				}
				info, err := e.Info()
				if err != nil {
					errs = append(errs, fmt.Errorf("claude list %s: %w", filepath.Join(projPath, name), err))
					continue
				}
				if !info.Mode().IsRegular() {
					continue
				}
				addFile(stem, projName+"/"+name, info)
			} else if t.IsDir() && name != "memory" {
				if !(core.SessionID{Source: s.name, Native: name}).Valid() {
					continue
				}
				walkStemDir(ctx, filepath.Join(projPath, name), projName, name, "", addFile, &errs)
			}
		}
	}

	items := make([]source.Item, 0, len(byStem))
	for _, it := range byStem {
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

func walkStemDir(ctx context.Context, dirPath, projName, stem, subRel string, add func(stem, rel string, info os.FileInfo), errs *[]error) {
	if ctx.Err() != nil {
		return
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("claude list %s: %w", dirPath, err))
		return
	}
	for _, e := range entries {
		t := e.Type()
		if t&os.ModeSymlink != 0 {
			continue
		}
		name := e.Name()
		childRel := name
		if subRel != "" {
			childRel = subRel + "/" + name
		}
		childPath := filepath.Join(dirPath, name)
		if t.IsDir() {
			walkStemDir(ctx, childPath, projName, stem, childRel, add, errs)
			continue
		}
		if !t.IsRegular() {
			continue
		}
		if !strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".meta.json") && !strings.HasPrefix(childRel, "tool-results/") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			*errs = append(*errs, fmt.Errorf("claude list %s: %w", childPath, err))
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		add(stem, projName+"/"+stem+"/"+childRel, info)
	}
}

// Open opens a regular file belonging to a Claude Code session at the source.
func (s *Source) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("claude open %s: %w", f.Rel, err)
	}
	rc, err := fsx.OpenRegular(s.root, f.Rel)
	if err != nil {
		return nil, fmt.Errorf("claude open %s: %w", f.Rel, err)
	}
	return rc, nil
}

// Cwds extracts every top-level cwd referenced across all *.jsonl and
// *.jsonl.prev-N files of it. It returns source.Unplaced when placement cannot
// be determined (unreadable file, close error, conversation record without a
// cwd, or no cwds at all), source.MainGone when everything else is fine but
// none of it's files is the main conversation (NATIVE.jsonl or
// NATIVE.jsonl.prev-N), and source.Placed otherwise.
func (s *Source) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, source.Placement, error) {
	if err := ctx.Err(); err != nil {
		return nil, source.Unplaced, fmt.Errorf("claude cwds %s: %w", it.ID, err)
	}
	if open == nil {
		return nil, source.Unplaced, fmt.Errorf("claude cwds %s: nil opener", it.ID)
	}
	seen := map[string]bool{}
	var cwds []string
	var errs []error
	unplaced := false
	hasMain := false

	for _, f := range it.Files {
		if !isJSONLOrPrev(f.Rel) {
			continue
		}
		if isMainJSONLOrPrev(f.Rel, it.ID.Native) {
			hasMain = true
		}
		if err := ctx.Err(); err != nil {
			return cwds, source.Unplaced, fmt.Errorf("claude cwds %s: %w", it.ID, err)
		}
		rc, err := open(ctx, f)
		if err != nil {
			unplaced = true
			errs = append(errs, fmt.Errorf("claude cwds %s/%s: %w", it.ID, f.Rel, err))
			continue
		}
		err = readJSONLLines(rc, func(line []byte, _ bool) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 || trimmed[0] != '{' {
				return
			}
			var rec struct {
				Type    string          `json:"type"`
				Cwd     string          `json:"cwd"`
				Message json.RawMessage `json:"message"`
			}
			if json.Unmarshal(trimmed, &rec) != nil {
				return
			}
			if rec.Cwd != "" && !seen[rec.Cwd] {
				seen[rec.Cwd] = true
				cwds = append(cwds, rec.Cwd)
			}
			if carriesConversation(rec.Type, rec.Message) && rec.Cwd == "" {
				unplaced = true
			}
		})
		closeErr := rc.Close()
		if err != nil {
			unplaced = true
			errs = append(errs, fmt.Errorf("claude cwds %s/%s: %w", it.ID, f.Rel, err))
		}
		if closeErr != nil {
			unplaced = true
			errs = append(errs, fmt.Errorf("claude cwds %s/%s: close: %w", it.ID, f.Rel, closeErr))
		}
	}
	if unplaced || len(cwds) == 0 {
		return cwds, source.Unplaced, errors.Join(errs...)
	}
	if !hasMain {
		return cwds, source.MainGone, errors.Join(errs...)
	}
	return cwds, source.Placed, errors.Join(errs...)
}

func isJSONLOrPrev(rel string) bool {
	if strings.HasSuffix(rel, ".jsonl") {
		return true
	}
	idx := strings.LastIndex(rel, ".jsonl.prev-")
	if idx < 0 {
		return false
	}
	return isDigits(rel[idx+len(".jsonl.prev-"):])
}

func isMainJSONLOrPrev(rel, native string) bool {
	if native == "" {
		return false
	}
	parts := strings.Split(rel, "/")
	var name string
	switch len(parts) {
	case 1:
		name = parts[0]
	case 2:
		if parts[0] == "" || parts[0] == "." || parts[0] == ".." {
			return false
		}
		name = parts[1]
	default:
		return false
	}
	if name == native+".jsonl" {
		return true
	}
	prefix := native + ".jsonl.prev-"
	return strings.HasPrefix(name, prefix) && isDigits(name[len(prefix):])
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

func carriesConversation(typ string, msg json.RawMessage) bool {
	if typ == "api-request" || typ == "api-request-blob" {
		return false
	}
	switch typ {
	case "user", "assistant", "system", "attachment":
		return true
	}
	trimmed := bytes.TrimSpace(msg)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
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
