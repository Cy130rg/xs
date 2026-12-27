package scrub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const maxSecretFileSize, minSecretLen, minJSONSecretLen = 1 << 20, 8, 20

var (
	knownSecretRepl   = []byte("[REDACTED:known-secret]")
	envNameRe         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	envSecondAssignRe = regexp.MustCompile(`(?:[ \t;])(?:export[ \t]+)?[A-Za-z_][A-Za-z0-9_]*[ \t]*=`)
	envSkipRe         = regexp.MustCompile(`^(?:(?:source|\.)[ \t]+(?:'[^']+'|"[^"]+"|[^\s#;'"]+)|export(?:[ \t]+[A-Za-z_][A-Za-z0-9_]*)+)(?:[ \t]+#.*)?$`)
)

// LoadSecrets reads exact secret values from the configured files: JSON files
// (string values of 20+ chars), single-line or single private-key files
// (trimmed content as one value), and NAME=value files (optional export prefix,
// spaces around '=', quotes including multi-line values; comments,
// source/./export NAME lines, and unquoted or unescaped double-quoted values
// with $ or ` are skipped; single-quoted values and \$ / \` in double quotes
// are kept). A leading UTF-8 BOM is ignored. Values under 8 characters cannot
// be matched safely and are left out. Missing, unreadable, non-regular,
// over-1 MB, malformed, or empty files return an error naming the path (and
// line number for invalid assignment lines) and never any file content.
func LoadSecrets(ctx context.Context, files []string) ([]string, error) {
	seen := make(map[string]struct{})
	var out []string
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("load secrets: %w", err)
		}
		vals, err := loadSecretFile(path)
		if err != nil {
			return nil, err
		}
		for _, v := range vals {
			if _, ok := seen[v]; !ok {
				seen[v] = struct{}{}
				out = append(out, v)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("load secrets: %w", err)
	}
	return out, nil
}

func loadSecretFile(path string) ([]string, error) {
	if path == "" {
		return nil, fmt.Errorf("load secrets: empty file path")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("load secrets %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("load secrets %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("load secrets %s: not a regular file", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSecretFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("load secrets %s: %w", path, err)
	}
	if len(raw) > maxSecretFileSize {
		return nil, fmt.Errorf("load secrets %s: exceeds 1 MB limit", path)
	}
	vals, err := parseSecretFile(path, raw)
	if err == nil && len(vals) == 0 {
		err = fmt.Errorf("load secrets %s: no usable secret values", path)
	}
	return vals, err
}

func parseSecretFile(path string, raw []byte) ([]string, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if strings.EqualFold(filepath.Ext(path), ".json") {
		if vals, ok := parseJSONSecrets(raw); ok {
			return vals, nil
		}
		return nil, fmt.Errorf("load secrets %s: invalid JSON", path)
	}
	if t := bytes.TrimSpace(raw); len(t) > 0 && (t[0] == '{' || t[0] == '[') {
		if vals, ok := parseJSONSecrets(raw); ok {
			return vals, nil
		}
	}
	base := strings.ToLower(filepath.Base(path))
	if base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") {
		return parseEnvFile(path, raw)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}
	if isSinglePEMBlock(trimmed) {
		return []string{trimmed}, nil
	}
	nonEmpty, onlyLine := 0, ""
	for _, l := range strings.Split(string(raw), "\n") {
		if t := strings.Trim(strings.TrimSuffix(l, "\r"), " \t"); t != "" {
			nonEmpty++
			onlyLine = t
		}
	}
	if nonEmpty == 1 && !looksLikeEnvLine(onlyLine) {
		if utf8.RuneCountInString(onlyLine) >= minSecretLen {
			return []string{onlyLine}, nil
		}
		return nil, nil
	}
	return parseEnvFile(path, raw)
}

func isSinglePEMBlock(s string) bool {
	loc := pemBeginRe.FindStringIndex(s)
	if loc == nil {
		return false
	}
	rest := s[loc[1]:]
	endLoc := pemEndRe.FindStringIndex(rest)
	return endLoc != nil && endLoc[1] == len(rest) && !strings.Contains(rest[:endLoc[0]], "-----BEGIN ") && strings.TrimSpace(rest[:endLoc[0]]) != ""
}

func looksLikeEnvLine(line string) bool {
	if envSkipRe.MatchString(line) || line == "export" || strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
		return true
	}
	rawName, rhs, found := strings.Cut(line, "=")
	name := strings.TrimRight(rawName, " \t")
	return found && envNameRe.MatchString(name) && (rawName != name || (rhs != "" && rhs != "="))
}

