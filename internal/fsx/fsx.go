package fsx

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// TempPrefix is the filename prefix used by WriteAtomic for temporary files.
const TempPrefix = ".xs-tmp-"

// MkdirPrivate ensures dir exists as an ordinary directory with mode 0700,
// regardless of umask. Missing path components are created with mode 0700.
// Existing ancestor directories above dir are left untouched.
func MkdirPrivate(dir string) error {
	if dir == "" {
		return fmt.Errorf("mkdir private: empty path")
	}
	clean := filepath.Clean(dir)
	var missing []string
	cur := clean
	for {
		fi, err := os.Lstat(cur)
		if err == nil {
			if len(missing) == 0 {
				if fi.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("mkdir private %s: path is a symlink", clean)
				}
				if !fi.IsDir() {
					return fmt.Errorf("mkdir private %s: path is not a directory", clean)
				}
				if fi.Mode().Perm() != 0o700 {
					if err := os.Chmod(clean, 0o700); err != nil {
						return fmt.Errorf("chmod %s: %w", clean, err)
					}
				}
				return nil
			}
			if !fi.IsDir() {
				// Follow symlinked existing ancestor (e.g. system temp dir aliases).
				sfi, statErr := os.Stat(cur)
				if statErr != nil || !sfi.IsDir() {
					return fmt.Errorf("mkdir private %s: parent %s is not a directory", clean, cur)
				}
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat %s: %w", cur, err)
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	for i := len(missing) - 1; i >= 0; i-- {
		p := missing[i]
		if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("mkdir %s: %w", p, err)
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("lstat %s: %w", p, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("mkdir private %s: %s is not a directory", clean, p)
		}
		if err := os.Chmod(p, 0o700); err != nil {
			return fmt.Errorf("chmod %s: %w", p, err)
		}
	}
	return nil
}

// CreatePrivate creates or truncates path as a regular file with mode 0600,
// regardless of umask. Existing files with wider permissions are tightened.
// Symlinks at path are refused.
func CreatePrivate(path string) (*os.File, error) {
	return openPrivate(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW)
}

// OpenPrivate opens path for read-write (creating it if missing) as a regular
// file with mode 0600, without truncating existing contents. Symlinks are refused.
func OpenPrivate(path string) (*os.File, error) {
	return openPrivate(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW)
}

func openPrivate(path string, flags int) (*os.File, error) {
	if path == "" {
		return nil, fmt.Errorf("open private: empty path")
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open private %s: %w", path, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("open private %s: not a regular file", path)
	}
	if fi.Mode().Perm() != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("chmod %s: %w", path, err)
		}
	}
	return f, nil
}

// WriteAtomic writes path by streaming into a private temporary file in the
// same directory, syncing it, closing it, and renaming it over path. On any
// error, path is left untouched and the temporary file is removed.
func WriteAtomic(path string, fn func(io.Writer) error) error {
	if path == "" {
		return fmt.Errorf("write atomic: empty path")
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return fmt.Errorf("write atomic %s: invalid file name", path)
	}
	tmpPath, f, err := createTempPrivate(dir, base)
	if err != nil {
		return fmt.Errorf("write atomic %s: %w", path, err)
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	if err := fn(f); err != nil {
		cleanup()
		return fmt.Errorf("write atomic %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("write atomic %s: sync: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write atomic %s: close: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write atomic %s: rename: %w", path, err)
	}
	syncDirBestEffort(dir)
	return nil
}

func createTempPrivate(dir, base string) (string, *os.File, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", nil, fmt.Errorf("random suffix: %w", err)
	}
	tmpPath := filepath.Join(dir, TempPrefix+base+"-"+hex.EncodeToString(buf[:]))
	f, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", nil, fmt.Errorf("create temp %s: %w", tmpPath, err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return "", nil, fmt.Errorf("chmod temp %s: %w", tmpPath, err)
	}
	return tmpPath, f, nil
}

