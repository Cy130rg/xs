package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

const addByHandMsg = "could not update settings safely; add the source to settings.json by hand"

// AddSourceJSON inserts src into the existing settings.json bytes (or creates
// a new document when existing == nil) while preserving every other byte of
// existing. wroteDefaults is true when the built-in sources had to be written
// out because there was no file, no sources key, or sources was null.
func AddSourceJSON(existing []byte, defaults Config, src Source) (updated []byte, wroteDefaults bool, err error) {
	var oldCfg Config
	if existing == nil {
		oldCfg = cloneConfig(defaults)
	} else {
		oldCfg, err = LoadBytes(existing, defaults)
		if err != nil {
			return nil, false, err
		}
	}

	wantCfg := cloneConfig(oldCfg)
	wantCfg.Sources = append(wantCfg.Sources, src)

	if existing == nil {
		updated, err = formatNewSettings(wantCfg.Sources)
		if err != nil {
			return nil, false, err
		}
		if err := verifyAddedSource(updated, defaults, wantCfg); err != nil {
			return nil, false, err
		}
		return updated, true, nil
	}

	updated, wroteDefaults, err = spliceSourceJSON(existing, oldCfg.Sources, src)
	if err != nil {
		return nil, false, err
	}
	if err := verifyAddedSource(updated, defaults, wantCfg); err != nil {
		return nil, false, err
	}
	return updated, wroteDefaults, nil
}

func verifyAddedSource(updated []byte, defaults, want Config) error {
	got, err := LoadBytes(updated, defaults)
	if err != nil {
		return fmt.Errorf("%s: %w", addByHandMsg, err)
	}
	if !reflect.DeepEqual(got, want) {
		return errors.New(addByHandMsg)
	}
	return nil
}

func encodeJSONString(s string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func formatSourceEntry(s Source) (string, error) {
	nameQ, err := encodeJSONString(s.Name)
	if err != nil {
		return "", err
	}
	kindQ, err := encodeJSONString(s.Kind)
	if err != nil {
		return "", err
	}
	pathQ, err := encodeJSONString(s.Path)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, `{"name": %s, "kind": %s, "path": %s`, nameQ, kindQ, pathQ)
	if s.Kind == "session-format" || s.Kind == "worker" {
		if !s.Worker {
			b.WriteString(`, "unattended": false`)
		}
	} else if s.Worker {
		b.WriteString(`, "unattended": true`)
	}
	if s.Hidden {
		b.WriteString(`, "hidden": true`)
	}
	b.WriteByte('}')
	return b.String(), nil
}

