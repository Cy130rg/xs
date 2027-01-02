package ask_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"xs/internal/ask"
	"xs/internal/testkit"
)

type notifyWriter struct {
	buf     bytes.Buffer
	written chan struct{}
	once    bool
}

func (w *notifyWriter) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if !w.once && n > 0 {
		w.once = true
		close(w.written)
	}
	return n, err
}

func TestYesNoDiscardsBufferedReadAhead(t *testing.T) {
	keys, term := testkit.OpenTerminal(t)
	in := bufio.NewReader(io.MultiReader(strings.NewReader("first\nyes\n"), term))
	first, err := in.ReadString('\n')
	if err != nil || first != "first\n" {
		t.Fatalf("first read = (%q, %v), want (\"first\\n\", nil)", first, err)
	}
	if got := in.Buffered(); got != len("yes\n") {
		t.Fatalf("Buffered() before YesNo = %d, want %d", got, len("yes\n"))
	}

	origWait, origAfter := ask.Wait, ask.AfterClear
	ask.Wait = 0
	called := false
	ask.AfterClear = func() {
		called = true
		if got := in.Buffered(); got != 0 {
			t.Errorf("Buffered() in AfterClear = %d, want 0", got)
		}
		_, _ = keys.WriteString("n\n")
	}
	t.Cleanup(func() {
		ask.Wait = origWait
		ask.AfterClear = origAfter
	})

	var out bytes.Buffer
	yes, err := ask.YesNo(&out, "Continue? [Y/n] ", in, term)
	if err != nil || yes {
		t.Fatalf("YesNo = (%v, %v), want (false, nil)", yes, err)
	}
	if !called {
		t.Fatal("AfterClear was not called")
	}
	if out.String() != "Continue? [Y/n] " {
		t.Errorf("output = %q, want %q", out.String(), "Continue? [Y/n] ")
	}
}

func TestYesNoWaitsHalfSecondBeforeFlush(t *testing.T) {
	if ask.Wait != 500*time.Millisecond {
		t.Fatalf("default ask.Wait = %v, want 500ms", ask.Wait)
	}
	if ask.AfterClear != nil {
		t.Fatalf("default ask.AfterClear must be nil")
	}
	keys, term := testkit.OpenTerminal(t)
	in := bufio.NewReader(term)
	out := &notifyWriter{written: make(chan struct{})}

	type result struct {
		yes bool
		err error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		yes, err := ask.YesNo(out, "Continue? [Y/n] ", in, term)
		done <- result{yes: yes, err: err}
	}()

	select {
	case <-out.written:
	case <-time.After(5 * time.Second):
		t.Fatal("question was not printed")
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := keys.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(450 * time.Millisecond)
	if _, err := keys.WriteString("n\n"); err != nil {
		t.Fatal(err)
	}

	res := <-done
	elapsed := time.Since(start)
	if res.err != nil || res.yes {
		t.Fatalf("YesNo = (%v, %v), want (false, nil) (elapsed=%v)", res.yes, res.err, elapsed)
	}
	if elapsed < 450*time.Millisecond {
		t.Errorf("YesNo returned too early: %v", elapsed)
	}
}

func TestYesNoContinuesWhenIoctlFails(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})

	origWait := ask.Wait
	ask.Wait = 0
	t.Cleanup(func() { ask.Wait = origWait })

	var out bytes.Buffer
	yes, err := ask.YesNo(&out, "Q? ", bufio.NewReader(strings.NewReader("yes\n")), r)
	if err != nil || !yes {
		t.Fatalf("YesNo = (%v, %v), want (true, nil)", yes, err)
	}
}

func TestYesNoPlainReaderNoWaitNoDiscard(t *testing.T) {
	origAfter := ask.AfterClear
	ask.AfterClear = func() {
		t.Error("AfterClear called for plain reader")
	}
	t.Cleanup(func() { ask.AfterClear = origAfter })

	in := bufio.NewReader(strings.NewReader("first\nyes\n"))
	first, err := in.ReadString('\n')
	if err != nil || first != "first\n" {
		t.Fatalf("first read = (%q, %v)", first, err)
	}
	if in.Buffered() == 0 {
		t.Fatal("expected buffered bytes before YesNo")
	}

	var out bytes.Buffer
	start := time.Now()
	yes, err := ask.YesNo(&out, "Q? ", in, nil)
	elapsed := time.Since(start)
	if err != nil || !yes {
		t.Fatalf("YesNo = (%v, %v), want (true, nil)", yes, err)
	}
	if elapsed >= 100*time.Millisecond {
		t.Errorf("plain reader waited %v, want no wait", elapsed)
	}
}

func TestYesNoNilReader(t *testing.T) {
	var out bytes.Buffer
	start := time.Now()
	yes, err := ask.YesNo(&out, "Q? ", nil, nil)
	if !errors.Is(err, io.EOF) || yes {
		t.Fatalf("YesNo(nil) = (%v, %v), want (false, io.EOF)", yes, err)
	}
	if out.String() != "Q? " {
		t.Errorf("output = %q, want %q", out.String(), "Q? ")
	}
	if elapsed := time.Since(start); elapsed >= 100*time.Millisecond {
		t.Errorf("nil reader waited %v, want no wait", elapsed)
	}
}

func TestYesNoAnswers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		typed   string
		want    bool
		wantEOF bool
	}{
		{"enter", "\n", true, false},
		{"crlf", "\r\n", true, false},
		{"y", "y\n", true, false},
		{"Y", "Y\n", true, false},
		{"yes", "yes\n", true, false},
		{"Yes", "Yes\n", true, false},
		{"YES", "YES\n", true, false},
		{"n", "n\n", false, false},
		{"x", "x\n", false, false},
		{"space", " \n", false, false},
		{"leading_space", " yes\n", false, false},
		{"trailing_space", "yes \n", false, false},
		{"eof", "\x04", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			term := testkit.TerminalAnswers(t, tc.typed)
			var out bytes.Buffer
			yes, err := ask.YesNo(&out, "Q? ", bufio.NewReader(term), term)
			if tc.wantEOF {
				if !errors.Is(err, io.EOF) || yes {
					t.Fatalf("typed %q: got (%v, %v), want (false, io.EOF)", tc.typed, yes, err)
				}
				return
			}
			if err != nil || yes != tc.want {
				t.Fatalf("typed %q: got (%v, %v), want (%v, nil)", tc.typed, yes, err, tc.want)
			}
		})
	}
}
