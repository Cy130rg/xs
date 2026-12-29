package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"xs/internal/core"
	"xs/internal/fsx"
)

// MaxCheckFindings is the maximum number of findings printed by xs check before
// summarizing the remainder.
const MaxCheckFindings = 20

const (
	effectLeaveOut  = "xs leaves the whole session out"
	effectSkipLine  = "xs skips the line"
	effectNoSearch  = "a search never finds the session"
	effectWaitBreak = "xs collect waits for it"
)

var errOversized = errors.New("file exceeds size limit")

// Finding describes one problem found in a session-format file.
// Line is 1-based for line problems, or 0 for whole-file problems.
// Reason and Effect never contain values, keys, or error text from the file.
type Finding struct {
	Line   int
	Reason string
	Effect string
}

// String formats a finding as a single line matching xs check's output format.
func (f Finding) String() string {
	if f.Line > 0 {
		return fmt.Sprintf("line %d: %s; %s.", f.Line, f.Reason, f.Effect)
	}
	return fmt.Sprintf("file: %s; %s.", f.Reason, f.Effect)
}

// CheckResult summarizes checking one session-format file.
type CheckResult struct {
	Lines    int
	Turns    int
	Findings []Finding
}

type bodyLineKind int

const (
	bodyBlank bodyLineKind = iota
	bodyTurn
	bodyEnd
	bodySkipped
)

type sizeCapReader struct {
	r    io.Reader
	left int64
}

func (l *sizeCapReader) Read(p []byte) (int, error) {
	if l.left < 0 {
		return 0, errOversized
	}
	if len(p) == 0 {
		return 0, nil
	}
	if l.left == 0 {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			l.left = -1
			return 0, errOversized
		}
		return 0, err
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

// CheckFile safely opens path as a regular file and checks it as the
// session-format reader does, reporting every problem without returning any
// content from the file. Symlinks, directories, special files, and unreadable
// paths return an error whose text is sanitized.
func CheckFile(ctx context.Context, path string) (CheckResult, error) {
	if err := ctx.Err(); err != nil {
		return CheckResult{}, err
	}
	cleanPath := core.SanitizeLine(path)
	if path == "" || strings.ContainsRune(path, 0) {
		return CheckResult{}, fmt.Errorf("cannot open %s: invalid path", cleanPath)
	}
	if path == "/" || strings.HasSuffix(path, "/") || strings.HasSuffix(path, string(filepath.Separator)) {
		if _, err := os.Lstat(path); err != nil {
			return CheckResult{}, fmt.Errorf("cannot open %s: %w", cleanPath, pathCause(err))
		}
		return CheckResult{}, fmt.Errorf("cannot open %s: not a regular file", cleanPath)
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return CheckResult{}, fmt.Errorf("cannot open %s: not a regular file", cleanPath)
	}
	f, err := fsx.OpenRegular(dir, base)
	if err != nil {
		return CheckResult{}, openCheckError(cleanPath, err)
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return CheckResult{}, fmt.Errorf("cannot open %s: %w", cleanPath, pathCause(err))
	}
	if fi.Size() > MaxFileSize {
		findings := checkFileName(base)
		findings = append(findings, Finding{Reason: "file is over 64 MiB", Effect: effectLeaveOut})
		return CheckResult{Findings: findings}, nil
	}
	return Check(ctx, base, f)
}

func openCheckError(cleanPath string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot open %s: %w", cleanPath, pathCause(err))
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("cannot open %s: %w", cleanPath, pathCause(err))
	}
	msg := err.Error()
	if strings.Contains(msg, "symlink") {
		return fmt.Errorf("cannot open %s: symlink is refused", cleanPath)
	}
	if strings.Contains(msg, "not a regular file") || strings.Contains(msg, "not regular") {
		return fmt.Errorf("cannot open %s: not a regular file", cleanPath)
	}
	return fmt.Errorf("cannot open %s: %s", cleanPath, core.SanitizeLine(msg))
}

