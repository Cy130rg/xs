package fsx

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

func TestModesUnderUmask(t *testing.T) {
	for _, mask := range []struct {
		name string
		val  int
	}{
		{"umask_0000", 0o000},
		{"umask_0077", 0o077},
	} {
		t.Run(mask.name, func(t *testing.T) {
			old := syscall.Umask(mask.val)
			defer syscall.Umask(old)

			base := t.TempDir()
			dir := filepath.Join(base, "a", "b")
			if err := MkdirPrivate(dir); err != nil {
				t.Fatalf("MkdirPrivate: %v", err)
			}
			for _, d := range []string{filepath.Join(base, "a"), dir} {
				fi, err := os.Stat(d)
				if err != nil {
					t.Fatalf("stat %s: %v", d, err)
				}
				if got := fi.Mode().Perm(); got != 0o700 {
					t.Errorf("dir %s mode = %04o, want 0700", d, got)
				}
			}

			// Existing wider directory must be tightened to 0700.
			wideDir := filepath.Join(base, "wide-dir")
			if err := os.Mkdir(wideDir, 0o755); err != nil {
				t.Fatalf("mkdir wide: %v", err)
			}
			if err := os.Chmod(wideDir, 0o755); err != nil {
				t.Fatalf("chmod wide: %v", err)
			}
			if err := MkdirPrivate(wideDir); err != nil {
				t.Fatalf("MkdirPrivate wide: %v", err)
			}
			fi, err := os.Stat(wideDir)
			if err != nil {
				t.Fatalf("stat wide dir: %v", err)
			}
			if fi.Mode().Perm() != 0o700 {
				t.Errorf("wide dir mode = %04o, want 0700", fi.Mode().Perm())
			}

			// Newly created file must be 0600.
			file := filepath.Join(dir, "secret.txt")
			f, err := CreatePrivate(file)
			if err != nil {
				t.Fatalf("CreatePrivate: %v", err)
			}
			_ = f.Close()
			fi, err = os.Stat(file)
			if err != nil {
				t.Fatalf("stat file: %v", err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("file mode = %04o, want 0600", fi.Mode().Perm())
			}

			// Existing wider file must be tightened to 0600.
			wideFile := filepath.Join(dir, "wide.txt")
			if err := os.WriteFile(wideFile, []byte("old"), 0o644); err != nil {
				t.Fatalf("write wide: %v", err)
			}
			if err := os.Chmod(wideFile, 0o644); err != nil {
				t.Fatalf("chmod wide: %v", err)
			}
			wf, err := CreatePrivate(wideFile)
			if err != nil {
				t.Fatalf("CreatePrivate wide: %v", err)
			}
			_ = wf.Close()
			fi, err = os.Stat(wideFile)
			if err != nil {
				t.Fatalf("stat wide file: %v", err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("wide file mode = %04o, want 0600", fi.Mode().Perm())
			}
		})
	}
}

func TestWriteAtomicAndFailureRollback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	if err := WriteAtomic(path, func(w io.Writer) error {
		_, err := w.Write([]byte("original"))
		return err
	}); err != nil {
		t.Fatalf("WriteAtomic initial: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %04o, want 0600", fi.Mode().Perm())
	}

	boom := errors.New("disk full")
	err = WriteAtomic(path, func(w io.Writer) error {
		if _, werr := w.Write([]byte("partial")); werr != nil {
			return werr
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after failed write: %v", err)
	}
	if string(got) != "original" {
		t.Errorf("content = %q, want %q", string(got), "original")
	}

	left, err := Leftovers(dir)
	if err != nil {
		t.Fatalf("Leftovers: %v", err)
	}
	if len(left) != 0 {
		t.Errorf("expected no leftover temp files, got %v", left)
	}
}

func TestAppendAt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.jsonl")
	if err := os.WriteFile(path, []byte("line1\npartial"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	if err := AppendAt(path, 6, func(w io.Writer) error {
		_, err := w.Write([]byte("line2\n"))
		return err
	}); err != nil {
		t.Fatalf("AppendAt repair: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "line1\nline2\n" {
		t.Errorf("content = %q, want %q", string(got), "line1\nline2\n")
	}

	boom := errors.New("write error")
	if err := AppendAt(path, 12, func(w io.Writer) error {
		_, _ = w.Write([]byte("corrupt"))
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after failed append: %v", err)
	}
	if string(got) != "line1\nline2\n" {
		t.Errorf("content after failed append = %q, want %q", string(got), "line1\nline2\n")
	}

	if err := AppendAt(path, -1, func(io.Writer) error { return nil }); err == nil {
		t.Error("expected error for negative offset")
	}
	if err := AppendAt(path, 999, func(io.Writer) error { return nil }); err == nil {
		t.Error("expected error for offset beyond size")
	}

	missingPath := filepath.Join(dir, "missing.jsonl")
	if err := AppendAt(missingPath, 10, func(io.Writer) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("AppendAt(missing, 10) error = %v, want os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(missingPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("AppendAt(missing, 10) created file on disk: stat err = %v", statErr)
	}
}

func TestLeftovers(t *testing.T) {
	dir := t.TempDir()
	if got, err := Leftovers(filepath.Join(dir, "missing")); err != nil || len(got) != 0 {
		t.Fatalf("Leftovers(missing) = %v, %v; want nil, nil", got, err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	t1 := filepath.Join(dir, TempPrefix+"a")
	t2 := filepath.Join(sub, TempPrefix+"b")
	normal := filepath.Join(sub, "keep.txt")
	for _, p := range []string{t1, t2, normal} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	got, err := Leftovers(dir)
	if err != nil {
		t.Fatalf("Leftovers: %v", err)
	}
	want := []string{t1, t2}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Leftovers() = %v, want %v", got, want)
	}
}

func TestOpenRegular(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	goodPath := filepath.Join(root, "sub", "ok.txt")
	if err := os.WriteFile(goodPath, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write ok: %v", err)
	}
	outsideFile := filepath.Join(outside, "ext.txt")
	if err := os.WriteFile(outsideFile, []byte("ext"), 0o600); err != nil {
		t.Fatalf("write ext: %v", err)
	}

	// Direct symlink to regular file.
	if err := os.Symlink(goodPath, filepath.Join(root, "symfile")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	// Intermediate symlink directory.
	if err := os.Symlink(filepath.Join(root, "sub"), filepath.Join(root, "symdir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	// Named pipe (FIFO).
	fifoPath := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	f, err := OpenRegular(root, "sub/ok.txt")
	if err != nil {
		t.Fatalf("OpenRegular(sub/ok.txt): %v", err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil || string(data) != "hello" {
		t.Fatalf("read = %q, %v; want hello, nil", string(data), err)
	}

	refused := []string{
		"symfile",
		"symdir/ok.txt",
		"pipe",
		"../x",
		"sub/../../x",
		"/etc/passwd",
		"sub",
		".",
	}
	for _, rel := range refused {
		t.Run("refuse_"+rel, func(t *testing.T) {
			f, err := OpenRegular(root, rel)
			if err == nil {
				_ = f.Close()
				t.Fatalf("expected OpenRegular(%q) to refuse", rel)
			}
		})
	}
}
