package query

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// NormalizeModel converts a model name or user-entered filter into a lowercase,
// space-separated canonical form. It strips trailing bracketed tags, dates
// (20YYMMDD or 20YY-MM-DD), and trailing "latest" tags, keeps dots between
// digits, and merges adjacent one- or two-digit words into a dotted version.
// It returns an error when nothing remains after normalization.
func NormalizeModel(input string) (string, error) {
	s := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, strings.ToLower(input))
	s = stripTrailingBrackets(s)
	s = stripDashedDates(s)

	var words []string
	for _, w := range splitModelWords(s) {
		if !isCompactDate(w) {
			words = append(words, w)
		}
	}
	for len(words) > 0 && words[len(words)-1] == "latest" {
		words = words[:len(words)-1]
	}
	words = mergeVersionWords(words)
	if len(words) == 0 {
		return "", fmt.Errorf("query normalize model %q: empty after normalization", input)
	}
	return strings.Join(words, " "), nil
}

// MatchModel reports whether the normalized words of filter appear as a
// contiguous sequence of whole words in the normalized model name. It returns
// false when either input is empty or cannot be normalized.
func MatchModel(filter, model string) bool {
	nf, err := NormalizeModel(filter)
	if err != nil {
		return false
	}
	nm, err := NormalizeModel(model)
	if err != nil {
		return false
	}
	fw := strings.Split(nf, " ")
	mw := strings.Split(nm, " ")
	for i := 0; i <= len(mw)-len(fw); i++ {
		if slices.Equal(mw[i:i+len(fw)], fw) {
			return true
		}
	}
	return false
}

func stripTrailingBrackets(s string) string {
	for {
		s = strings.TrimRight(s, " ")
		if !strings.HasSuffix(s, "]") {
			return s
		}
		open := strings.LastIndexByte(s, '[')
		if open < 0 || strings.ContainsRune(s[open+1:len(s)-1], ']') {
			return s
		}
		s = s[:open]
	}
}

func stripDashedDates(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+10 <= len(s) &&
			isDashedDate(s[i:i+10]) &&
			(i == 0 || isSplitAt(s, i-1)) &&
			(i+10 == len(s) || isSplitAt(s, i+10)) {
			b.WriteByte(' ')
			i += 10
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func splitModelWords(s string) []string {
	var words []string
	start := -1
	for i := 0; i < len(s); i++ {
		if isSplitAt(s, i) {
			if start >= 0 {
				words = append(words, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		words = append(words, s[start:])
	}
	return words
}

func isSplitAt(s string, i int) bool {
	switch s[i] {
	case ' ', '-', '_', '/', ':', '@':
		return true
	case '.':
		return !(i > 0 && isDigit(s[i-1]) && i+1 < len(s) && isDigit(s[i+1]))
	default:
		return false
	}
}

func mergeVersionWords(words []string) []string {
	out := make([]string, 0, len(words))
	for i := 0; i < len(words); {
		j := i
		for j < len(words) && isShortDigits(words[j]) {
			j++
		}
		if j-i >= 2 {
			out = append(out, strings.Join(words[i:j], "."))
			i = j
			continue
		}
		out = append(out, words[i])
		i++
	}
	return out
}

func isDashedDate(s string) bool {
	if len(s) != 10 || s[0] != '2' || s[1] != '0' || s[4] != '-' || s[7] != '-' {
		return false
	}
	if !allDigits(s[2:4]) || !allDigits(s[5:7]) || !allDigits(s[8:10]) {
		return false
	}
	month := s[5:7]
	day := s[8:10]
	return month >= "01" && month <= "12" && day >= "01" && day <= "31"
}

func isCompactDate(s string) bool {
	return len(s) == 8 && strings.HasPrefix(s, "20") && allDigits(s)
}

func isShortDigits(s string) bool {
	return len(s) > 0 && len(s) <= 2 && allDigits(s)
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}
