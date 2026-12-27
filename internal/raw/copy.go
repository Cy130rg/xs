package raw

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/lock"
	"xs/internal/source"
)

const chunkSize = 8 << 20

// ScrubFunc scrubs sensitive bytes before a raw copy is written to disk.
type ScrubFunc func(data []byte) ([]byte, error)

// Copy copies new or changed bytes of it from src into dataDir/raw/ after
// scrubbing, under the caller's held lock, reporting whether any byte changed.
func Copy(ctx context.Context, held *lock.Held, dataDir string, src source.Source, it source.Item, scrub ScrubFunc) (bool, error) {
	return copyItem(ctx, held, dataDir, src, it, scrub, nil)
}

func copyItem(ctx context.Context, held *lock.Held, dataDir string, src source.Source, it source.Item, scrub ScrubFunc, afterStep func(string) error) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("raw copy: %w", err)
	}
	if held == nil || dataDir == "" || src == nil || scrub == nil || !it.ID.Valid() {
		return false, fmt.Errorf("raw copy: invalid argument or nil lock/source/scrub")
	}
	for _, f := range it.Files {
		if _, err := rawRel(it.ID, f.Rel); err != nil {
			return false, fmt.Errorf("raw copy %s: %w", it.ID, err)
		}
	}
	st, err := LoadState(ctx, dataDir, it.ID)
	if err != nil {
		return false, err
	}
	step := func(name string) error {
		if afterStep == nil {
			return nil
		}
		return afterStep(name)
	}
	changed, err := finishPendingRewrites(dataDir, st, step)
	if err != nil {
		return changed, err
	}
	for _, f := range it.Files {
		var fc bool
		if strings.HasSuffix(f.Rel, ".jsonl") {
			fc, err = copyJSONL(ctx, held, dataDir, src, it, f, scrub, &st, step)
		} else {
			fc, err = copySide(ctx, held, dataDir, src, it, f, scrub, &st, step)
		}
		changed = changed || fc
		if err != nil {
			return changed, err
		}
	}
	if len(st.Files) > 0 {
		var seen map[string]int64
		for _, f := range it.Files {
			idx := findFile(st, f.Rel)
			if idx < 0 || st.Files[idx].SourceOffset != f.Size {
				if seen == nil {
					seen = make(map[string]int64)
				}
				seen[f.Rel] = f.Size
			}
		}
		if !maps.Equal(st.Seen, seen) || !st.Updated.Equal(it.Modified) {
			st.Seen = seen
			st.Updated = it.Modified
			if err := SaveState(ctx, held, dataDir, st); err != nil {
				return changed, err
			}
		}
	}
	return changed, nil
}

func copyJSONL(ctx context.Context, held *lock.Held, dataDir string, src source.Source, it source.Item, f source.File, scrub ScrubFunc, st *State, step func(string) error) (bool, error) {
	rel, err := rawRel(it.ID, f.Rel)
	if err != nil {
		return false, fmt.Errorf("raw copy %s: %w", it.ID, err)
	}
	idx := findFile(*st, f.Rel)
	var old FileProgress
	if idx >= 0 {
		old = st.Files[idx]
	}
	rc, head, stream, rewritten, err := openJSONL(ctx, src, it, f, old, idx >= 0)
	if err != nil {
		return false, fmt.Errorf("raw copy %s/%s: %w", it.ID, f.Rel, err)
	}
	defer func() { _ = rc.Close() }()

	tmp := make([]byte, 64<<10)
	buf, eof, err := readPiece(ctx, stream, nil, tmp)
	if err != nil {
		return false, fmt.Errorf("raw copy %s/%s: %w", it.ID, f.Rel, err)
	}
	nl := bytes.LastIndexByte(buf, '\n')
	if nl < 0 && !rewritten {
		return false, nil
	}
	if err := unpackIfNeeded(ctx, held, dataDir, it.ID, st); err != nil {
		return false, err
	}
	dst, err := mkdirRaw(dataDir, rel)
	if err != nil {
		return false, err
	}
	saveStep := func(name string) error {
		st.Updated = it.Modified
		if err := SaveState(ctx, held, dataDir, *st); err != nil {
			return err
		}
		return step(name)
	}
	idx = findFile(*st, f.Rel)
	startOff, copyOff, changed := old.SourceOffset, old.CopyLength, false
	if rewritten {
		startOff, copyOff = 0, 0
		prevRel := nextPrevRel(*st, f.Rel)
		prevRaw, _ := rawRel(it.ID, prevRel)
		prevPath := filepath.Join(dataDir, prevRaw)
		st.Files[idx].Rel = prevRel
		st.Files = append(st.Files, FileProgress{Rel: f.Rel})
		idx = len(st.Files) - 1
		if err := saveStep("rewrite-state"); err != nil {
			return false, err
		}
		if err := os.Rename(dst, prevPath); err != nil {
			return false, err
		}
		changed = true
		if err := step("rewrite-rename"); err != nil {
			return true, err
		}
	} else if idx < 0 {
		st.Files = append(st.Files, FileProgress{Rel: f.Rel})
		idx = len(st.Files) - 1
		if err := saveStep("reserve"); err != nil {
			return false, err
		}
	}
	var srcAdv, copyAdv int64
	if err := fsx.AppendAt(dst, copyOff, func(w io.Writer) error {
		for {
			if nl >= 0 {
				scrubbed, scrubErr := scrub(buf[: nl+1 : nl+1])
				if scrubErr != nil {
					return fmt.Errorf("scrub: %w", scrubErr)
				}
				if _, writeErr := w.Write(scrubbed); writeErr != nil {
					return writeErr
				}
				srcAdv += int64(nl + 1)
				copyAdv += int64(len(scrubbed))
				buf = buf[:copy(buf, buf[nl+1:])]
			}
			if eof {
				return nil
			}
			var readErr error
			if buf, eof, readErr = readPiece(ctx, stream, buf, tmp); readErr != nil {
				return readErr
			}
			nl = bytes.LastIndexByte(buf, '\n')
		}
	}); err != nil {
		return changed, fmt.Errorf("raw copy %s/%s: %w", it.ID, f.Rel, err)
	}
	if err := step("write"); err != nil {
		return true, err
	}
	newSrcOff := startOff + srcAdv
	newHeadLen := min(len(head), int(min(int64(headSize), newSrcOff)))
	newHeadHash := ""
	if newSrcOff > 0 {
		newHeadHash = sha256Hex(head[:newHeadLen])
	}
	st.Files[idx] = FileProgress{Rel: f.Rel, SourceOffset: newSrcOff, CopyLength: copyOff + copyAdv, HeadHash: newHeadHash, HeadLen: newHeadLen}
	return true, saveStep("commit")
}