func formatSourceList(sources []Source, multiline bool, indent string) (string, error) {
	entries := make([]string, len(sources))
	for i, s := range sources {
		e, err := formatSourceEntry(s)
		if err != nil {
			return "", err
		}
		entries[i] = e
	}
	if !multiline {
		return "[" + strings.Join(entries, ", ") + "]", nil
	}
	itemIndent := indent + "  "
	var b strings.Builder
	b.WriteString("[\n")
	for i, e := range entries {
		b.WriteString(itemIndent)
		b.WriteString(e)
		if i < len(entries)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString(indent)
	b.WriteByte(']')
	return b.String(), nil
}

func formatNewSettings(sources []Source) ([]byte, error) {
	list, err := formatSourceList(sources, true, "  ")
	if err != nil {
		return nil, err
	}
	return []byte("{\n  \"sources\": " + list + "\n}\n"), nil
}

type jsonMember struct {
	key       string
	keyIndent string
	valStart  int
	valEnd    int
}

func spliceSourceJSON(existing []byte, oldSources []Source, src Source) ([]byte, bool, error) {
	openBrace := skipWS(existing, 0)
	if openBrace >= len(existing) || existing[openBrace] != '{' {
		return nil, false, errors.New(addByHandMsg)
	}

	var members []jsonMember
	var lastValEnd int
	var lastKeyIndent string
	i := skipWS(existing, openBrace+1)
	if i >= len(existing) {
		return nil, false, errors.New(addByHandMsg)
	}
	var closeBrace int
	if existing[i] == '}' {
		closeBrace = i
	} else {
		for {
			if i >= len(existing) || existing[i] != '"' {
				return nil, false, errors.New(addByHandMsg)
			}
			keyStart := i
			key, next, err := scanString(existing, i)
			if err != nil {
				return nil, false, errors.New(addByHandMsg)
			}
			i = skipWS(existing, next)
			if i >= len(existing) || existing[i] != ':' {
				return nil, false, errors.New(addByHandMsg)
			}
			valStart := skipWS(existing, i+1)
			valEnd, err := scanValue(existing, valStart)
			if err != nil {
				return nil, false, errors.New(addByHandMsg)
			}
			indent := lineIndent(existing, keyStart)
			members = append(members, jsonMember{
				key:       key,
				keyIndent: indent,
				valStart:  valStart,
				valEnd:    valEnd,
			})
			lastValEnd = valEnd
			lastKeyIndent = indent
			i = skipWS(existing, valEnd)
			if i >= len(existing) {
				return nil, false, errors.New(addByHandMsg)
			}
			if existing[i] == ',' {
				i = skipWS(existing, i+1)
				continue
			}
			if existing[i] == '}' {
				closeBrace = i
				break
			}
			return nil, false, errors.New(addByHandMsg)
		}
	}

	multiline := bytes.ContainsRune(existing[openBrace:closeBrace], '\n')

	var matches []jsonMember
	for _, m := range members {
		if strings.EqualFold(m.key, "sources") {
			matches = append(matches, m)
		}
	}
	if len(matches) > 1 {
		return nil, false, fmt.Errorf("settings has multiple sources keys; add the source to settings.json by hand")
	}

	if len(matches) == 0 {
		allSources := make([]Source, 0, len(oldSources)+1)
		allSources = append(allSources, oldSources...)
		allSources = append(allSources, src)

		if len(members) == 0 {
			list, err := formatSourceList(allSources, true, "  ")
			if err != nil {
				return nil, false, err
			}
			insert := "\n  \"sources\": " + list + "\n"
			return spliceBytes(existing, closeBrace, closeBrace, insert), true, nil
		}

		indent := lastKeyIndent
		if multiline && indent == "" {
			indent = "  "
		}
		list, err := formatSourceList(allSources, multiline, indent)
		if err != nil {
			return nil, false, err
		}
		var insert string
		if multiline {
			insert = ",\n" + indent + `"sources": ` + list
		} else {
			insert = `, "sources": ` + list
		}
		return spliceBytes(existing, lastValEnd, lastValEnd, insert), true, nil
	}

	m := matches[0]
	val := existing[m.valStart:m.valEnd]
	if bytes.Equal(val, []byte("null")) {
		allSources := make([]Source, 0, len(oldSources)+1)
		allSources = append(allSources, oldSources...)
		allSources = append(allSources, src)
		indent := m.keyIndent
		if multiline && indent == "" {
			indent = "  "
		}
		list, err := formatSourceList(allSources, multiline, indent)
		if err != nil {
			return nil, false, err
		}
		return spliceBytes(existing, m.valStart, m.valEnd, list), true, nil
	}

	if len(val) == 0 || val[0] != '[' || val[len(val)-1] != ']' {
		return nil, false, errors.New(addByHandMsg)
	}

	entry, err := formatSourceEntry(src)
	if err != nil {
		return nil, false, err
	}
	arrStart := m.valStart
	arrEnd := m.valEnd - 1
	arrMultiline := bytes.ContainsRune(existing[arrStart:arrEnd+1], '\n')

	j := skipWS(existing, arrStart+1)
	if j == arrEnd {
		// Empty list.
		if arrMultiline {
			itemIndent := m.keyIndent + "  "
			if m.keyIndent == "" && multiline {
				itemIndent = "    "
			}
			return spliceBytes(existing, arrStart+1, arrStart+1, "\n"+itemIndent+entry), false, nil
		}
		if multiline {
			itemIndent := m.keyIndent + "  "
			if m.keyIndent == "" {
				itemIndent = "    "
			}
			insert := "\n" + itemIndent + entry + "\n" + m.keyIndent
			return spliceBytes(existing, arrEnd, arrEnd, insert), false, nil
		}
		return spliceBytes(existing, arrEnd, arrEnd, entry), false, nil
	}

	var lastElemEnd int
	var lastElemIndent string
	for {
		elemStart := j
		elemEnd, err := scanValue(existing, elemStart)
		if err != nil {
			return nil, false, errors.New(addByHandMsg)
		}
		lastElemEnd = elemEnd
		lastElemIndent = lineIndent(existing, elemStart)
		j = skipWS(existing, elemEnd)
		if j >= arrEnd {
			if j != arrEnd {
				return nil, false, errors.New(addByHandMsg)
			}
			break
		}
		if existing[j] == ',' {
			j = skipWS(existing, j+1)
			continue
		}
		return nil, false, errors.New(addByHandMsg)
	}

	if arrMultiline {
		elemIndent := lastElemIndent
		if elemIndent == "" {
			elemIndent = m.keyIndent + "  "
		}
		return spliceBytes(existing, lastElemEnd, lastElemEnd, ",\n"+elemIndent+entry), false, nil
	}
	return spliceBytes(existing, lastElemEnd, lastElemEnd, ", "+entry), false, nil
}

func spliceBytes(b []byte, start, end int, insert string) []byte {
	out := make([]byte, 0, len(b)-(end-start)+len(insert))
	out = append(out, b[:start]...)
	out = append(out, insert...)
	out = append(out, b[end:]...)
	return out
}

func lineIndent(b []byte, pos int) string {
	lineStart := pos
	for lineStart > 0 && b[lineStart-1] != '\n' {
		lineStart--
	}
	end := lineStart
	for end < pos && (b[end] == ' ' || b[end] == '\t') {
		end++
	}
	return string(b[lineStart:end])
}

func skipWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanString(b []byte, i int) (string, int, error) {
	if i >= len(b) || b[i] != '"' {
		return "", 0, errors.New("expected string")
	}
	start := i
	i++
	for i < len(b) {
		c := b[i]
		if c == '\\' {
			i += 2
			continue
		}
		if c == '"' {
			end := i + 1
			var s string
			if err := json.Unmarshal(b[start:end], &s); err != nil {
				return "", 0, err
			}
			return s, end, nil
		}
		i++
	}
	return "", 0, errors.New("unterminated string")
}

func scanValue(b []byte, i int) (int, error) {
	if i >= len(b) {
		return 0, errors.New("unexpected end of JSON")
	}
	switch b[i] {
	case '"':
		_, end, err := scanString(b, i)
		return end, err
	case '{', '[':
		depth := 0
		inStr := false
		for ; i < len(b); i++ {
			c := b[i]
			if inStr {
				if c == '\\' {
					i++
					continue
				}
				if c == '"' {
					inStr = false
				}
				continue
			}
			switch c {
			case '"':
				inStr = true
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, nil
				}
			}
		}
		return 0, errors.New("unterminated compound value")
	default:
		start := i
		for i < len(b) {
			switch b[i] {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				if i == start {
					return 0, errors.New("unexpected token")
				}
				return i, nil
			default:
				i++
			}
		}
		if i == start {
			return 0, errors.New("unexpected token")
		}
		return i, nil
	}
}
