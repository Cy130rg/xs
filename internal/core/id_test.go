package core

import "testing"

func TestSessionIDStringAndParse(t *testing.T) {
	tests := []struct {
		name      string
		id        SessionID
		wantStr   string
		wantValid bool
		wantZero  bool
		skipParse bool
	}{
		{
			name:      "standard",
			id:        SessionID{Source: "claude", Native: "sess-123"},
			wantStr:   "claude:sess-123",
			wantValid: true,
		},
		{
			name:      "native with colon",
			id:        SessionID{Source: "worker", Native: "job:42"},
			wantStr:   "worker:job:42",
			wantValid: true,
		},
		{
			name:     "zero",
			id:       SessionID{},
			wantStr:  "",
			wantZero: true,
		},
		{
			name:    "missing source",
			id:      SessionID{Native: "abc"},
			wantStr: ":abc",
		},
		{
			name:    "missing native",
			id:      SessionID{Source: "claude"},
			wantStr: "claude:",
		},
		{
			name:      "colon in source",
			id:        SessionID{Source: "a:b", Native: "c"},
			wantStr:   "a:b:c",
			skipParse: true, // "a:b:c" legitimately parses as source "a", native "b:c".
		},
		{
			name:    "slash in native",
			id:      SessionID{Source: "worker", Native: "../escape"},
			wantStr: "worker:../escape",
		},
		{
			name:    "backslash in native",
			id:      SessionID{Source: "worker", Native: `a\b`},
			wantStr: `worker:a\b`,
		},
		{
			name:    "whitespace in source",
			id:      SessionID{Source: "cl aude", Native: "abc"},
			wantStr: "cl aude:abc",
		},
		{
			name:    "whitespace in native",
			id:      SessionID{Source: "claude", Native: "abc def"},
			wantStr: "claude:abc def",
		},
		{
			name:    "dot native",
			id:      SessionID{Source: "worker", Native: "."},
			wantStr: "worker:.",
		},
		{
			name:    "dotdot native",
			id:      SessionID{Source: "worker", Native: ".."},
			wantStr: "worker:..",
		},
		{
			name:    "dot source",
			id:      SessionID{Source: ".", Native: "s1"},
			wantStr: ".:s1",
		},
		{
			name:    "dotdot source",
			id:      SessionID{Source: "..", Native: "s1"},
			wantStr: "..:s1",
		},
		{
			name:    "slash in source",
			id:      SessionID{Source: "../escape", Native: "s1"},
			wantStr: "../escape:s1",
		},
		{
			name:    "backslash in source",
			id:      SessionID{Source: `a\b`, Native: "s1"},
			wantStr: `a\b:s1`,
		},
		{
			name:    "nul in native",
			id:      SessionID{Source: "worker", Native: "a\x00b"},
			wantStr: "worker:a\x00b",
		},
		{
			name:    "nul in source",
			id:      SessionID{Source: "a\x00b", Native: "s1"},
			wantStr: "a\x00b:s1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.id.String(); got != tc.wantStr {
				t.Errorf("String() = %q, want %q", got, tc.wantStr)
			}
			if got := tc.id.Valid(); got != tc.wantValid {
				t.Errorf("Valid() = %v, want %v", got, tc.wantValid)
			}
			if got := tc.id.IsZero(); got != tc.wantZero {
				t.Errorf("IsZero() = %v, want %v", got, tc.wantZero)
			}
			if tc.skipParse {
				return
			}

			parsed, err := ParseSessionID(tc.wantStr)
			if tc.wantValid {
				if err != nil {
					t.Fatalf("ParseSessionID(%q) unexpected error: %v", tc.wantStr, err)
				}
				if parsed != tc.id {
					t.Errorf("ParseSessionID(%q) = %+v, want %+v", tc.wantStr, parsed, tc.id)
				}
			} else if err == nil {
				t.Errorf("ParseSessionID(%q) expected error, got %+v", tc.wantStr, parsed)
			}
		})
	}
}

func TestRoleAndKindValid(t *testing.T) {
	if RoleSystem != "system" {
		t.Errorf("RoleSystem = %q, want %q", RoleSystem, "system")
	}
	if RoleLegacyHarness != "harness" {
		t.Errorf("RoleLegacyHarness = %q, want %q", RoleLegacyHarness, "harness")
	}
	for _, r := range []Role{RoleUser, RoleAssistant, RoleToolCall, RoleToolResult, RoleSystem} {
		if !r.Valid() {
			t.Errorf("Role(%q).Valid() = false, want true", r)
		}
	}
	if RoleLegacyHarness.Valid() {
		t.Errorf("RoleLegacyHarness.Valid() = true, want false")
	}
	if Role("unknown").Valid() {
		t.Errorf("Role(unknown).Valid() = true, want false")
	}
	for _, k := range []Kind{KindConversation, KindJob, KindSubagent} {
		if !k.Valid() {
			t.Errorf("Kind(%q).Valid() = false, want true", k)
		}
	}
	if Kind("unknown").Valid() {
		t.Errorf("Kind(unknown).Valid() = true, want false")
	}
}

func TestParseRole(t *testing.T) {
	cases := []struct {
		in        string
		want      Role
		wantValid bool
	}{
		{in: "user", want: RoleUser, wantValid: true},
		{in: "assistant", want: RoleAssistant, wantValid: true},
		{in: "tool_call", want: RoleToolCall, wantValid: true},
		{in: "tool_result", want: RoleToolResult, wantValid: true},
		{in: "system", want: RoleSystem, wantValid: true},
		{in: "harness", want: RoleSystem, wantValid: true},
		{in: "unknown", want: Role("unknown"), wantValid: false},
		{in: "", want: Role(""), wantValid: false},
		{in: "Harness", want: Role("Harness"), wantValid: false},
		{in: "System", want: Role("System"), wantValid: false},
	}
	for _, tc := range cases {
		got := ParseRole(tc.in)
		if got != tc.want {
			t.Errorf("ParseRole(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got.Valid() != tc.wantValid {
			t.Errorf("ParseRole(%q).Valid() = %v, want %v", tc.in, got.Valid(), tc.wantValid)
		}
	}
}
