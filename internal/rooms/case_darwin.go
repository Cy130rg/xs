//go:build darwin

package rooms

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const pcCaseSensitive = 11 // _PC_CASE_SENSITIVE on Darwin

type osDisk struct{}

func (osDisk) Lstat(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}

func (osDisk) SameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b)
}

func (osDisk) IgnoresCase(path string) (bool, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return false, err
	}
	for {
		r1, _, errno := syscall.Syscall(syscall.SYS_PATHCONF, uintptr(unsafe.Pointer(p)), pcCaseSensitive, 0)
		runtime.KeepAlive(p)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return false, errno
		}
		if int64(r1) < 0 {
			return false, fmt.Errorf("pathconf %q: case sensitivity unknown", path)
		}
		return r1 == 0, nil
	}
}

var defaultDisk Disk = osDisk{}