func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// AppendAt truncates path to offset, seeks to offset, calls fn to append new
// bytes, and syncs the file. If fn fails, path is truncated back to offset so
// a subsequent run can repair it cleanly.
func AppendAt(path string, offset int64, fn func(io.Writer) error) error {
	if offset < 0 {
		return fmt.Errorf("append at %s: negative offset %d", path, offset)
	}
	flags := os.O_RDWR | syscall.O_NOFOLLOW
	if offset == 0 {
		flags |= os.O_CREATE
	}
	f, err := openPrivate(path, flags)
	if err != nil {
		return fmt.Errorf("append at %s: %w", path, err)
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()

	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("append at %s: stat: %w", path, err)
	}
	if offset > fi.Size() {
		return fmt.Errorf("append at %s: offset %d exceeds size %d", path, offset, fi.Size())
	}
	if err := f.Truncate(offset); err != nil {
		return fmt.Errorf("append at %s: truncate: %w", path, err)
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return fmt.Errorf("append at %s: seek: %w", path, err)
	}
	if err := fn(f); err != nil {
		_ = f.Truncate(offset)
		_ = f.Sync()
		return fmt.Errorf("append at %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("append at %s: sync: %w", path, err)
	}
	closeErr := f.Close()
	f = nil
	if closeErr != nil {
		return fmt.Errorf("append at %s: close: %w", path, closeErr)
	}
	return nil
}

// AppendText adds text and a newline to the end of the person's own file at path,
// after an empty line, and creates the file with mode 0600 if it is missing. An
// existing file keeps its mode, and a link to it is followed: many people keep
// such files elsewhere and link to them.
func AppendText(path, text string) (err error) {
	if fi, statErr := os.Stat(path); statErr == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("append to %s: not a regular file", path)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("append: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return fmt.Errorf("append to %s: %w", path, err)
	}
	if size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return fmt.Errorf("append to %s: %w", path, err)
		}
		text = "\n" + text
		if last[0] != '\n' {
			text = "\n" + text
		}
	}
	if _, err := io.WriteString(f, text+"\n"); err != nil {
		return fmt.Errorf("append to %s: %w", path, err)
	}
	return nil
}

// Leftovers returns the sorted paths of temporary files created by WriteAtomic
// that remain under dir. If dir does not exist, Leftovers returns nil, nil.
func Leftovers(dir string) ([]string, error) {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("leftovers %s: %w", dir, err)
	}

	var found []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), TempPrefix) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("leftovers %s: %w", dir, err)
	}
	sort.Strings(found)
	return found, nil
}

// OpenRegular opens rel beneath root for reading as an ordinary regular file.
// It refuses paths that escape root, symlinks in any component below root,
// named pipes (without blocking), devices, sockets, and directories.
func OpenRegular(root, rel string) (*os.File, error) {
	if root == "" || rel == "" {
		return nil, fmt.Errorf("open regular: root and relative path must be non-empty")
	}
	if strings.ContainsRune(root, 0) || strings.ContainsRune(rel, 0) {
		return nil, fmt.Errorf("open regular: path contains NUL byte")
	}
	if filepath.IsAbs(rel) {
		return nil, fmt.Errorf("open regular %q: absolute path is refused", rel)
	}
	parts := strings.Split(rel, "/")
	var cleanParts []string
	for _, p := range parts {
		for _, sub := range strings.Split(p, string(filepath.Separator)) {
			switch sub {
			case "", ".":
				continue
			case "..":
				return nil, fmt.Errorf("open regular %q: path escapes root", rel)
			default:
				cleanParts = append(cleanParts, sub)
			}
		}
	}
	if len(cleanParts) == 0 {
		return nil, fmt.Errorf("open regular %q: path does not name a file", rel)
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open regular %q: open root: %w", rel, err)
	}
	defer func() { _ = r.Close() }()

	for i := 0; i < len(cleanParts)-1; i++ {
		cur := filepath.Join(cleanParts[:i+1]...)
		lfi, err := r.Lstat(cur)
		if err != nil {
			return nil, fmt.Errorf("open regular %q: lstat %s: %w", rel, cleanParts[i], err)
		}
		if lfi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("open regular %q: symlink component %q is refused", rel, cleanParts[i])
		}
		if !lfi.IsDir() {
			return nil, fmt.Errorf("open regular %q: component %q is not a directory", rel, cleanParts[i])
		}
	}

	targetRel := filepath.Join(cleanParts...)
	lfi, err := r.Lstat(targetRel)
	if err != nil {
		return nil, fmt.Errorf("open regular %q: lstat: %w", rel, err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("open regular %q: symlink is refused", rel)
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("open regular %q: not a regular file", rel)
	}

	// O_NONBLOCK prevents hanging if the path is swapped with a FIFO before open.
	f, err := r.OpenFile(targetRel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open regular %q: %w", rel, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("open regular %q: fstat: %w", rel, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("open regular %q: opened file is not regular", rel)
	}
	if !os.SameFile(lfi, fi) {
		_ = f.Close()
		return nil, fmt.Errorf("open regular %q: file changed while opening", rel)
	}
	return f, nil
}
