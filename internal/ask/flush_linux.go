package ask

import (
	"os"
	"syscall"
)

const (
	tcflsh   = 0x540b // TCFLSH
	tciflush = 0      // TCIFLUSH
)

func flushTerminal(f *os.File) {
	raw, err := f.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, tcflsh, tciflush)
	})
}
