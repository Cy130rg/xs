package scrub

import (
	"bytes"
	"encoding/base64"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	reRedacted        = regexp.MustCompile(`\[REDACTED:[^\]\r\n]+\]`)
	reJWT             = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{2,}\.[A-Za-z0-9_-]{2,}\.[A-Za-z0-9_-]{2,}`)
	reGoogle          = regexp.MustCompile(`ya29\.[A-Za-z0-9._-]{10,}|1//0[A-Za-z0-9_-]{12,}`)
	reBearer          = regexp.MustCompile(`(?i)\bbearer[ \t]+([^\s"'` + "`" + `,;)\]}]+)`)
	reAuthToken       = regexp.MustCompile(`(?i)\bauthorization[ \t]*:[ \t]*token[ \t]+([^\s"'` + "`" + `,;)\]}]+)`)
	reBasic           = regexp.MustCompile(`(?i)\bbasic[ \t]+([A-Za-z0-9+/=_-]{4,})`)
	reURLPass         = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*)://([^:\s/@?#"'\` + "`" + `<>]+):([^\s/@?#"'\` + "`" + `<>]+)@([A-Za-z0-9._\-\[])`)
	reAssign          = regexp.MustCompile(`(?i)([A-Za-z0-9_-]*(?:password|passwd|passphrase|secret|api[_-]?key|access[_-]?key|private[_-]?key|token))(["']?)[ \t]*(=>|:=|=|:)[ \t]*(?:"([^"\r\n]+)"|'([^'\r\n]+)'|` + "`([^`\\r\\n]+)`" + `|([^\s"'` + "`" + `,;()[\]{}&]+))`)
	reEntropy         = regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}`)
	reHexRun          = regexp.MustCompile(`[0-9a-f]{8,}(?:-[0-9a-f]{4,})*`)
	reWord            = regexp.MustCompile(`[A-Z]?[a-z]{3,}`)
	reHexOrUUID       = regexp.MustCompile(`(?i)^(?:[0-9a-f]+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
	reDigitGroup      = regexp.MustCompile(`[A-Za-z][0-9]+|[0-9]+[A-Za-z]`)
	rePlainWord       = regexp.MustCompile(`^[A-Za-z][a-z]*$`)
	reAuthChars       = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)
	rePathPrefix      = regexp.MustCompile(`^(?:/|\.{1,2}/|~/|[A-Za-z]:[\\/])`)
	reNonSecretPrefix = regexp.MustCompile(`(?i)^(?:toolu_|msg_|call_|req_|resp_|chatcmpl-|thread_|run_|sess_|evt_|sha256-|sha384-|sha512-|sha1-|md5-)`)
	reSumLead         = regexp.MustCompile(`(?i)(?:sha256|sha384|sha512|sha1|md5|h1):$`)
	rePlaceholder     = regexp.MustCompile(`(?i)^(?:$|\$(?:[a-z_][a-z0-9_]*|\{[a-z_][a-z0-9_]*\})$|<[^>]+>$|.*(?:example|changeme|placeholder|replace[-_]me|your[-_]|xxxx))`)
)

// Guess applies looser secret heuristics intended for the search index only,
// never for raw copies. It replaces only the secret portion of each match with
// [REDACTED:kind] and leaves existing [REDACTED:...] markers untouched.
func Guess(text string) (string, error) {
	if text == "" {
		return "", nil
	}
	text = replaceMatches(text, reJWT, "[REDACTED:jwt]", func(s string, m []int) (int, int, bool) {
		return m[0], m[1], (m[0] == 0 || !isTokenByte(s[m[0]-1])) && (m[1] == len(s) || !isTokenByte(s[m[1]])) && !isPlaceholder(s[m[0]:m[1]])
	})
	text = replaceMatches(text, reGoogle, "[REDACTED:google_token]", func(s string, m []int) (int, int, bool) {
		tok := s[m[0]:m[1]]
		if m[0] > 0 && (isTokenByte(s[m[0]-1]) || s[m[0]-1] == '.' || (strings.HasPrefix(tok, "1//0") && s[m[0]-1] == '/')) {
			return 0, 0, false
		}
		if strings.HasPrefix(tok, "ya29.") {
			if tok = strings.TrimRight(tok, "."); len(tok) < len("ya29.")+10 {
				return 0, 0, false
			}
		}
		return m[0], m[0] + len(tok), !isPlaceholder(tok)
	})
	authToken := func(minLen int) func(string, []int) (int, int, bool) {
		return func(s string, m []int) (int, int, bool) {
			val := strings.TrimRight(s[m[2]:m[3]], ".!?")
			ok := (m[0] == 0 || s[m[0]-1] != '-') && len(val) >= minLen && !isPlaceholder(val) && !rePlainWord.MatchString(val) && reAuthChars.MatchString(val)
			return m[2], m[2] + len(val), ok
		}
	}
	text = replaceMatches(text, reBearer, "[REDACTED:bearer]", authToken(8))
	text = replaceMatches(text, reAuthToken, "[REDACTED:auth_token]", authToken(6))
	text = replaceMatches(text, reBasic, "[REDACTED:basic_auth]", func(s string, m []int) (int, int, bool) {
		if m[0] > 0 && s[m[0]-1] == '-' {
			return 0, 0, false
		}
		val := s[m[2]:m[3]]
		raw, ok := decodeBase64(val)
		if !ok || isPlaceholder(val) || !isPrintableUTF8(raw, false) {
			return 0, 0, false
		}
		user, pass, hasColon := strings.Cut(string(raw), ":")
		return m[2], m[3], hasColon && user != "" && pass != "" && !strings.ContainsAny(user, " \t\r\n") && !isPlaceholder(pass)
	})
	text = replaceMatches(text, reURLPass, "[REDACTED:url_password]", func(s string, m []int) (int, int, bool) {
		return m[6], m[7], !isPlaceholder(s[m[6]:m[7]])
	})
	text = replaceMatches(text, reAssign, "[REDACTED:secret]", func(s string, m []int) (int, int, bool) {
		vs, ve, unquoted := m[14], m[15], true
		for i := 8; i <= 12; i += 2 {
			if m[i] >= 0 {
				vs, ve, unquoted = m[i], m[i+1], false
				break
			}
		}
		val := s[vs:ve]
		if unquoted {
			if s[m[6]:m[7]] == "=" && strings.HasPrefix(val, "=") {
				return 0, 0, false
			}
			val = strings.TrimRight(val, ".")
			ve = vs + len(val)
		}
		l, u, d := charClasses(val)
		isPath := rePathPrefix.MatchString(val) || (strings.Count(val, "/") >= 2 && !looksRandom(val))
		return vs, ve, d && (l || u) && !isPlaceholder(val) && !isPath && !reNonSecretPrefix.MatchString(val)
	})
	text = replaceMatches(text, reEntropy, "[REDACTED:high_entropy]", func(s string, m []int) (int, int, bool) {
		tok := s[m[0]:m[1]]
		if isPlaceholder(tok) {
			return 0, 0, false
		}
		l, u, d := charClasses(tok)
		ent := shannonEntropy(tok)
		if !d || (l && u && ent < 4.0) || (!(l && u) && (!(l || u) || ent < 4.4)) {
			return 0, 0, false
		}
		rest := reHexRun.ReplaceAllString(tok, "")
		if len(rest) < 16 || (strings.Contains(rest, "/") && mostlyWords(rest) && !slices.ContainsFunc(strings.Split(rest, "/"), keyLike)) {
			return 0, 0, false
		}
		skip := !looksRandom(rest) || reHexOrUUID.MatchString(tok) || reNonSecretPrefix.MatchString(tok) ||
			reSumLead.MatchString(s[max(0, m[0]-8):m[0]]) || isReadableOrImageBase64(tok)
		return m[0], m[1], !skip
	})
	return text, nil
}

