package ask

import (
	"os"
	"syscall"
	"unsafe"
)

const fread int32 = 1 // FREAD

func flushTerminal(f *os.File) {
	raw, err := f.SyscallConn()
	if err != nil {
		return
	}
	what := fread
	_ = raw.Control(func(fd uintptr) {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCFLUSH, uintptr(unsafe.Pointer(&what)))
	})
}