func parseJSONSecrets(raw []byte) ([]string, bool) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	var out []string
	var walk func(any)
	walk = func(node any) {
		switch x := node.(type) {
		case string:
			if utf8.RuneCountInString(x) >= minJSONSecretLen && strings.TrimSpace(x) != "" {
				out = append(out, x)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walk(x[k])
			}
		}
	}
	walk(v)
	return out, true
}

func parseEnvFile(path string, raw []byte) ([]string, error) {
	var out []string
	lines := strings.Split(string(raw), "\n")
	for i := 0; i < len(lines); i++ {
		startLine := i + 1
		line := strings.Trim(strings.TrimSuffix(lines[i], "\r"), " \t")
		if line == "" || line[0] == '#' || envSkipRe.MatchString(line) {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimLeft(line[6:], " \t")
		}
		rawName, rhs, found := strings.Cut(line, "=")
		name := strings.TrimRight(rawName, " \t")
		if !found || !envNameRe.MatchString(name) {
			return nil, fmt.Errorf("load secrets %s: line %d: invalid assignment", path, startLine)
		}
		leadSpace := len(rhs) > 0 && (rhs[0] == ' ' || rhs[0] == '\t')
		rhs = strings.TrimLeft(rhs, " \t")
		if rhs == "" || (leadSpace && rhs[0] == '#') {
			continue
		}
		var val string
		var skip bool
		if rhs[0] == '\'' || rhs[0] == '"' {
			var reason string
			val, i, skip, reason = parseQuotedEnv(lines, i, rhs, rhs[0])
			if reason != "" {
				return nil, fmt.Errorf("load secrets %s: line %d: %s", path, startLine, reason)
			}
		} else {
			for j := 1; j < len(rhs); j++ {
				if rhs[j] == '#' && (rhs[j-1] == ' ' || rhs[j-1] == '\t') {
					rhs = rhs[:j]
					break
				}
			}
			val = strings.TrimRight(rhs, " \t")
			if envSecondAssignRe.MatchString(val) {
				return nil, fmt.Errorf("load secrets %s: line %d: multiple assignments on one line", path, startLine)
			}
			skip = strings.ContainsAny(val, "$`")
		}
		if !skip && utf8.RuneCountInString(val) >= minSecretLen {
			out = append(out, val)
		}
	}
	return out, nil
}

func parseQuotedEnv(lines []string, i int, rhs string, quote byte) (string, int, bool, string) {
	cur := rhs[1:]
	var buf strings.Builder
	skip := false
	for {
		for j := 0; j < len(cur); j++ {
			if quote == '"' {
				if cur[j] == '\\' {
					if j+1 < len(cur) {
						switch c := cur[j+1]; c {
						case '\\', '"', '$', '`':
							buf.WriteByte(c)
						case 'n':
							buf.WriteByte('\n')
						case 'r':
							buf.WriteByte('\r')
						case 't':
							buf.WriteByte('\t')
						default:
							buf.WriteByte('\\')
							buf.WriteByte(c)
						}
						j++
						continue
					}
					buf.WriteByte('\\')
					continue
				}
				if cur[j] == '$' || cur[j] == '`' {
					skip = true
				}
			}
			if cur[j] == quote {
				tail := strings.TrimLeft(cur[j+1:], " \t")
				if tail != "" && tail[0] != '#' {
					return "", i, false, "unexpected trailing content after quoted value"
				}
				if skip {
					return "", i, true, ""
				}
				return buf.String(), i, false, ""
			}
			buf.WriteByte(cur[j])
		}
		if i+1 >= len(lines) {
			return "", i, false, "unclosed quoted value"
		}
		buf.WriteByte('\n')
		i++
		cur = strings.TrimSuffix(lines[i], "\r")
	}
}