func replaceMatches(text string, re *regexp.Regexp, repl string, pick func(string, []int) (int, int, bool)) string {
	protected := reRedacted.FindAllStringIndex(text, -1)
	var b strings.Builder
	pos := 0
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		start, end, ok := pick(text, m)
		if !ok || start < pos || end <= start || slices.ContainsFunc(protected, func(p []int) bool { return start < p[1] && p[0] < end }) {
			continue
		}
		b.WriteString(text[pos:start])
		b.WriteString(repl)
		pos = end
	}
	if pos == 0 {
		return text
	}
	b.WriteString(text[pos:])
	return b.String()
}

func isTokenByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func isPlaceholder(s string) bool { return rePlaceholder.MatchString(strings.TrimSpace(s)) }

func charClasses(s string) (lower, upper, digit bool) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		lower, upper, digit = lower || (c >= 'a' && c <= 'z'), upper || (c >= 'A' && c <= 'Z'), digit || (c >= '0' && c <= '9')
	}
	return
}

func shannonEntropy(s string) float64 {
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n, ent := float64(len(s)), 0.0
	for _, c := range counts {
		if c > 0 {
			p := float64(c) / n
			ent -= p * math.Log2(p)
		}
	}
	return ent
}

// looksRandom counts the groups of digits that touch a letter. A path, a name
// made of words or an alphabet has one or two (v2, HTTP2); a random run has more.
func looksRandom(s string) bool { return len(reDigitGroup.FindAllString(s, 3)) == 3 }

func mostlyWords(s string) bool {
	n := 0
	for _, m := range reWord.FindAllStringIndex(s, -1) {
		n += m[1] - m[0]
	}
	return n*2 >= len(s)
}

// keyLike reports whether one part of a path looks like a key by itself.
func keyLike(p string) bool {
	return len(p) >= 16 && ((looksRandom(p) && !mostlyWords(p)) || len(reDigitGroup.FindAllString(p, 6)) == 6)
}

func decodeBase64(s string) ([]byte, bool) {
	hasStd, hasURL, trimmed := strings.ContainsAny(s, "+/"), strings.ContainsAny(s, "-_"), strings.TrimRight(s, "=")
	if (hasStd && hasURL) || len(trimmed)%4 == 1 {
		return nil, false
	}
	enc := base64.RawStdEncoding
	if hasURL {
		enc = base64.RawURLEncoding
	}
	b, err := enc.Strict().DecodeString(trimmed)
	return b, err == nil
}

func isPrintableUTF8(b []byte, allowNewlines bool) bool {
	if len(b) == 0 || !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if allowNewlines && (r == '\t' || r == '\n' || r == '\r') {
			continue
		}
		if r < 0x20 || r == 0x7f || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func isReadableOrImageBase64(tok string) bool {
	raw, ok := decodeBase64(tok)
	return ok && len(raw) > 0 && (bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")) ||
		bytes.HasPrefix(raw, []byte("\xff\xd8\xff")) ||
		bytes.HasPrefix(raw, []byte("GIF87a")) || bytes.HasPrefix(raw, []byte("GIF89a")) ||
		(len(raw) >= 12 && bytes.HasPrefix(raw, []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP"))) ||
		(len(raw) >= 14 && raw[0] == 'B' && raw[1] == 'M' && bytes.Equal(raw[6:10], []byte{0, 0, 0, 0})) ||
		bytes.HasPrefix(raw, []byte("II*\x00")) || bytes.HasPrefix(raw, []byte("MM\x00*")) ||
		bytes.HasPrefix(raw, []byte("\x00\x00\x01\x00")) ||
		isPrintableUTF8(raw, true))
}