func copySide(ctx context.Context, held *lock.Held, dataDir string, src source.Source, it source.Item, f source.File, scrub ScrubFunc, st *State, step func(string) error) (bool, error) {
	rel, err := rawRel(it.ID, f.Rel)
	if err != nil {
		return false, fmt.Errorf("raw copy %s: %w", it.ID, err)
	}
	rc, err := src.Open(ctx, it, f)
	if err != nil {
		return false, fmt.Errorf("raw copy %s/%s: %w", it.ID, f.Rel, err)
	}
	data, readErr := io.ReadAll(rc)
	if err := rc.Close(); readErr != nil {
		return false, fmt.Errorf("raw copy %s/%s: %w", it.ID, f.Rel, readErr)
	} else if err != nil {
		return false, fmt.Errorf("raw copy %s/%s: %w", it.ID, f.Rel, err)
	}
	sum := sha256Hex(data)
	headLen := min(len(data), headSize)
	headHash := sum
	if len(data) > headSize {
		headHash = sha256Hex(data[:headLen])
	}
	if idx := findFile(*st, f.Rel); idx >= 0 {
		if old := st.Files[idx]; old.Sum != "" && old.Sum == sum {
			return false, nil
		}
	}
	scrubbed, err := scrub(data)
	if err != nil {
		return false, fmt.Errorf("raw copy %s/%s: scrub: %w", it.ID, f.Rel, err)
	}
	if err := unpackIfNeeded(ctx, held, dataDir, it.ID, st); err != nil {
		return false, err
	}
	dst, err := mkdirRaw(dataDir, rel)
	if err != nil {
		return false, err
	}
	saveStep := func(name string) error {
		st.Updated = it.Modified
		if err := SaveState(ctx, held, dataDir, *st); err != nil {
			return err
		}
		return step(name)
	}
	idx := findFile(*st, f.Rel)
	if idx < 0 {
		st.Files = append(st.Files, FileProgress{Rel: f.Rel})
		idx = len(st.Files) - 1
		if err := saveStep("reserve"); err != nil {
			return false, err
		}
	}
	if err := fsx.WriteAtomic(dst, func(w io.Writer) error { _, err := w.Write(scrubbed); return err }); err != nil {
		return false, fmt.Errorf("raw copy %s/%s: %w", it.ID, f.Rel, err)
	}
	if err := step("write"); err != nil {
		return true, err
	}
	st.Files[idx] = FileProgress{Rel: f.Rel, SourceOffset: int64(len(data)), CopyLength: int64(len(scrubbed)), HeadHash: headHash, HeadLen: headLen, Sum: sum}
	return true, saveStep("commit")
}

