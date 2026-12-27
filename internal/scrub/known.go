package scrub

import (
	"bytes"
	"regexp"
)

type keyRule struct {
	needles     [][]byte
	re          *regexp.Regexp
	repl        []byte
	checkBefore bool
}

// The parts of a private key whose END was cut off. pemPre is what a tool puts
// before each line: a file name and number, a line number, "> ", "+".
const (
	pemB64  = `(?:[A-Za-z0-9+=]|\\*/)`
	pemNL   = `(?:\r?\n|(?:\\+r)?\\+n)`
	pemSep  = `(?:\r?\n|[ \t]|\\+[nrt])`
	pemPre  = `(?:[^\s"'():\\]{1,200}[:-]\d+[:-])?(?:[ \t>|+-]|\\+t|\\+u003[eE]|\d+(?:[ \t:|→-]|\\+t|\\+u2192))*`
	pemHead = `(?:` + pemNL + pemPre + `(?:(?:Version|Comment|Hash|Charset|MessageID): [^\r\n\\"]{0,100}|[A-Za-z-]{3,20}: [A-Za-z0-9,-]{1,80})?)*`
	pemTail = `(?:(` + pemSep + `{1,4}` + pemPre + `[A-Za-z]{0,14}(?:[0-9+=]|\\*/)` + pemB64 + `{0,14})[ \t]*(?:\\+"|\z))?`
)

var (
	pemNeedle  = []byte("-----BEGIN ")
	pemRepl    = []byte("[REDACTED:private-key]")
	pemBeginRe = regexp.MustCompile(`\A-----BEGIN (?:[A-Z0-9-]+ ){0,4}PRIVATE KEY(?: BLOCK)?-----`)
	pemEndRe   = regexp.MustCompile(`-----END (?:[A-Z0-9-]+ ){0,4}PRIVATE KEY(?: BLOCK)?-----`)
	pemRunRe   = regexp.MustCompile(pemB64 + `{40}`)
	pemCutRe   = regexp.MustCompile(`\A` + pemHead + pemSep + `*` + pemPre + pemB64 + `{40,}(?:` + pemSep + `{1,4}` + pemPre + pemB64 + `{16,})*()` + pemTail)
	keyRules   = []keyRule{
		kr("[REDACTED:anthropic]", false, `\Ask-ant-[A-Za-z0-9_-]{20,}`, "sk-ant-"),
		kr("[REDACTED:openai]", false, `\Ask-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`, "sk-"),
		kr("[REDACTED:openai]", true, `\Ask-[A-Za-z0-9]{48,}`, "sk-"),
		kr("[REDACTED:github]", false, `\Agithub_pat_[A-Za-z0-9_]{20,}`, "github_pat_"),
		kr("[REDACTED:github]", false, `\Agh[pousr]_[A-Za-z0-9]{20,}`, "ghp_", "gho_", "ghu_", "ghs_", "ghr_"),
		kr("[REDACTED:aws]", false, `\AA(?:KIA|SIA|BIA|CCA)[A-Z0-9]{16,}`, "AKIA", "ASIA", "ABIA", "ACCA"),
		kr("[REDACTED:google]", true, `\AAIza[A-Za-z0-9_-]{35,}`, "AIza"),
		kr("[REDACTED:slack]", false, `\Axox[a-z]-[A-Za-z0-9-]{15,}[A-Za-z0-9]`, "xox"),
		kr("[REDACTED:slack-webhook]", false, `\Ahttps:(?:/|\\/){2}hooks\.slack\.com(?:/|\\/)(?:services|workflows|triggers)(?:(?:/|\\/)[A-Za-z0-9_-]{8,}){2,3}(?:/|\\/)[A-Za-z0-9_-]{16,}`, "https://hooks.slack.com", `https:\/\/hooks.slack.com`),
		kr("[REDACTED:stripe]", false, `\A[sr]k_(?:live|test)_[A-Za-z0-9]{20,}`, "sk_", "rk_"),
		kr("[REDACTED:xai]", false, `\Axai-[A-Za-z0-9]{20,}`, "xai-"),
	}
)

func kr(repl string, checkBefore bool, pat string, needles ...string) keyRule {
	ns := make([][]byte, len(needles))
	for i, s := range needles {
		ns[i] = []byte(s)
	}
	return keyRule{ns, regexp.MustCompile(pat), []byte(repl), checkBefore}
}

