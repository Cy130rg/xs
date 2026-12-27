package raw

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/source"
)

// Open returns a source.Opener that reads session files from xs's raw store.
// When both a plain copy and a .zst copy exist, the plain copy wins.
func Open(dataDir string, id core.SessionID) source.Opener {
	return func(ctx context.Context, f source.File) (io.ReadCloser, error) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("raw open: %w", err)
		}
		if dataDir == "" {
			return nil, fmt.Errorf("raw open: empty data dir")
		}
		rel, err := rawRel(id, f.Rel)
		if err != nil {
			return nil, fmt.Errorf("raw open %s: %w", id, err)
		}
		if pf, err := fsx.OpenRegular(dataDir, rel); err == nil {
			return pf, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("raw open %s/%s: %w", id, f.Rel, err)
		}
		zf, err := fsx.OpenRegular(dataDir, rel+".zst")
		if err != nil {
			return nil, fmt.Errorf("raw open %s/%s: %w", id, f.Rel, err)
		}
		dec, err := zstd.NewReader(zf, zstd.WithDecoderConcurrency(1))
		if err != nil {
			_ = zf.Close()
			return nil, fmt.Errorf("raw open %s/%s: %w", id, f.Rel, err)
		}
		return &zstdReadCloser{dec: dec, file: zf}, nil
	}
}

type zstdReadCloser struct {
	dec    *zstd.Decoder
	file   *os.File
	closed bool
}

func (r *zstdReadCloser) Read(p []byte) (int, error) { return r.dec.Read(p) }
func (r *zstdReadCloser) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	r.dec.Close()
	return r.file.Close()
}
