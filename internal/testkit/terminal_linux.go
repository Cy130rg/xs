package testkit

import (
	"fmt"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

// Terminal returns a terminal on which somebody has typed text, for a program
// that takes an answer only from a person.
func Terminal(t testing.TB, text string) *os.File {
	t.Helper()
	keys, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open terminal: %v", err)
	}
	t.Cleanup(func() { _ = keys.Close() })
	var unlock, n int32
	for _, c := range []struct {
		req uintptr
		arg *int32
	}{{syscall.TIOCSPTLCK, &unlock}, {syscall.TIOCGPTN, &n}} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, keys.Fd(), c.req, uintptr(unsafe.Pointer(c.arg))); errno != 0 {
			t.Fatalf("set up terminal: %v", errno)
		}
	}
	term, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open terminal: %v", err)
	}
	t.Cleanup(func() { _ = term.Close() })
	if _, err := keys.WriteString(text); err != nil {
		t.Fatalf("type into terminal: %v", err)
	}
	return term
}
