package raw

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/lock"
)

// Unpack restores a session's compressed .zst files to plain form under the
// caller's held lock, saving Packed=false after every file is handled. A
// damaged .zst file produces an error naming it and is never deleted.
func Unpack(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID) error {
	return unpackSession(ctx, held, dataDir, id, nil)
}

func unpackSession(ctx context.Context, held *lock.Held, dataDir string, id core.SessionID, afterStep func(string) error) error {
	st, listed, err := loadPackState(ctx, held, dataDir, id, "raw unpack")
	if err != nil {
		return err
	}
	for _, fp := range st.Files {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("raw unpack %s: %w", id, err)
		}
		if _, ok := listed[fp.Rel+".zst"]; ok {
			continue
		}
		rel, err := rawRel(id, fp.Rel)
		if err != nil {
			return fmt.Errorf("raw unpack %s: %w", id, err)
		}
		if err := unpackFile(ctx, dataDir, id, fp, rel, afterStep); err != nil {
			return err
		}
	}
	if st.Packed {
		st.Packed = false
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			return err
		}
		if err := callStep(afterStep, "state"); err != nil {
			return err
		}
	}
	return nil
}

func unpackFile(ctx context.Context, dataDir string, id core.SessionID, fp FileProgress, rel string, afterStep func(string) error) error {
	zstRel := rel + ".zst"
	plainPath := filepath.Join(dataDir, rel)
	zstPath := filepath.Join(dataDir, zstRel)

	plainMatch := false
	pf, err := fsx.OpenRegular(dataDir, rel)
	if err == nil {
		fi, statErr := pf.Stat()
		_ = pf.Close()
		if statErr != nil {
			return fmt.Errorf("raw unpack %s/%s: %w", id, fp.Rel, statErr)
		}
		plainMatch = fi.Size() == fp.CopyLength
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("raw unpack %s/%s: %w", id, fp.Rel, err)
	}
	if plainMatch {
		if err := checkRegularOrMissing(zstPath); err != nil {
			return fmt.Errorf("raw unpack %s/%s: %w", id, fp.Rel, err)
		}
		if err := os.Remove(zstPath); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return fmt.Errorf("raw unpack %s/%s: %w", id, fp.Rel, err)
		}
		return callStep(afterStep, "remove:"+fp.Rel)
	}

	zf, err := fsx.OpenRegular(dataDir, zstRel)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("raw unpack %s/%s: %w", id, zstRel, err)
	}
	writeErr := fsx.WriteAtomic(plainPath, func(w io.Writer) error {
		return decodeZst(ctx, zf, zstRel, w, fp.CopyLength)
	})
	if err := errors.Join(writeErr, zf.Close()); err != nil {
		return fmt.Errorf("raw unpack %s/%s: %w", id, zstRel, err)
	}
	if err := callStep(afterStep, "write:"+fp.Rel); err != nil {
		return err
	}
	if err := os.Remove(zstPath); err != nil {
		return fmt.Errorf("raw unpack %s/%s: %w", id, zstRel, err)
	}
	return callStep(afterStep, "remove:"+fp.Rel)
}
