package raw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/lock"
)

// Rewrite passes every file named in id's state through scrub (handling plain
// and compressed sessions) under the caller's held lock, keeping source metadata
// and Updated unchanged.
func Rewrite(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, scrub ScrubFunc) error {
	return rewriteSession(ctx, held, dataDir, id, scrub, nil)
}

func rewriteSession(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, scrub ScrubFunc, afterStep func(string) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("raw rewrite: %w", err)
	}
	if held == nil || scrub == nil || dataDir == "" || !id.Valid() {
		return fmt.Errorf("raw rewrite: nil lock, nil scrub, empty data dir, or invalid session id %q", id)
	}
	st, hadPending, err := loadStateResolved(ctx, dataDir, id)
	if err != nil || len(st.Files) == 0 {
		return err
	}
	wasPacked := st.Packed
	if wasPacked {
		if err := Unpack(ctx, held, dataDir, id); err != nil {
			return err
		}
		st, hadPending, err = loadStateResolved(ctx, dataDir, id)
		if err != nil {
			return err
		}
		if err := callStep(afterStep, "unpack"); err != nil {
			return err
		}
	}
	if _, err := finishPendingRewrites(dataDir, st, func(s string) error { return callStep(afterStep, s) }); err != nil {
		return err
	}
	var errs []error
	stateSaved := false
	for i := range st.Files {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("raw rewrite %s: %w", id, err)
		}
		saved, fatal, err := rewriteFile(ctx, held, dataDir, id, &st, i, scrub, afterStep)
		stateSaved = stateSaved || saved
		if fatal {
			return err
		}
		errs = append(errs, err)
	}
	if hadPending && !stateSaved && ctx.Err() == nil {
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			return err
		}
	}
	if wasPacked && ctx.Err() == nil {
		if err := Pack(ctx, held, dataDir, id); err != nil {
			errs = append(errs, err)
		} else if err := callStep(afterStep, "pack"); err != nil {
			return err
		}
	}
	return errors.Join(errs...)
}

func rewriteFile(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, st *State, idx int, scrub ScrubFunc, afterStep func(string) error) (bool, bool, error) {
	fp := st.Files[idx]
	wrap := func(err error) error { return fmt.Errorf("raw rewrite %s/%s: %w", id, fp.Rel, err) }
	rel, err := rawRel(id, fp.Rel)
	if err != nil {
		return false, false, wrap(err)
	}
	f, err := fsx.OpenRegular(dataDir, rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && fp.CopyLength == 0 {
			return false, false, nil
		}
		return false, false, wrap(err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return false, false, wrap(err)
	}
	jsonl := isJSONLRel(fp.Rel)
	if jsonl && (fp.CopyLength < 0 || fi.Size() < fp.CopyLength) {
		return false, false, wrap(fmt.Errorf("size %d shorter than copy length %d", fi.Size(), fp.CopyLength))
	}
	reader := func() io.Reader {
		if jsonl {
			return io.LimitReader(f, fp.CopyLength)
		}
		return f
	}
	rawLen, newLen, newHash, diff, err := scrubStream(ctx, reader(), jsonl, scrub, nil)
	if err != nil {
		return false, ctx.Err() != nil, wrap(err)
	}
	if jsonl && rawLen != fp.CopyLength {
		return false, false, wrap(fmt.Errorf("read %d bytes, want %d", rawLen, fp.CopyLength))
	}
	if !diff && (!jsonl || fi.Size() == fp.CopyLength) {
		return false, false, nil
	}
	st.Files[idx].NewLength, st.Files[idx].NewHash = newLen, newHash
	if err := SaveState(ctx, held, dataDir, *st); err != nil {
		st.Files[idx].NewLength, st.Files[idx].NewHash = 0, ""
		return false, true, err
	}
	if err := callStep(afterStep, "prepare:"+fp.Rel); err != nil {
		return true, true, err
	}
	writeErr := fsx.WriteAtomic(filepath.Join(dataDir, rel), func(w io.Writer) error {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		_, wLen, wHash, _, err := scrubStream(ctx, reader(), jsonl, scrub, w)
		if err == nil && (wLen != newLen || wHash != newHash) {
			return fmt.Errorf("scrub output changed on write")
		}
		return err
	})
	if writeErr != nil {
		st.Files[idx].NewLength, st.Files[idx].NewHash = 0, ""
		_ = SaveState(ctx, held, dataDir, *st)
		return true, ctx.Err() != nil, wrap(writeErr)
	}
	if err := callStep(afterStep, "write:"+fp.Rel); err != nil {
		return true, true, err
	}
	st.Files[idx].CopyLength, st.Files[idx].NewLength, st.Files[idx].NewHash = newLen, 0, ""
	if err := SaveState(ctx, held, dataDir, *st); err != nil {
		return true, true, err
	}
	if err := callStep(afterStep, "commit:"+fp.Rel); err != nil {
		return true, true, err
	}
	return true, false, nil
}

func scrubStream(ctx context.Context, r io.Reader, jsonl bool, scrub ScrubFunc, dst io.Writer) (int64, int64, string, bool, error) {
	inHash, outHash := sha256.New(), sha256.New()
	var inLen, outLen int64
	call := func(raw []byte) error {
		inHash.Write(raw)
		inLen += int64(len(raw))
		out, err := scrub(raw)
		if err != nil {
			return fmt.Errorf("scrub: %w", err)
		}
		outHash.Write(out)
		outLen += int64(len(out))
		if dst == nil {
			return nil
		}
		_, err = dst.Write(out)
		return err
	}
	if !jsonl {
		data, err := io.ReadAll(ctxReader{ctx: ctx, r: r})
		if err == nil {
			err = call(data[:len(data):len(data)])
		}
		if err != nil {
			return 0, 0, "", false, err
		}
	} else {
		tmp := make([]byte, 64<<10)
		var buf []byte
		for {
			var eof bool
			var err error
			if buf, eof, err = readPiece(ctx, r, buf, tmp); err != nil {
				return 0, 0, "", false, err
			}
			if nl := bytes.LastIndexByte(buf, '\n'); nl >= 0 {
				if err := call(buf[: nl+1 : nl+1]); err != nil {
					return 0, 0, "", false, err
				}
				buf = buf[:copy(buf, buf[nl+1:])]
			}
			if eof {
				if len(buf) > 0 {
					if err := call(buf[:len(buf):len(buf)]); err != nil {
						return 0, 0, "", false, err
					}
				}
				break
			}
		}
	}
	outSum := outHash.Sum(nil)
	return inLen, outLen, hex.EncodeToString(outSum), inLen != outLen || !bytes.Equal(inHash.Sum(nil), outSum), nil
}

func isJSONLRel(rel string) bool {
	if base, _, ok := splitPrev(rel); ok {
		rel = base
	}
	return strings.HasSuffix(rel, ".jsonl")
}