// Check inspects one session-format stream with file name name using the same
// header and body rules as Source.Parse. A trailing non-blank line without a
// line break is reported as waiting for xs collect and is not counted as a
// turn.
func Check(ctx context.Context, name string, r io.Reader) (CheckResult, error) {
	if err := ctx.Err(); err != nil {
		return CheckResult{}, err
	}
	var findings []Finding
	if name != "" {
		findings = append(findings, checkFileName(filepath.Base(name))...)
	}
	if r == nil {
		return CheckResult{}, errors.New("nil reader")
	}

	br := bufio.NewReader(&sizeCapReader{r: r, left: MaxFileSize})
	lines := 0
	turns := 0

	line, readErr := br.ReadBytes('\n')
	if errors.Is(readErr, errOversized) {
		findings = append(findings, Finding{Reason: "file is over 64 MiB", Effect: effectLeaveOut})
		return CheckResult{Findings: findings}, nil
	}
	if readErr != nil && readErr != io.EOF {
		return CheckResult{}, readErr
	}
	if len(line) == 0 && readErr == io.EOF {
		_, hf, _ := inspectHeaderLine(line)
		findings = append(findings, hf...)
		findings = append(findings, Finding{Reason: "no turn that xs can use", Effect: effectNoSearch})
		return CheckResult{Findings: findings}, nil
	}

	lines = 1
	_, hf, _ := inspectHeaderLine(line)
	findings = append(findings, hf...)
	if !bytes.HasSuffix(line, []byte("\n")) && len(bytes.TrimSpace(line)) > 0 {
		findings = append(findings, Finding{Line: 1, Reason: "no trailing line break", Effect: effectWaitBreak})
	}

	for readErr != io.EOF {
		if err := ctx.Err(); err != nil {
			return CheckResult{}, err
		}
		line, readErr = br.ReadBytes('\n')
		if errors.Is(readErr, errOversized) {
			findings = append(findings, Finding{Reason: "file is over 64 MiB", Effect: effectLeaveOut})
			return CheckResult{Lines: lines, Turns: turns, Findings: findings}, nil
		}
		if readErr != nil && readErr != io.EOF {
			return CheckResult{}, readErr
		}
		if len(line) == 0 && readErr == io.EOF {
			break
		}
		lines++
		if !bytes.HasSuffix(line, []byte("\n")) {
			if len(bytes.TrimSpace(line)) > 0 {
				findings = append(findings, Finding{Line: lines, Reason: "no trailing line break", Effect: effectWaitBreak})
			}
			break
		}
		_, _, kind, lf := inspectBodyLine(line, lines)
		if kind == bodyTurn {
			turns++
		}
		findings = append(findings, lf...)
	}

	if turns == 0 {
		findings = append(findings, Finding{Reason: "no turn that xs can use", Effect: effectNoSearch})
	}
	return CheckResult{Lines: lines, Turns: turns, Findings: findings}, nil
}

func checkFileName(base string) []Finding {
	if base == "" {
		return nil
	}
	if !strings.HasSuffix(base, ".jsonl") {
		return []Finding{{Reason: `file name must end in ".jsonl"`, Effect: effectLeaveOut}}
	}
	if _, ok := nativeID(base); !ok {
		return []Finding{{
			Reason: `file name is refused (use only A-Z, a-z, 0-9, ".", "_", "-", no leading ".", at most 200 characters before ".jsonl")`,
			Effect: effectLeaveOut,
		}}
	}
	return nil
}

