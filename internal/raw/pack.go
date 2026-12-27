package raw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/lock"
)

// DefaultPackLevel is the zstd compression level used for quiet raw sessions.
// internal/raw is the sole importer of github.com/klauspost/compress.
const DefaultPackLevel = zstd.SpeedDefault

// Pack compresses a quiet session's plain raw files to checked .zst files
// under the caller's held lock. It records Packed=true before compressing the
// first packable file and deletes each plain copy only after verifying the
// written .zst file from disk.
func Pack(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID) error {
	return packSession(ctx, held, dataDir, id, nil)
}

// Unfinished reports whether st is marked as packed and Pack would still
// compress at least one of its files.
func Unfinished(dataDir string, st State) bool {
	if !st.Packed || dataDir == "" || !st.ID.Valid() {
		return false
	}
	listed := make(map[string]struct{}, len(st.Files))
	for _, fp := range st.Files {
		listed[fp.Rel] = struct{}{}
	}
	for _, fp := range st.Files {
		if _, ok := listed[fp.Rel+".zst"]; ok {
			continue
		}
		rel, err := rawRel(st.ID, fp.Rel)
		if err != nil {
			continue
		}
		pf, err := fsx.OpenRegular(dataDir, rel)
		if err != nil {
			continue
		}
		fi, statErr := pf.Stat()
		_ = pf.Close()
		if statErr == nil && fi.Size() == fp.CopyLength {
			return true
		}
	}
	return false
}

func packSession(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, afterStep func(string) error) error {
	st, listed, err := loadPackState(ctx, held, dataDir, id, "raw pack")
	if err != nil {
		return err
	}
	// A Copy killed between its state and its rename: finish it before Packed
	// is saved, because Copy only looks for it in a session that isn't packed.
	if _, err := finishPendingRewrites(dataDir, st, func(name string) error { return callStep(afterStep, name) }); err != nil {
		return fmt.Errorf("raw pack %s: %w", id, err)
	}
	for _, fp := range st.Files {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("raw pack %s: %w", id, err)
		}
		if _, ok := listed[fp.Rel+".zst"]; ok {
			continue
		}
		rel, err := rawRel(id, fp.Rel)
		if err != nil {
			return fmt.Errorf("raw pack %s: %w", id, err)
		}
		pf, err := fsx.OpenRegular(dataDir, rel)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("raw pack %s/%s: %w", id, fp.Rel, err)
		}
		fi, err := pf.Stat()
		if err != nil {
			_ = pf.Close()
			return fmt.Errorf("raw pack %s/%s: %w", id, fp.Rel, err)
		}
		if fi.Size() != fp.CopyLength {
			_ = pf.Close()
			continue
		}
		if err := checkRegularOrMissing(filepath.Join(dataDir, rel+".zst")); err != nil {
			_ = pf.Close()
			return fmt.Errorf("raw pack %s/%s: %w", id, fp.Rel, err)
		}
		if !st.Packed {
			st.Packed = true
			if err := SaveState(ctx, held, dataDir, st); err != nil {
				_ = pf.Close()
				return err
			}
			if err := callStep(afterStep, "state"); err != nil {
				_ = pf.Close()
				return err
			}
		}
		if err := packFile(ctx, dataDir, id, fp, rel, pf, afterStep); err != nil {
			return err
		}
	}
	return nil
}

func packFile(ctx context.Context, dataDir string, id core.SessionID, fp FileProgress, rel string, pf *os.File, afterStep func(string) error) error {
	zstRel := rel + ".zst"
	zstPath := filepath.Join(dataDir, zstRel)
	h := sha256.New()
	var plainLen int64
	writeErr := fsx.WriteAtomic(zstPath, func(w io.Writer) error {
		enc, err := zstd.NewWriter(w, zstd.WithEncoderLevel(DefaultPackLevel), zstd.WithEncoderConcurrency(1))
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(io.MultiWriter(enc, h), ctxReader{ctx: ctx, r: pf})
		plainLen = n
		return errors.Join(copyErr, enc.Close())
	})
	if err := errors.Join(writeErr, pf.Close()); err != nil {
		return fmt.Errorf("raw pack %s/%s: %w", id, fp.Rel, err)
	}
	if plainLen != fp.CopyLength {
		_ = os.Remove(zstPath)
		return fmt.Errorf("raw pack %s/%s: length changed (%d vs %d)", id, fp.Rel, plainLen, fp.CopyLength)
	}
	if err := callStep(afterStep, "write:"+fp.Rel); err != nil {
		return err
	}
	zf, err := fsx.OpenRegular(dataDir, zstRel)
	if err != nil {
		_ = os.Remove(zstPath)
		return fmt.Errorf("raw pack %s/%s: %w", id, zstRel, err)
	}
	vh := sha256.New()
	verErr := errors.Join(decodeZst(ctx, zf, zstRel, vh, plainLen), zf.Close())
	if verErr != nil {
		_ = os.Remove(zstPath)
		return fmt.Errorf("raw pack %s/%s: %w", id, fp.Rel, verErr)
	}
	if !bytes.Equal(vh.Sum(nil), h.Sum(nil)) {
		_ = os.Remove(zstPath)
		return fmt.Errorf("raw pack %s/%s: sha256 mismatch", id, zstRel)
	}
	if err := callStep(afterStep, "verify:"+fp.Rel); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dataDir, rel)); err != nil {
		return fmt.Errorf("raw pack %s/%s: %w", id, fp.Rel, err)
	}
	return callStep(afterStep, "remove:"+fp.Rel)
}

func loadPackState(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, op string) (State, map[string]struct{}, error) {
	if err := ctx.Err(); err != nil {
		return State{}, nil, fmt.Errorf("%s: %w", op, err)
	}
	if held == nil || dataDir == "" || !id.Valid() {
		return State{}, nil, fmt.Errorf("%s: nil lock, empty data dir, or invalid session id %q", op, id)
	}
	st, err := LoadState(ctx, dataDir, id)
	if err != nil {
		return State{}, nil, err
	}
	listed := make(map[string]struct{}, len(st.Files))
	for _, fp := range st.Files {
		listed[fp.Rel] = struct{}{}
	}
	return st, listed, nil
}

func decodeZst(ctx context.Context, zf *os.File, zstRel string, dst io.Writer, wantLen int64) error {
	fi, err := zf.Stat()
	if err != nil {
		return fmt.Errorf("%s: %w", zstRel, err)
	}
	if fi.Size() == 0 {
		return fmt.Errorf("%s: empty archive", zstRel)
	}
	dec, err := zstd.NewReader(zf, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return fmt.Errorf("%s: %w", zstRel, err)
	}
	defer dec.Close()
	n, err := io.Copy(dst, io.LimitReader(ctxReader{ctx: ctx, r: dec}, wantLen+1))
	if err != nil {
		return fmt.Errorf("%s: %w", zstRel, err)
	}
	if n != wantLen {
		return fmt.Errorf("%s: unpacked length %d, want %d", zstRel, n, wantLen)
	}
	return nil
}

func checkRegularOrMissing(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("%q is not a regular file", path)
	}
	return nil
}

func callStep(fn func(string) error, name string) error {
	if fn == nil {
		return nil
	}
	return fn(name)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (cr ctxReader) Read(p []byte) (int, error) {
	if err := cr.ctx.Err(); err != nil {
		return 0, err
	}
	return cr.r.Read(p)
}
