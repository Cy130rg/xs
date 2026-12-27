package testkit

import (
	"bytes"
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
	for _, req := range []uintptr{syscall.TIOCPTYGRANT, syscall.TIOCPTYUNLK} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, keys.Fd(), req, 0); errno != 0 {
			t.Fatalf("set up terminal: %v", errno)
		}
	}
	var name [128]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, keys.Fd(), syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
		t.Fatalf("set up terminal: %v", errno)
	}
	n := bytes.IndexByte(name[:], 0)
	if n <= 0 {
		t.Fatalf("set up terminal: invalid slave path %q", name[:])
	}
	term, err := os.OpenFile(string(name[:n]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open terminal: %v", err)
	}
	t.Cleanup(func() { _ = term.Close() })
	if _, err := keys.WriteString(text); err != nil {
		t.Fatalf("type into terminal: %v", err)
	}
	return term
}
