package core

import (
	"fmt"
	"strings"
	"unicode"
)

// SessionID uniquely identifies a session across configured sources.
// Source comes from user settings, never from inside a transcript file.
type SessionID struct {
	Source string `json:"source"`
	Native string `json:"native"`
}

// String formats id as "source:native", or "" when both fields are empty.
func (id SessionID) String() string {
	if id.IsZero() {
		return ""
	}
	return id.Source + ":" + id.Native
}

// IsZero reports whether both Source and Native are empty.
func (id SessionID) IsZero() bool {
	return id.Source == "" && id.Native == ""
}

// Valid reports whether Source and Native are non-empty, not "." or "..", and
// free of forbidden path, separator, NUL, or whitespace characters.
func (id SessionID) Valid() bool {
	if !validIDPart(id.Source) || !validIDPart(id.Native) {
		return false
	}
	if strings.ContainsRune(id.Source, ':') {
		return false
	}
	return true
}

// ParseSessionID parses a "source:native" identifier and validates both parts.
func ParseSessionID(s string) (SessionID, error) {
	source, native, ok := strings.Cut(s, ":")
	if !ok {
		return SessionID{}, fmt.Errorf("parse session id %q: missing colon separator", s)
	}
	id := SessionID{Source: source, Native: native}
	if !id.Valid() {
		return SessionID{}, fmt.Errorf("parse session id %q: invalid source or native id", s)
	}
	return id, nil
}

func validIDPart(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if r == '/' || r == '\\' || r == 0 || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
