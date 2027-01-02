package testkit

import (
	"os"
	"testing"

	"xs/internal/ask"
)

// Terminal returns a terminal on which somebody has typed text, for a program
// that takes an answer only from a person.
func Terminal(t testing.TB, text string) *os.File {
	t.Helper()
	keys, term := OpenTerminal(t)
	if _, err := keys.WriteString(text); err != nil {
		t.Fatalf("type into terminal: %v", err)
	}
	return term
}

// TerminalAnswers returns a terminal for tests of [Y/n] questions. It disables
// ask.Wait and types each answer in turn through ask.AfterClear, right after
// the question discards earlier input. Once answers run out, or for an empty
// answer, it sends EOF so tests do not hang.
func TerminalAnswers(t testing.TB, answers ...string) *os.File {
	t.Helper()
	keys, term := OpenTerminal(t)
	origWait := ask.Wait
	origAfter := ask.AfterClear
	ask.Wait = 0
	next := 0
	ask.AfterClear = func() {
		reply := "\x04"
		if next < len(answers) {
			if answers[next] != "" {
				reply = answers[next]
			}
			next++
		}
		_, _ = keys.WriteString(reply)
	}
	t.Cleanup(func() {
		ask.Wait = origWait
		ask.AfterClear = origAfter
	})
	return term
}
