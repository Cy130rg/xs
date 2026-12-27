package raw

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"xs/internal/core"
	"xs/internal/source"
	"xs/internal/testkit"
)

func compressZstd(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(DefaultPackLevel))
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	if _, err := enc.Write(data); err != nil {
		t.Fatalf("zstd write: %v", err)
	}
	if err := enc.Close(); err != nil {
		t.Fatalf("zstd close: %v", err)
	}
	return buf.Bytes()
}

func readAllFromOpener(t *testing.T, open source.Opener, rel string) []byte {
	t.Helper()
	rc, err := open(context.Background(), source.File{Rel: rel})
	if err != nil {
		t.Fatalf("open %q: %v", rel, err)
	}
	data, err := io.ReadAll(rc)
	if cerr := rc.Close(); cerr != nil {
		t.Fatalf("close %q: %v", rel, cerr)
	}
	if err != nil {
		t.Fatalf("read %q: %v", rel, err)
	}
	return data
}

func TestOpenPlainZstAndPrecedence(t *testing.T) {
	testkit.Env(t)
	dataDir := t.TempDir()
	id := core.SessionID{Source: "alpha", Native: "s1"}
	dir := filepath.Join(dataDir, "raw", id.Source, "proj")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	plainData := []byte("{\"msg\":\"plain\"}\n")
	packedData := []byte("{\"msg\":\"packed\"}\n")

	if err := os.WriteFile(filepath.Join(dir, "only-plain.jsonl"), plainData, 0o600); err != nil {
		t.Fatalf("write plain: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "only-zst.jsonl.zst"), compressZstd(t, plainData), 0o600); err != nil {
		t.Fatalf("write zst: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "both.jsonl"), plainData, 0o600); err != nil {
		t.Fatalf("write both plain: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "both.jsonl.zst"), compressZstd(t, packedData), 0o600); err != nil {
		t.Fatalf("write both zst: %v", err)
	}

	open := Open(dataDir, id)
	if got := readAllFromOpener(t, open, "proj/only-plain.jsonl"); !bytes.Equal(got, plainData) {
		t.Errorf("plain = %q, want %q", got, plainData)
	}
	if got := readAllFromOpener(t, open, "proj/only-zst.jsonl"); !bytes.Equal(got, plainData) {
		t.Errorf("zst = %q, want %q", got, plainData)
	}
	if got := readAllFromOpener(t, open, "proj/both.jsonl"); !bytes.Equal(got, plainData) {
		t.Errorf("both = %q, want plain %q", got, plainData)
	}
}

func TestOpenRefusesTraversalAndSymlinks(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	id := core.SessionID{Source: "alpha", Native: "s1"}
	srcDir := filepath.Join(dataDir, "raw", id.Source)
	if err := os.MkdirAll(filepath.Join(srcDir, "real"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target := filepath.Join(srcDir, "real", "a.jsonl")
	if err := os.WriteFile(target, []byte("secret\n"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(srcDir, "link.jsonl")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "link.jsonl.zst"), compressZstd(t, []byte("zst\n")), 0o600); err != nil {
		t.Fatalf("write zst: %v", err)
	}
	if err := os.Symlink(filepath.Join(srcDir, "real"), filepath.Join(srcDir, "symdir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}

	open := Open(dataDir, id)
	for _, rel := range []string{"../x", "/abs/a.jsonl", "link.jsonl", "symdir/a.jsonl"} {
		if rc, err := open(ctx, source.File{Rel: rel}); err == nil {
			_ = rc.Close()
			t.Errorf("Open(%q) succeeded, want refusal", rel)
		}
	}
	badOpen := Open(dataDir, core.SessionID{Source: "alpha", Native: "../bad"})
	if rc, err := badOpen(ctx, source.File{Rel: "a.jsonl"}); err == nil {
		_ = rc.Close()
		t.Error("Open with invalid id succeeded, want refusal")
	}
}