// Known replaces well-known private key blocks and credential formats in data
// with [REDACTED:kind] placeholders, preserving all other bytes unchanged.
func Known(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return bytes.Clone(data), nil
	}
	out := replaceNeedle(data, pemNeedle, pemRepl, func(cur []byte, hit int) int {
		if inJSONEscape(cur, hit) {
			return 0
		}
		if n := matchPEM(cur, hit); n > 0 {
			return hit + n
		}
		return 0
	})
	for _, r := range keyRules {
		for _, needle := range r.needles {
			if !bytes.Contains(out, needle) {
				continue
			}
			out = replaceNeedle(out, needle, r.repl, func(cur []byte, hit int) int {
				if inJSONEscape(cur, hit) || (r.checkBefore && !validKeyStart(cur, hit)) {
					return 0
				}
				if loc := r.re.FindIndex(cur[hit:]); loc != nil {
					return hit + loc[1]
				}
				return 0
			})
		}
	}
	return cloneIfSame(data, out), nil
}

func cloneIfSame(orig, out []byte) []byte {
	if len(out) == len(orig) && len(orig) > 0 && &out[0] == &orig[0] {
		return bytes.Clone(out)
	}
	return out
}

func replaceNeedle(data, needle, repl []byte, match func(cur []byte, hit int) int) []byte {
	var out []byte
	prev := 0
	for pos := 0; pos < len(data); {
		idx := bytes.Index(data[pos:], needle)
		if idx < 0 {
			break
		}
		hit := pos + idx
		if end := match(data, hit); end > hit {
			if out == nil {
				out = make([]byte, 0, len(data))
			}
			out = append(append(out, data[prev:hit]...), repl...)
			prev, pos = end, end
			continue
		}
		pos = hit + 1
	}
	if out == nil {
		return data
	}
	return append(out, data[prev:]...)
}

// matchPEM gives the length of the private key at start, or 0. It never looks
// past an unescaped quote, so a match stays inside its JSON string.
func matchPEM(data []byte, start int) int {
	loc := pemBeginRe.FindIndex(data[start:])
	if loc == nil {
		return 0
	}
	body := start + loc[1]
	end := body
	for limit := min(len(data), start+20000); end < limit && (data[end] != '"' || backslashes(data, end)%2 == 1); end++ {
	}
	win := data[body:end]
	if next := bytes.Index(win, pemNeedle); next >= 0 {
		win = win[:next]
	}
	if e := pemEndRe.FindIndex(win); e != nil {
		run := pemRunRe.FindIndex(win[:e[0]])
		if run == nil {
			return 0
		}
		if !bytes.ContainsAny(win[run[0]:e[0]], "\"'`()") {
			return loc[1] + e[1]
		}
	}
	if m := pemCutRe.FindSubmatchIndex(win); m != nil {
		return loc[1] + max(m[3], m[5])
	}
	return 0
}

func backslashes(data []byte, pos int) int {
	n := 0
	for i := pos - 1; i >= 0 && data[i] == '\\'; i-- {
		n++
	}
	return n
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isHex4(b []byte) bool {
	return len(b) == 4 && isHexByte(b[0]) && isHexByte(b[1]) && isHexByte(b[2]) && isHexByte(b[3])
}

func endsANSICSI(data []byte, pos int) bool {
	if pos < 3 || (data[pos-1] != 'm' && data[pos-1] != 'K') {
		return false
	}
	i := pos - 2
	for i >= 0 && ((data[i] >= '0' && data[i] <= '9') || data[i] == ';') {
		i--
	}
	if i < 1 || data[i] != '[' {
		return false
	}
	if data[i-1] == 0x1b {
		return true
	}
	return i >= 6 && data[i-5] == 'u' && data[i-4] == '0' && data[i-3] == '0' &&
		data[i-2] == '1' && (data[i-1] == 'b' || data[i-1] == 'B') &&
		backslashes(data, i-5) >= 1
}

func inJSONEscape(data []byte, pos int) bool {
	if pos >= len(data) {
		return false
	}
	if backslashes(data, pos)%2 == 1 {
		if data[pos] == 'u' {
			return pos+5 <= len(data) && isHex4(data[pos+1:pos+5])
		}
		return bytes.IndexByte([]byte(`"\/bfnrt`), data[pos]) >= 0
	}
	for back := 0; back < 4; back++ {
		if pos-back >= 2 && data[pos-back-1] == 'u' && backslashes(data, pos-back-1)%2 == 1 && pos-back+4 <= len(data) && isHex4(data[pos-back:pos-back+4]) {
			return true
		}
	}
	return false
}

func validKeyStart(data []byte, pos int) bool {
	if pos == 0 {
		return true
	}
	p := data[pos-1]
	return !((p >= 'A' && p <= 'Z') || (p >= 'a' && p <= 'z') || (p >= '0' && p <= '9') || p == '_') ||
		(bytes.IndexByte([]byte("nrtbf"), p) >= 0 && backslashes(data, pos-1) >= 1) ||
		(pos >= 6 && isHex4(data[pos-4:pos]) && data[pos-5] == 'u' && backslashes(data, pos-5) >= 1) ||
		endsANSICSI(data, pos) ||
		(pos >= 3 && data[pos-3] == '%' && isHexByte(data[pos-2]) && isHexByte(data[pos-1]))
}
