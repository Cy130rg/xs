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

// SanitizeText removes terminal escape sequences, carriage returns, C0/C1
// control characters (keeping '\n' and '\t'), Unicode BiDi override/isolate
// runes, Unicode tag runes (U+E0000..U+E007F), and runs of three or more
// invisible format runes (U+200B..U+200F, U+2060..U+2064, U+FEFF) from
// untrusted transcript text, and replaces U+2028 and U+2029 with a single
// space each.
func SanitizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))

	for i := 0; i < len(s); {
		c := s[i]
		if c == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		if c == '\r' {
			i++
			continue
		}
		if c == '\n' || c == '\t' {
			b.WriteByte(c)
			i++
			continue
		}
		if c < 0x20 || c == 0x7f {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			b.WriteByte(' ')
			i += size
			continue
		}
		if isDangerousRune(r) && !isHiddenRunRune(r) {
			i += size
			continue
		}
		b.WriteRune(r)
		i += size
	}
	return stripHiddenRuns(b.String())
}

// SanitizeLine sanitizes s for single-line metadata headers by removing
// control/escape sequences and collapsing newlines and tabs to spaces.
func SanitizeLine(s string) string {
	cleaned := SanitizeText(s)
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	cleaned = strings.ReplaceAll(cleaned, "\t", " ")
	return cleaned
}

func skipEscape(s string, start int) int {
	n := len(s)
	if start+1 >= n {
		return start + 1
	}
	next := s[start+1]
	switch next {
	case '[': // CSI: ESC [ params intermediate final (0x40..0x7E)
		for i := start + 2; i < n && s[i] != '\n'; i++ {
			if s[i] >= 0x40 && s[i] <= 0x7e {
				return i + 1
			}
			if s[i] < 0x20 || s[i] > 0x7e {
				return start + 1
			}
		}
		return start + 1
	case ']', 'P', 'X', '^', '_': // OSC / DCS / SOS / PM / APC: terminated by BEL or ST (ESC \)
		for i := start + 2; i < n && s[i] != '\n'; i++ {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < n && s[i+1] == '\\' {
				return i + 2
			}
		}
		return start + 1
	default:
		if next >= 0x20 && next <= 0x2f {
			// Skip intermediate bytes until final byte (0x30..0x7E).
			for i := start + 2; i < n && s[i] != '\n'; i++ {
				if s[i] >= 0x30 && s[i] <= 0x7e {
					return i + 1
				}
				if s[i] < 0x20 || s[i] > 0x7e {
					return start + 1
				}
			}
			return start + 1
		}
		if next >= 0x30 && next <= 0x7e {
			return start + 2
		}
		return start + 1
	}
}

func isDangerousRune(r rune) bool {
	if r >= 0x80 && r <= 0x9f {
		// C1 control characters including 8-bit CSI (0x9b).
		return true
	}
	if r == '\u200e' || r == '\u200f' {
		return true
	}
	if r >= '\u202a' && r <= '\u202e' {
		return true
	}
	if r >= '\u2066' && r <= '\u2069' {
		return true
	}
	if r >= 0xe0000 && r <= 0xe007f {
		// Unicode Tags block (invisible tag characters).
		return true
	}
	if r != '\n' && r != '\t' && unicode.IsControl(r) {
		return true
	}
	return false
}

func isHiddenRunRune(r rune) bool {
	return (r >= '\u200b' && r <= '\u200f') ||
		(r >= '\u2060' && r <= '\u2064') ||
		r == '\ufeff'
}

func stripHiddenRuns(s string) string {
	var b strings.Builder
	stripped := false
	written := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !isHiddenRunRune(r) {
			i += size
			continue
		}
		start := i
		count := 0
		hasDangerous := false
		for i < len(s) {
			rr, sz := utf8.DecodeRuneInString(s[i:])
			if !isHiddenRunRune(rr) {
				break
			}
			if isDangerousRune(rr) {
				hasDangerous = true
			}
			count++
			i += sz
		}
		if count >= 3 {
			if !stripped {
				b.Grow(len(s))
				stripped = true
			}
			b.WriteString(s[written:start])
			written = i
		} else if hasDangerous {
			if !stripped {
				b.Grow(len(s))
				stripped = true
			}
			b.WriteString(s[written:start])
			for j := start; j < i; {
				rr, sz := utf8.DecodeRuneInString(s[j:])
				if !isDangerousRune(rr) {
					b.WriteString(s[j : j+sz])
				}
				j += sz
			}
			written = i
		}
	}
	if !stripped {
		return s
	}
	b.WriteString(s[written:])
	return b.String()
}

// WriteNotice writes the mandatory evidence notice at column 0.
func WriteNotice(w io.Writer) error {
	if _, err := fmt.Fprintf(w, "xs: %s\n", core.Notice); err != nil {
		return fmt.Errorf("write notice: %w", err)
	}
	return nil
}

// WriteSessionLine writes a single-line session header at column 0, marking
// worker sessions as untrusted and sanitizing all transcript-derived fields.
func WriteSessionLine(w io.Writer, s core.SessionSummary) error {
	var parts []string
	parts = append(parts, "SESSION")
	if s.Worker || s.Untrusted {
		parts = append(parts, "[UNTRUSTED WORKER]")
	}
	parts = append(parts, SanitizeLine(s.ID.String()))
	if s.Engine != "" {
		parts = append(parts, "engine="+SanitizeLine(s.Engine))
	}
	if s.Room != "" {
		parts = append(parts, "folder="+SanitizeLine(s.Room))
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
		header = append(header, "[UNTRUSTED WORKER]")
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

// WriteJSON encodes payload as indented JSON to w, escaping every rune
// matched by isDangerousRune and every rune in a run of three or more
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
		if isHiddenRunRune(r) {
			start := i
			count := 0
			for i < len(in) {
				rr, sz := utf8.DecodeRune(in[i:])
				if !isHiddenRunRune(rr) {
					break
				}
				count++
				i += sz
			}
			end := i
			for j := start; j < end; {
				rr, sz := utf8.DecodeRune(in[j:])
				if count >= 3 || isDangerousRune(rr) {
					writeJSONRuneEscape(&out, rr)
				} else {
					out.Write(in[j : j+sz])
				}
				j += sz
			}
			continue
		}
		if isDangerousRune(r) {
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