func openJSONL(ctx context.Context, src source.Source, it source.Item, f source.File, old FileProgress, known bool) (io.ReadCloser, []byte, io.Reader, bool, error) {
	rc, err := src.Open(ctx, it, f)
	if err != nil {
		return nil, nil, nil, false, err
	}
	head, err := readHead(rc)
	if err != nil {
		_ = rc.Close()
		return nil, nil, nil, false, err
	}
	rewritten, err := isRewritten(rc, head, old, known)
	if err != nil {
		_ = rc.Close()
		return nil, nil, nil, false, err
	}
	if rewritten {
		if s, ok := rc.(io.Seeker); ok {
			_, err = s.Seek(0, io.SeekStart)
		} else {
			_ = rc.Close()
			rc, err = src.Open(ctx, it, f)
		}
		if err == nil {
			head, err = readHead(rc)
		}
		if err != nil {
			if rc != nil {
				_ = rc.Close()
			}
			return nil, nil, nil, false, err
		}
		return rc, head, io.MultiReader(bytes.NewReader(head), rc), true, nil
	}
	if known && old.SourceOffset >= int64(len(head)) {
		return rc, head, rc, false, nil
	}
	if known {
		return rc, head, io.MultiReader(bytes.NewReader(head[old.SourceOffset:]), rc), false, nil
	}
	return rc, head, io.MultiReader(bytes.NewReader(head), rc), false, nil
}

func readHead(r io.Reader) ([]byte, error) {
	buf := make([]byte, headSize)
	n, err := io.ReadFull(r, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

func isRewritten(rc io.Reader, head []byte, old FileProgress, known bool) (bool, error) {
	if !known || old.SourceOffset == 0 {
		return false, nil
	}
	if len(head) < old.HeadLen || (old.HeadLen > 0 && sha256Hex(head[:old.HeadLen]) != old.HeadHash) {
		return true, nil
	}
	if old.SourceOffset <= int64(len(head)) {
		return false, nil
	}
	if s, ok := rc.(io.Seeker); ok {
		end, err := s.Seek(0, io.SeekEnd)
		if err != nil {
			return false, err
		}
		if end < old.SourceOffset {
			return true, nil
		}
		_, err = s.Seek(old.SourceOffset, io.SeekStart)
		return false, err
	}
	_, err := io.CopyN(io.Discard, rc, old.SourceOffset-int64(len(head)))
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

func readPiece(ctx context.Context, r io.Reader, buf, tmp []byte) ([]byte, bool, error) {
	for len(buf) < chunkSize || bytes.LastIndexByte(buf, '\n') < 0 {
		if err := ctx.Err(); err != nil {
			return buf, false, err
		}
		n, err := r.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if errors.Is(err, io.EOF) {
			return buf, true, nil
		}
		if err != nil {
			return buf, false, err
		}
	}
	return buf, false, nil
}

func unpackIfNeeded(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, st *State) error {
	if !st.Packed {
		return nil
	}
	if err := Unpack(ctx, held, dataDir, id); err != nil {
		return err
	}
	reloaded, err := LoadState(ctx, dataDir, id)
	if err == nil {
		*st = reloaded
	}
	return err
}

func finishPendingRewrites(dataDir string, st State, step func(string) error) (bool, error) {
	if st.Packed {
		return false, nil
	}
	best := map[string]struct {
		n   int
		rel string
	}{}
	for _, fp := range st.Files {
		if base, n, ok := splitPrev(fp.Rel); ok && n > best[base].n {
			best[base] = struct {
				n   int
				rel string
			}{n, fp.Rel}
		}
	}
	changed := false
	for base, prev := range best {
		bRel, err1 := rawRel(st.ID, base)
		pRel, err2 := rawRel(st.ID, prev.rel)
		if err1 != nil || err2 != nil {
			return changed, errors.Join(err1, err2)
		}
		bp, err := mkdirRaw(dataDir, bRel)
		if err != nil {
			return changed, err
		}
		pp := filepath.Join(dataDir, pRel)
		if _, err := os.Lstat(pp); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return changed, err
		}
		if _, err := os.Lstat(bp); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return changed, err
		}
		if err := os.Rename(bp, pp); err != nil {
			return changed, err
		}
		changed = true
		if err := step("rewrite-rename"); err != nil {
			return true, err
		}
	}
	return changed, nil
}

func splitPrev(rel string) (string, int, bool) {
	i := strings.LastIndex(rel, ".prev-")
	if i <= 0 {
		return "", 0, false
	}
	s := rel[i+len(".prev-"):]
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || strconv.Itoa(n) != s {
		return "", 0, false
	}
	return rel[:i], n, true
}

func nextPrevRel(st State, rel string) string {
	for n := 1; ; n++ {
		if cand := fmt.Sprintf("%s.prev-%d", rel, n); findFile(st, cand) < 0 {
			return cand
		}
	}
}

func mkdirRaw(dataDir, rel string) (string, error) {
	if err := fsx.MkdirPrivate(dataDir); err != nil {
		return "", err
	}
	cur := dataDir
	for _, part := range strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/") {
		cur = filepath.Join(cur, part)
		if err := fsx.MkdirPrivate(cur); err != nil {
			return "", err
		}
	}
	dst := filepath.Join(dataDir, rel)
	if fi, err := os.Lstat(dst); err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular()) {
		return "", fmt.Errorf("raw path %q: not a regular file", rel)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return dst, nil
}
