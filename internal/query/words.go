package query

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrNoWords is returned by CompileWords when no searchable letter or digit
// remains after dropping punctuation-only pieces and dangling operators.
var ErrNoWords = errors.New("query has no searchable words")

type token struct {
	text               string
	op, quoted, prefix bool
}

// CompileWords converts free-form search words into a safe FTS5 MATCH query.
// Invalid UTF-8 and NUL bytes become spaces, bare words and phrases are quoted,
// trailing prefix wildcards and binary AND/OR/NOT operators are preserved, and
// pieces without letters or digits are dropped.
func CompileWords(input string) (string, error) {
	s := strings.ReplaceAll(strings.ToValidUTF8(input, " "), "\x00", " ")
	toks := lexWords(s)
	for i := range toks {
		if isOpCandidate(toks[i]) && i > 0 && i < len(toks)-1 &&
			!isOpCandidate(toks[i-1]) && !isOpCandidate(toks[i+1]) {
			toks[i].op = true
		}
	}

	kept := toks[:0]
	for _, t := range toks {
		if t.op || hasWordChar(t.text) {
			kept = append(kept, t)
		}
	}
	final := make([]token, 0, len(kept))
	for i, t := range kept {
		if t.op && (i == 0 || i == len(kept)-1 || kept[i-1].op || kept[i+1].op) {
			continue
		}
		final = append(final, t)
	}
	if len(final) == 0 {
		return "", ErrNoWords
	}

	var b strings.Builder
	for i, t := range final {
		if i > 0 {
			b.WriteByte(' ')
		}
		if t.op {
			b.WriteString(t.text)
			continue
		}
		b.WriteByte('"')
		b.WriteString(strings.ReplaceAll(t.text, `"`, ""))
		b.WriteByte('"')
		if t.prefix {
			b.WriteByte('*')
		}
	}
	return b.String(), nil
}

func lexWords(s string) []token {
	var toks []token
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			i += w
			continue
		}
		if r == '"' {
			i++
			end := strings.IndexByte(s[i:], '"')
			closed := end >= 0
			if !closed {
				end = len(s) - i
			}
			text := s[i : i+end]
			i += end
			if closed {
				i++
			}
			prefix := false
			if closed && i < len(s) && s[i] == '*' && isBoundary(s, i+1) && endsWithWordChar(text) {
				prefix = true
				i++
			}
			toks = append(toks, token{text: text, quoted: true, prefix: prefix})
			continue
		}
		start := i
		for i < len(s) {
			r, rw := utf8.DecodeRuneInString(s[i:])
			if unicode.IsSpace(r) || r == '"' {
				break
			}
			i += rw
		}
		text, prefix := s[start:i], false
		if strings.HasSuffix(text, "*") && endsWithWordChar(text[:len(text)-1]) {
			text, prefix = text[:len(text)-1], true
		}
		toks = append(toks, token{text: text, prefix: prefix})
	}
	return toks
}

func isBoundary(s string, pos int) bool {
	if pos >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[pos:])
	return unicode.IsSpace(r)
}

func isOpCandidate(t token) bool {
	return !t.quoted && !t.prefix && (t.text == "AND" || t.text == "OR" || t.text == "NOT")
}

func hasWordChar(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
}

func endsWithWordChar(s string) bool {
	for len(s) > 0 {
		r, w := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-w]
		if !unicode.IsMark(r) {
			return unicode.IsLetter(r) || unicode.IsDigit(r)
		}
	}
	return false
}
