package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"xs/internal/core"
)

const (
	// ExitOK indicates the command succeeded and found its target.
	ExitOK = 0
	// ExitFail indicates nothing was found, a command is unimplemented, or an error occurred.
	ExitFail = 1
	// ExitUsage indicates invalid flags or arguments.
	ExitUsage = 2
)

// IO groups the standard streams passed to command handlers.
type IO struct {
	In  io.Reader
	Out io.Writer
	Err io.Writer
}

// SanitizeText delegates to core.SanitizeText.
func SanitizeText(s string) string {
	return core.SanitizeText(s)
}

// SanitizeLine delegates to core.SanitizeLine.
func SanitizeLine(s string) string {
	return core.SanitizeLine(s)
}

// WriteNotice writes the mandatory evidence notice at column 0.
func WriteNotice(w io.Writer) error {
	if _, err := fmt.Fprintf(w, "xs: %s\n", core.Notice); err != nil {
		return fmt.Errorf("write notice: %w", err)
	}
	return nil
}

// WriteSessionLine writes a single-line session header at column 0, marking
// unattended sessions and sanitizing all transcript-derived fields.
func WriteSessionLine(w io.Writer, s core.SessionSummary) error {
	var parts []string
	parts = append(parts, "SESSION")
	if s.Worker || s.Untrusted {
		parts = append(parts, "[unattended]")
	}
	parts = append(parts, SanitizeLine(s.ID.String()))
	if s.Engine != "" {
		parts = append(parts, "engine="+SanitizeLine(s.Engine))
	}
	if s.Room != "" {
		folder := SanitizeLine(s.Room)
		if needsFolderQuote(folder) {
			parts = append(parts, "folder="+strconv.Quote(folder))
		} else {
			parts = append(parts, "folder="+folder)
		}
	}
	if s.Title != "" {
		parts = append(parts, "title="+strconv.Quote(SanitizeLine(s.Title)))
	}
	if !s.Finished && s.Worker {
		parts = append(parts, "(ended without finishing)")
	}
	if s.Kind != "" && s.Kind != core.KindConversation {
		parts = append(parts, "kind="+SanitizeLine(string(s.Kind)))
	}
	if s.Parent != "" {
		parts = append(parts, "parent="+strconv.Quote(SanitizeLine(s.Parent)))
	}
	parts = append(parts, fmt.Sprintf("turns=%d", s.TurnCount))
	if !s.Started.IsZero() {
		parts = append(parts, "started="+formatLocalTime(s.Started))
	}
	if !s.Ended.IsZero() {
		parts = append(parts, "ended="+formatLocalTime(s.Ended))
	}
	if _, err := fmt.Fprintln(w, strings.Join(parts, " ")); err != nil {
		return fmt.Errorf("write session line: %w", err)
	}
	return nil
}

// WriteTurn writes a turn header at column 0 followed by every line of the
// sanitized transcript text prefixed with "  | " so old text can never appear
// at column 0 or imitate xs's own notice or headers.
func WriteTurn(w io.Writer, t core.Turn, untrusted bool) error {
	var header []string
	header = append(header, fmt.Sprintf("TURN #%d %s", t.Seq, SanitizeLine(string(t.Role))))
	if untrusted {
		header = append(header, "[unattended]")
	}
	switch t.Role {
	case core.RoleToolResult:
		if t.IsError {
			header = append(header, "[TOOL RESULT ERROR]")
		} else {
			header = append(header, "[TOOL RESULT]")
		}
	case core.RoleToolCall:
		header = append(header, "[TOOL CALL]")
	}
	if t.Tool != "" {
		header = append(header, "tool="+strconv.Quote(SanitizeLine(t.Tool)))
	}
	if t.Model != "" {
		header = append(header, "model="+strconv.Quote(SanitizeLine(t.Model)))
	}
	if !t.Time.IsZero() {
		header = append(header, "time="+formatLocalTime(t.Time))
	}
	if _, err := fmt.Fprintln(w, strings.Join(header, " ")); err != nil {
		return fmt.Errorf("write turn header: %w", err)
	}

	cleaned := SanitizeText(t.Text)
	lines := strings.Split(cleaned, "\n")
	for _, line := range lines {
		if _, err := fmt.Fprintf(w, "  | %s\n", line); err != nil {
			return fmt.Errorf("write turn text: %w", err)
		}
	}
	return nil
}

func needsFolderQuote(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '"' }) >= 0
}

// WriteJSON encodes payload as indented JSON to w, escaping every rune
// matched by core.IsDangerousRune and every rune in a run of three or more
// invisible format runes (U+200B..U+200F, U+2060..U+2064, U+FEFF) as \uXXXX
// (using UTF-16 surrogate pairs above U+FFFF). Callers include Notice in their
// payload struct.
func WriteJSON(w io.Writer, payload any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return fmt.Errorf("write json: %w", err)
	}
	if _, err := w.Write(escapeDangerousJSON(buf.Bytes())); err != nil {
		return fmt.Errorf("write json: %w", err)
	}
	return nil
}

func writeJSONRuneEscape(out *bytes.Buffer, r rune) {
	if r > 0xffff {
		r1, r2 := utf16.EncodeRune(r)
		fmt.Fprintf(out, "\\u%04x\\u%04x", r1, r2)
		return
	}
	fmt.Fprintf(out, "\\u%04x", r)
}

func escapeDangerousJSON(in []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(in))
	for i := 0; i < len(in); {
		r, size := utf8.DecodeRune(in[i:])
		if core.IsHiddenRunRune(r) {
			start := i
			count := 0
			for i < len(in) {
				rr, sz := utf8.DecodeRune(in[i:])
				if !core.IsHiddenRunRune(rr) {
					break
				}
				count++
				i += sz
			}
			end := i
			for j := start; j < end; {
				rr, sz := utf8.DecodeRune(in[j:])
				if count >= 3 || core.IsDangerousRune(rr) {
					writeJSONRuneEscape(&out, rr)
				} else {
					out.Write(in[j : j+sz])
				}
				j += sz
			}
			continue
		}
		if core.IsDangerousRune(r) {
			writeJSONRuneEscape(&out, r)
			i += size
			continue
		}
		out.Write(in[i : i+size])
		i += size
	}
	return out.Bytes()
}

func formatLocalTime(t time.Time) string {
	return t.Local().Format("2006-01-02T15:04")
}
