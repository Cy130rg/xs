package timer

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"xs/internal/fsx"
)

// ResolveProgram chooses the path of xs that callers such as timer setup and
// guide lookup should use. It prefers the first candidate that refers to the
// same file as executable, kept absolute without following symlinks so versioned
// directories do not leak into saved paths:
//  1. ~/.local/bin/xs
//  2. xs as found in PATH
//  3. os.Args[0], when it contains a '/'
//  4. executable itself
func ResolveProgram(executable func() (string, error)) (string, error) {
	if executable == nil {
		executable = os.Executable
	}
	exePath, err := executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	exeInfo, err := os.Stat(exePath)
	if err != nil {
		return exePath, nil
	}

	sameAsExe := func(cand string) (string, bool) {
		abs, err := filepath.Abs(cand)
		if err != nil {
			return "", false
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", false
		}
		if os.SameFile(info, exeInfo) {
			return abs, true
		}
		return "", false
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p, ok := sameAsExe(filepath.Join(home, ".local", "bin", "xs")); ok {
			return p, nil
		}
	}
	if found, err := exec.LookPath("xs"); err == nil {
		if p, ok := sameAsExe(found); ok {
			return p, nil
		}
	}
	if len(os.Args) > 0 && strings.ContainsRune(os.Args[0], '/') {
		if p, ok := sameAsExe(os.Args[0]); ok {
			return p, nil
		}
	}
	return exePath, nil
}

func ensureDir(dir string) error {
	fi, err := os.Stat(dir)
	if err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	return fsx.MkdirPrivate(dir)
}

func writeUnitAtomic(path, content string) error {
	return fsx.WriteAtomic(path, func(w io.Writer) error {
		_, err := io.WriteString(w, content)
		return err
	})
}
