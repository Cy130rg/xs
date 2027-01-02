package ask

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Wait is how long YesNo pauses after printing a question on a terminal before
// throwing away unread input. Tests may shorten it; the program never changes it.
var Wait = 500 * time.Millisecond

// AfterClear is a test hook called right after unread terminal and buffered
// input have been thrown away, just before reading the answer. It is nil in
// the program.
var AfterClear func()

// YesNo prints question to out and reads a [Y/n] answer from in. When term is
// non-nil (the terminal file behind in), it waits Wait, flushes unread input
// from term, and discards bytes already buffered in in before reading. When in
// is nil or ends without any bytes, it returns false and io.EOF.
func YesNo(out io.Writer, question string, in *bufio.Reader, term *os.File) (bool, error) {
	if _, err := fmt.Fprint(out, question); err != nil {
		return false, err
	}
	if in == nil {
		return false, io.EOF
	}
	if term != nil {
		if Wait > 0 {
			time.Sleep(Wait)
		}
		flushTerminal(term)
		if n := in.Buffered(); n > 0 {
			_, _ = in.Discard(n)
		}
		if AfterClear != nil {
			AfterClear()
		}
	}
	line, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if line == "" {
		return false, io.EOF
	}
	return isYes(line), nil
}

func isYes(line string) bool {
	switch strings.ToLower(strings.TrimRight(line, "\r\n")) {
	case "", "y", "yes":
		return true
	default:
		return false
	}
}
