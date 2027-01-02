package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

func ptyOut(t testing.TB) (*os.File, func() string) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open pty master: %v", err)
	}
	for _, req := range []uintptr{syscall.TIOCPTYGRANT, syscall.TIOCPTYUNLK} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), req, 0); errno != 0 {
			_ = master.Close()
			t.Fatalf("set up pty: %v", errno)
		}
	}
	var name [128]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
		_ = master.Close()
		t.Fatalf("set up pty: %v", errno)
	}
	n := bytes.IndexByte(name[:], 0)
	if n <= 0 {
		_ = master.Close()
		t.Fatalf("set up pty: invalid slave path %q", name[:])
	}
	slave, err := os.OpenFile(string(name[:n]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		t.Fatalf("open pty slave: %v", err)
	}
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(&buf, master)
	}()
	var once sync.Once
	var got string
	read := func() string {
		once.Do(func() {
			_ = slave.Close()
			<-done
			_ = master.Close()
			got = strings.ReplaceAll(buf.String(), "\r\n", "\n")
		})
		return got
	}
	t.Cleanup(func() { _ = read() })
	return slave, read
}
