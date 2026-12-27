package rooms

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Disk answers the filesystem questions Below needs when paths differ on a
// disk that may ignore case. Tests can replace it with UseDisk.
type Disk interface {
	Lstat(path string) (os.FileInfo, error)
	SameFile(a, b os.FileInfo) bool
	IgnoresCase(path string) (bool, error)
}

var (
	diskMu  sync.RWMutex
	curDisk = defaultDisk
)

// UseDisk replaces the disk used by Below and returns a function that restores
// the previous disk.
func UseDisk(d Disk) func() {
	diskMu.Lock()
	prev := curDisk
	curDisk = d
	diskMu.Unlock()
	return func() {
		diskMu.Lock()
		curDisk = prev
		diskMu.Unlock()
	}
}

func activeDisk() Disk {
	diskMu.RLock()
	d := curDisk
	diskMu.RUnlock()
	return d
}

// Below reports whether path is ancestor or below it. Both are cleaned when
// absolute. It checks whole path parts literally first (a yes is final). Then,
// only on systems where the disk may ignore case, it compares the prefix of path
// matching ancestor's depth using the active Disk. If the disk cannot answer
// for paths that are equal under strings.EqualFold, Below returns an error
// naming both paths.
func Below(path, ancestor string) (bool, error) {
	if path == "" || ancestor == "" {
		return false, nil
	}
	if filepath.IsAbs(path) {
		path = filepath.Clean(path)
	}
	if filepath.IsAbs(ancestor) {
		ancestor = filepath.Clean(ancestor)
	}
	sep := string(filepath.Separator)
	if path == ancestor || (ancestor == sep && strings.HasPrefix(path, sep)) || strings.HasPrefix(path, ancestor+sep) {
		return true, nil
	}
	if !filepath.IsAbs(path) || !filepath.IsAbs(ancestor) {
		return false, nil
	}
	d := activeDisk()
	if d == nil {
		return false, nil
	}
	prefix, ok := cutToDepth(path, pathDepth(ancestor))
	if !ok {
		return false, nil
	}
	same, err := sameFolder(d, prefix, ancestor)
	if err != nil {
		return false, fmt.Errorf("rooms below: cannot compare %q and %q: %w", path, ancestor, err)
	}
	return same, nil
}

// Same reports whether a and b refer to the same folder. Both are cleaned when
// absolute. It checks literally first, and otherwise compares them with Below
// when both are absolute paths of equal depth.
func Same(a, b string) (bool, error) {
	if a == "" || b == "" {
		return false, nil
	}
	if a == b {
		return true, nil
	}
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false, nil
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true, nil
	}
	if pathDepth(a) != pathDepth(b) {
		return false, nil
	}
	return Below(a, b)
}

func pathDepth(cleanAbs string) int {
	if cleanAbs == "/" {
		return 0
	}
	return strings.Count(cleanAbs, "/")
}

func cutToDepth(cleanAbs string, depth int) (string, bool) {
	if depth == 0 {
		return "/", true
	}
	seen := 0
	for i := 0; i < len(cleanAbs); i++ {
		if cleanAbs[i] == '/' {
			seen++
			if seen == depth+1 {
				return cleanAbs[:i], true
			}
		}
	}
	if seen == depth && cleanAbs != "/" {
		return cleanAbs, true
	}
	return "", false
}

func sameFolder(d Disk, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	fiA, errA := d.Lstat(a)
	fiB, errB := d.Lstat(b)
	if errA == nil && errB == nil {
		return d.SameFile(fiA, fiB), nil
	}
	aMissing := errors.Is(errA, os.ErrNotExist)
	bMissing := errors.Is(errB, os.ErrNotExist)
	if (errA == nil && bMissing) || (aMissing && errB == nil) {
		return false, nil
	}
	if aMissing && bMissing {
		if !strings.EqualFold(filepath.Base(a), filepath.Base(b)) {
			return false, nil
		}
		parentSame, err := sameFolder(d, filepath.Dir(a), filepath.Dir(b))
		if err != nil {
			if strings.EqualFold(a, b) {
				return false, err
			}
			return false, nil
		}
		if !parentSame {
			return false, nil
		}
		anc, err := nearestExisting(d, filepath.Dir(a))
		if err != nil {
			if strings.EqualFold(a, b) {
				return false, err
			}
			return false, nil
		}
		if anc == "" {
			return false, nil
		}
		ic, err := d.IgnoresCase(anc)
		if err != nil {
			if strings.EqualFold(a, b) {
				return false, err
			}
			return false, nil
		}
		return ic, nil
	}
	diskErr := errA
	if diskErr == nil || aMissing {
		diskErr = errB
	}
	if strings.EqualFold(a, b) {
		return false, diskErr
	}
	return false, nil
}

func nearestExisting(d Disk, start string) (string, error) {
	for cur := start; ; {
		if _, err := d.Lstat(cur); err == nil {
			return cur, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", nil
		}
		cur = parent
	}
}