// inspectHeaderLine validates the first line of a session-format file and
// returns every problem found. The returned bool is true iff the line has no
// fatal problem that would make xs leave the whole session out.
func inspectHeaderLine(line []byte) (sessionHeader, []Finding, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return sessionHeader{}, []Finding{{Line: 1, Reason: "empty first line", Effect: effectLeaveOut}}, false
	}
	if !json.Valid(trimmed) {
		return sessionHeader{}, []Finding{{Line: 1, Reason: "not valid JSON", Effect: effectLeaveOut}}, false
	}
	if trimmed[0] != '{' {
		return sessionHeader{}, []Finding{{Line: 1, Reason: "must be a JSON object", Effect: effectLeaveOut}}, false
	}

	var h sessionHeader
	var findings []Finding
	badType := map[string]bool{}
	fatal := false

	if err := json.Unmarshal(trimmed, &h); err != nil {
		fatal = true
		badFields, parsed := decodeHeaderFields(trimmed)
		h = parsed
		if len(badFields) == 0 {
			var ute *json.UnmarshalTypeError
			if errors.As(err, &ute) {
				if field := canonicalHeaderField(ute.Field); field != "" {
					badFields = []string{field}
				}
			}
		}
		if len(badFields) == 0 {
			findings = append(findings, Finding{Line: 1, Reason: "a field has the wrong type", Effect: effectLeaveOut})
		} else {
			for _, field := range badFields {
				badType[field] = true
				findings = append(findings, Finding{
					Line:   1,
					Reason: fmt.Sprintf("%q has the wrong type", field),
					Effect: effectLeaveOut,
				})
			}
		}
	}

	if !badType["type"] && h.Type != "session" {
		fatal = true
		findings = append(findings, Finding{Line: 1, Reason: `"type" must be "session"`, Effect: effectLeaveOut})
	}
	if !badType["version"] {
		if h.Version == nil {
			fatal = true
			findings = append(findings, Finding{Line: 1, Reason: `missing "version" (must be 1)`, Effect: effectLeaveOut})
		} else if *h.Version != 1 {
			fatal = true
			findings = append(findings, Finding{Line: 1, Reason: `"version" must be 1`, Effect: effectLeaveOut})
		}
	}
	if !badType["engine"] {
		if h.Engine == "" {
			fatal = true
			findings = append(findings, Finding{Line: 1, Reason: `missing "engine"`, Effect: effectLeaveOut})
		} else if !isTokenChars(h.Engine, true) {
			fatal = true
			findings = append(findings, Finding{
				Line:   1,
				Reason: `"engine" may contain only A-Z, a-z, 0-9, ".", "_", "/", and "-"`,
				Effect: effectLeaveOut,
			})
		}
	}
	if !badType["cwd"] {
		if h.Cwd == "" {
			fatal = true
			findings = append(findings, Finding{Line: 1, Reason: `missing "cwd"`, Effect: effectLeaveOut})
		} else {
			if !filepath.IsAbs(h.Cwd) {
				fatal = true
				findings = append(findings, Finding{Line: 1, Reason: `"cwd" must be an absolute path`, Effect: effectLeaveOut})
			}
			if strings.ContainsRune(h.Cwd, 0) {
				fatal = true
				findings = append(findings, Finding{Line: 1, Reason: `"cwd" contains a NUL character`, Effect: effectLeaveOut})
			}
			if utf8.RuneCountInString(h.Cwd) > maxCwdRunes {
				fatal = true
				findings = append(findings, Finding{
					Line:   1,
					Reason: fmt.Sprintf(`"cwd" exceeds %d characters`, maxCwdRunes),
					Effect: effectLeaveOut,
				})
			}
		}
	}

	room, roomField := h.Folder, "folder"
	if room == "" {
		room, roomField = h.Project, "project"
	}
	if !badType[roomField] && room != "" {
		if !isTokenChars(room, true) {
			fatal = true
			findings = append(findings, Finding{
				Line:   1,
				Reason: fmt.Sprintf(`%q may contain only A-Z, a-z, 0-9, ".", "_", "/", and "-"`, roomField),
				Effect: effectLeaveOut,
			})
		}
		if len(room) > maxRoomLen {
			findings = append(findings, Finding{
				Line:   1,
				Reason: fmt.Sprintf(`%q is over %d characters`, roomField, maxRoomLen),
				Effect: fmt.Sprintf("xs cuts it after %d characters", maxRoomLen),
			})
		}
	}

	if !badType["started"] && h.Started != "" {
		if _, err := time.Parse(time.RFC3339Nano, h.Started); err != nil {
			findings = append(findings, Finding{
				Line:   1,
				Reason: `"started" is not an RFC 3339 time`,
				Effect: "xs ignores it",
			})
		}
	}
	if len(bytes.TrimSpace(h.Parent)) > 0 && parseParent(h.Parent) == "" {
		findings = append(findings, Finding{
			Line:   1,
			Reason: fmt.Sprintf(`"parent" is not a valid session ID of at most %d characters`, maxParentRunes),
			Effect: "xs ignores it",
		})
	}

	return h, findings, !fatal
}