type secretNeedle struct {
	raw              []byte
	hasQuote, inRepl bool
}

// Secrets replaces exact occurrences of secrets in data with
// [REDACTED:known-secret], longest first, matching raw, JSON-escaped, and
// double-JSON-escaped forms while leaving all other bytes unchanged.
func Secrets(data []byte, secrets []string) ([]byte, error) {
	if len(data) == 0 || len(secrets) == 0 {
		return bytes.Clone(data), nil
	}
	out := data
	for _, n := range buildSecretNeedles(secrets) {
		if !bytes.Contains(out, n.raw) {
			continue
		}
		out = replaceNeedle(out, n.raw, knownSecretRepl, func(cur []byte, hit int) int {
			end := hit + len(n.raw)
			if n.inRepl && bytes.Contains(cur[max(0, end-len(knownSecretRepl)):min(len(cur), hit+len(knownSecretRepl))], knownSecretRepl) {
				return 0
			}
			if inJSONEscape(cur, hit) || inJSONEscape(cur, end) || (n.hasQuote && lineIsValidJSON(cur, hit, end)) {
				return 0
			}
			return end
		})
	}
	return cloneIfSame(data, out), nil
}

func buildSecretNeedles(secrets []string) []secretNeedle {
	seen := make(map[string]struct{}, len(secrets)*4)
	var out []secretNeedle
	add := func(b []byte) {
		if _, ok := seen[string(b)]; len(b) > 0 && !ok {
			seen[string(b)] = struct{}{}
			out = append(out, secretNeedle{b, hasUnescapedQuote(b), bytes.Contains(knownSecretRepl, b)})
		}
	}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		add([]byte(s))
		for _, b1 := range jsonForms(s) {
			add(b1)
			for _, b2 := range jsonForms(string(b1)) {
				add(b2)
			}
		}
	}
	slices.SortFunc(out, func(a, b secretNeedle) int {
		return cmp.Or(cmp.Compare(len(b.raw), len(a.raw)), bytes.Compare(a.raw, b.raw))
	})
	return out
}

func jsonForms(s string) [][]byte {
	var out [][]byte
	for _, esc := range []bool{false, true} {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(esc)
		if enc.Encode(s) == nil && buf.Len() >= 3 {
			b := buf.Bytes()[1 : buf.Len()-2]
			out = append(out, b, asciiEscapeJSON(b))
		}
	}
	return out
}

func asciiEscapeJSON(b []byte) []byte {
	var buf bytes.Buffer
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if r < utf8.RuneSelf || (r == utf8.RuneError && n == 1) {
			buf.WriteByte(b[i])
		} else if r > 0xFFFF {
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&buf, `\u%04x\u%04x`, r1, r2)
		} else {
			fmt.Fprintf(&buf, `\u%04x`, r)
		}
		i += n
	}
	return buf.Bytes()
}

func hasUnescapedQuote(b []byte) bool {
	for i, c := range b {
		if c == '"' && backslashes(b, i)%2 == 0 {
			return true
		}
	}
	return false
}

func lineIsValidJSON(data []byte, start, end int) bool {
	ls, le := bytes.LastIndexByte(data[:start], '\n')+1, bytes.IndexByte(data[end:], '\n')
	if le < 0 {
		le = len(data)
	} else {
		le += end
	}
	return json.Valid(bytes.TrimSuffix(data[ls:le], []byte{'\r'}))
}