// inspectBodyLine validates a single non-header line of a session-format file.
// When kind is bodySkipped, findings contains exactly one finding with
// effectSkipLine; otherwise findings contains no skip or leave-out findings.
func inspectBodyLine(line []byte, lineNum int) (turnRecord, core.Role, bodyLineKind, []Finding) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return turnRecord{}, "", bodyBlank, nil
	}
	if !json.Valid(trimmed) {
		return turnRecord{}, "", bodySkipped, []Finding{{Line: lineNum, Reason: "not valid JSON", Effect: effectSkipLine}}
	}
	if trimmed[0] != '{' {
		return turnRecord{}, "", bodySkipped, []Finding{{Line: lineNum, Reason: "must be a JSON object", Effect: effectSkipLine}}
	}

	var rec turnRecord
	if err := json.Unmarshal(trimmed, &rec); err != nil {
		reason := "a field has the wrong type"
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			if field := canonicalTurnField(ute.Field); field != "" {
				reason = fmt.Sprintf("%q has the wrong type", field)
			}
		} else if field := wrongTurnFieldType(trimmed); field != "" {
			reason = fmt.Sprintf("%q has the wrong type", field)
		}
		return turnRecord{}, "", bodySkipped, []Finding{{Line: lineNum, Reason: reason, Effect: effectSkipLine}}
	}

	var findings []Finding
	switch rec.Type {
	case "turn":
		role := core.ParseRole(rec.Role)
		if !role.Valid() {
			return turnRecord{}, "", bodySkipped, []Finding{{
				Line:   lineNum,
				Reason: `"role" must be user, assistant, tool_call, tool_result or system`,
				Effect: effectSkipLine,
			}}
		}
		if rec.Time == "" {
			findings = append(findings, Finding{Line: lineNum, Reason: `missing "time"`, Effect: "xs leaves the time empty"})
		} else if _, err := time.Parse(time.RFC3339Nano, rec.Time); err != nil {
			findings = append(findings, Finding{Line: lineNum, Reason: `"time" is not an RFC 3339 time`, Effect: "xs ignores it"})
		}
		if rec.Text == nil {
			findings = append(findings, Finding{Line: lineNum, Reason: `missing "text"`, Effect: "xs indexes an empty turn"})
		}
		return rec, role, bodyTurn, findings
	case "end":
		if rec.Time == "" {
			findings = append(findings, Finding{Line: lineNum, Reason: `missing "time"`, Effect: "xs leaves the time empty"})
		} else if _, err := time.Parse(time.RFC3339Nano, rec.Time); err != nil {
			findings = append(findings, Finding{Line: lineNum, Reason: `"time" is not an RFC 3339 time`, Effect: "xs ignores it"})
		}
		return rec, "", bodyEnd, findings
	case "session":
		return turnRecord{}, "", bodySkipped, []Finding{{
			Line:   lineNum,
			Reason: `extra "session" line`,
			Effect: effectSkipLine,
		}}
	default:
		return turnRecord{}, "", bodySkipped, []Finding{{
			Line:   lineNum,
			Reason: `"type" must be "turn" or "end"`,
			Effect: effectSkipLine,
		}}
	}
}

var headerFields = []string{
	"type", "version", "engine", "folder", "project", "cwd",
	"title", "job", "model", "started", "attended",
}

func canonicalHeaderField(key string) string {
	for _, f := range headerFields {
		if strings.EqualFold(key, f) {
			return f
		}
	}
	return ""
}

func decodeHeaderFields(trimmed []byte) ([]string, sessionHeader) {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, sessionHeader{}
	}
	var h sessionHeader
	var bad []string
	seenBad := map[string]bool{}
	markBad := func(field string) {
		if !seenBad[field] {
			seenBad[field] = true
			bad = append(bad, field)
		}
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			break
		}
		key, ok := keyTok.(string)
		if !ok {
			break
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			break
		}
		if strings.EqualFold(key, "parent") {
			h.Parent = raw
			continue
		}
		field := canonicalHeaderField(key)
		if field == "" {
			continue
		}
		switch field {
		case "type":
			if err := json.Unmarshal(raw, &h.Type); err != nil {
				markBad(field)
			}
		case "version":
			if err := json.Unmarshal(raw, &h.Version); err != nil {
				markBad(field)
			}
		case "engine":
			if err := json.Unmarshal(raw, &h.Engine); err != nil {
				markBad(field)
			}
		case "folder":
			if err := json.Unmarshal(raw, &h.Folder); err != nil {
				markBad(field)
			}
		case "project":
			if err := json.Unmarshal(raw, &h.Project); err != nil {
				markBad(field)
			}
		case "cwd":
			if err := json.Unmarshal(raw, &h.Cwd); err != nil {
				markBad(field)
			}
		case "title":
			if err := json.Unmarshal(raw, &h.Title); err != nil {
				markBad(field)
			}
		case "job":
			if err := json.Unmarshal(raw, &h.Job); err != nil {
				markBad(field)
			}
		case "model":
			if err := json.Unmarshal(raw, &h.Model); err != nil {
				markBad(field)
			}
		case "started":
			if err := json.Unmarshal(raw, &h.Started); err != nil {
				markBad(field)
			}
		case "attended":
			if err := json.Unmarshal(raw, &h.Attended); err != nil {
				markBad(field)
			}
		}
	}
	return bad, h
}

var turnFields = []string{"type", "time", "role", "text", "tool", "model", "is_error"}

func canonicalTurnField(key string) string {
	for _, f := range turnFields {
		if strings.EqualFold(key, f) {
			return f
		}
	}
	return ""
}

func wrongTurnFieldType(trimmed []byte) string {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return ""
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			break
		}
		key, ok := keyTok.(string)
		if !ok {
			break
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			break
		}
		field := canonicalTurnField(key)
		if field == "" {
			continue
		}
		var unmarshalErr error
		switch field {
		case "is_error":
			var v bool
			unmarshalErr = json.Unmarshal(raw, &v)
		case "text":
			var v *string
			unmarshalErr = json.Unmarshal(raw, &v)
		default:
			var v string
			unmarshalErr = json.Unmarshal(raw, &v)
		}
		if unmarshalErr != nil {
			return field
		}
	}
	return ""
}
