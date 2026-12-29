package worker

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"xs/internal/core"
	"xs/internal/source"
)

const (
	canaryWord = "quuxflorb"
	canaryNum  = "847291"
)

func checkMatchesParse(t *testing.T, tc struct {
	name          string
	rel           string
	content       string
	size          int64
	wantLeaveOut  bool
	wantReasons   []string
	wantNoSearch  bool
	wantSkipCount int
	wantTurns     int
}) {
	t.Helper()
	ctx := context.Background()
	drop := t.TempDir()
	full := filepath.Join(drop, tc.rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte(tc.content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if tc.size > 0 {
		if err := os.Truncate(full, tc.size); err != nil {
			t.Fatalf("truncate: %v", err)
		}
	}

	res, err := CheckFile(ctx, full)
	if err != nil {
		t.Fatalf("CheckFile(%q) unexpected error: %v", tc.rel, err)
	}

	var gotLines []string
	hasLeaveOut := false
	hasNoSearch := false
	skipCount := 0
	for _, f := range res.Findings {
		line := f.String()
		gotLines = append(gotLines, line)
		if f.Effect == effectLeaveOut {
			hasLeaveOut = true
		}
		if f.Effect == effectNoSearch {
			hasNoSearch = true
		}
		if f.Effect == effectSkipLine {
			skipCount++
		}
		if strings.Contains(line, canaryWord) || strings.Contains(line, canaryNum) {
			t.Errorf("finding leaked canary value: %q", line)
		}
		if strings.ContainsRune(line, 0x1b) || strings.ContainsRune(line, '\r') || strings.ContainsRune(line, 0) {
			t.Errorf("finding contains raw control char: %q", line)
		}
	}
	joined := strings.Join(gotLines, "\n")

	if hasLeaveOut != tc.wantLeaveOut {
		t.Errorf("hasLeaveOut = %v, want %v; findings:\n%s", hasLeaveOut, tc.wantLeaveOut, joined)
	}
	if hasNoSearch != tc.wantNoSearch {
		t.Errorf("hasNoSearch = %v, want %v; findings:\n%s", hasNoSearch, tc.wantNoSearch, joined)
	}
	if skipCount != tc.wantSkipCount {
		t.Errorf("skipCount = %d, want %d; findings:\n%s", skipCount, tc.wantSkipCount, joined)
	}
	if res.Turns != tc.wantTurns {
		t.Errorf("res.Turns = %d, want %d; findings:\n%s", res.Turns, tc.wantTurns, joined)
	}
	for _, want := range tc.wantReasons {
		if !strings.Contains(joined, want) {
			t.Errorf("findings missing %q; got:\n%s", want, joined)
		}
	}

	src := New("workers", drop, true)
	it := source.Item{
		ID:    core.SessionID{Source: "workers", Native: "case"},
		Files: []source.File{{Rel: tc.rel}},
	}
	sessions, parseErr := src.Parse(ctx, it, func(ctx context.Context, f source.File) (io.ReadCloser, error) {
		return src.Open(ctx, it, f)
	})
	if hasLeaveOut != (parseErr != nil) {
		t.Errorf("mismatch: hasLeaveOut=%v but parseErr=%v\nfindings:\n%s", hasLeaveOut, parseErr, joined)
	}
	if parseErr != nil {
		if !strings.Contains(tc.rel, canaryWord) && !strings.Contains(tc.rel, canaryNum) {
			if strings.Contains(parseErr.Error(), canaryWord) || strings.Contains(parseErr.Error(), canaryNum) {
				t.Errorf("parseErr leaked canary value: %v", parseErr)
			}
		}
		return
	}
	if len(sessions) != 1 {
		t.Fatalf("len(sessions) = %d, want 1", len(sessions))
	}
	if skipCount != sessions[0].Skipped {
		t.Errorf("skipCount=%d != Parse().Skipped=%d\nfindings:\n%s", skipCount, sessions[0].Skipped, joined)
	}
	if res.Turns != len(sessions[0].Turns) {
		t.Errorf("res.Turns=%d != len(Parse().Turns)=%d\nfindings:\n%s", res.Turns, len(sessions[0].Turns), joined)
	}
}

func TestCheckMatchesParse(t *testing.T) {
	goodHdr := `{"type":"session","version":1,"engine":"example-engine","cwd":"/workspace/app","started":"2026-04-01T10:00:00Z"}`
	goodTurn := `{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"hello"}`
	goodEnd := `{"type":"end","time":"2026-04-01T10:00:02Z"}`
	docExample := readDocExample(t)

	longFolder := strings.Repeat("a", 201) + canaryWord + canaryNum
	longCwd := "/" + strings.Repeat("b", 4096) + canaryWord + canaryNum
	maxCwd := "/" + strings.Repeat("c", 4095)
	maxFolder := strings.Repeat("d", 200)
	maxParent := "claude:" + strings.Repeat("p", 300-len("claude:"))
	overParent := "claude:" + strings.Repeat("p", 301-len("claude:")) + canaryWord + canaryNum

	type testCase struct {
		name          string
		rel           string
		content       string
		size          int64
		wantLeaveOut  bool
		wantReasons   []string
		wantNoSearch  bool
		wantSkipCount int
		wantTurns     int
	}

	cases := []testCase{
		// Good files
		{
			name:      "doc_example",
			rel:       "good.jsonl",
			content:   docExample,
			wantTurns: 6,
		},
		{
			name:      "legacy_harness_role",
			rel:       "legacy.jsonl",
			content:   goodHdr + "\n" + `{"type":"turn","time":"2026-04-01T10:00:01Z","role":"harness","text":"old"}` + "\n",
			wantTurns: 1,
		},
		{
			name:      "valid_boundaries_and_explicit_empty_text",
			rel:       "bounds.jsonl",
			content:   `{"type":"session","version":1,"engine":"e","folder":"` + maxFolder + `","cwd":"` + maxCwd + `","attended":true,"parent":"` + maxParent + `"}` + "\n" + `{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":""}` + "\n\n" + goodEnd + "\n",
			wantTurns: 1,
		},

		// File-level checks
		{
			name:         "file_over_64mib",
			rel:          "huge.jsonl",
			content:      goodHdr + "\n" + goodTurn + "\n",
			size:         MaxFileSize + 1,
			wantLeaveOut: true,
			wantReasons:  []string{"file: file is over 64 MiB; xs leaves the whole session out."},
		},
		{
			name:         "file_wrong_extension",
			rel:          canaryWord + "-" + canaryNum + ".txt",
			content:      goodHdr + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`file: file name must end in ".jsonl"; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "file_refused_name_space",
			rel:          canaryWord + " " + canaryNum + ".jsonl",
			content:      goodHdr + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"file: file name is refused"},
			wantTurns:    1,
		},
		{
			name:         "file_refused_name_leading_dot",
			rel:          "." + canaryWord + canaryNum + ".jsonl",
			content:      goodHdr + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"file: file name is refused"},
			wantTurns:    1,
		},
		{
			name:         "file_refused_name_tilde",
			rel:          canaryWord + "~" + canaryNum + ".jsonl",
			content:      goodHdr + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"file: file name is refused"},
			wantTurns:    1,
		},
		{
			name:         "file_refused_name_over_200",
			rel:          strings.Repeat("x", 190) + canaryWord + canaryNum + ".jsonl",
			content:      goodHdr + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"file: file name is refused"},
			wantTurns:    1,
		},
		{
			name:         "file_refused_name_control_char",
			rel:          canaryWord + "\x1b[31m" + canaryNum + ".jsonl",
			content:      goodHdr + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"file: file name is refused"},
			wantTurns:    1,
		},
		{
			name:         "file_no_usable_turns_header_only",
			rel:          "empty-turns.jsonl",
			content:      goodHdr + "\n",
			wantNoSearch: true,
			wantReasons:  []string{"file: no turn that xs can use; a search never finds the session."},
		},
		{
			name:         "file_no_usable_turns_header_and_end",
			rel:          "end-only.jsonl",
			content:      goodHdr + "\n" + goodEnd + "\n",
			wantNoSearch: true,
			wantReasons:  []string{"file: no turn that xs can use; a search never finds the session."},
		},

		// First-line checks
		{
			name:         "line1_empty_file",
			rel:          "empty.jsonl",
			content:      "",
			wantLeaveOut: true,
			wantNoSearch: true,
			wantReasons: []string{
				"line 1: empty first line; xs leaves the whole session out.",
				"file: no turn that xs can use; a search never finds the session.",
			},
		},
		{
			name:         "line1_blank_line",
			rel:          "blank1.jsonl",
			content:      "   \n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"line 1: empty first line; xs leaves the whole session out."},
			wantTurns:    1,
		},
		{
			name:         "line1_not_object_array",
			rel:          "arr1.jsonl",
			content:      `["` + canaryWord + `",` + canaryNum + `]` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"line 1: must be a JSON object; xs leaves the whole session out."},
			wantTurns:    1,
		},
		{
			name:         "line1_not_object_number",
			rel:          "num1.jsonl",
			content:      canaryNum + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"line 1: must be a JSON object; xs leaves the whole session out."},
			wantTurns:    1,
		},
		{
			name:         "line1_invalid_json",
			rel:          "badjson1.jsonl",
			content:      `{"` + canaryWord + `":` + canaryNum + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{"line 1: not valid JSON; xs leaves the whole session out."},
			wantTurns:    1,
		},
		{
			name:         "line1_wrong_field_types_and_subsequent_errors",
			rel:          "badtypes1.jsonl",
			content:      `{"type":"session","version":"` + canaryWord + `","engine":` + canaryNum + `,"cwd":"` + canaryWord + `","attended":"` + canaryWord + `","started":` + canaryNum + `}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons: []string{
				`line 1: "version" has the wrong type; xs leaves the whole session out.`,
				`line 1: "engine" has the wrong type; xs leaves the whole session out.`,
				`line 1: "attended" has the wrong type; xs leaves the whole session out.`,
				`line 1: "started" has the wrong type; xs leaves the whole session out.`,
				`line 1: "cwd" must be an absolute path; xs leaves the whole session out.`,
			},
			wantTurns: 1,
		},
		{
			name:         "line1_wrong_type",
			rel:          "type1.jsonl",
			content:      `{"type":"` + canaryWord + canaryNum + `","version":1,"engine":"e","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "type" must be "session"; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_missing_version",
			rel:          "nover1.jsonl",
			content:      `{"type":"session","engine":"e","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: missing "version" (must be 1); xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_wrong_version",
			rel:          "badver1.jsonl",
			content:      `{"type":"session","version":` + canaryNum + `,"engine":"e","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "version" must be 1; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_missing_engine",
			rel:          "noeng1.jsonl",
			content:      `{"type":"session","version":1,"cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: missing "engine"; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_invalid_engine",
			rel:          "badeng1.jsonl",
			content:      `{"type":"session","version":1,"engine":"` + canaryWord + ` ` + canaryNum + `","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "engine" may contain only`},
			wantTurns:    1,
		},
		{
			name:         "line1_missing_cwd",
			rel:          "nocwd1.jsonl",
			content:      `{"type":"session","version":1,"engine":"e"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: missing "cwd"; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_relative_cwd",
			rel:          "relcwd1.jsonl",
			content:      `{"type":"session","version":1,"engine":"e","cwd":"` + canaryWord + `/` + canaryNum + `"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "cwd" must be an absolute path; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_nul_cwd",
			rel:          "nulcwd1.jsonl",
			content:      `{"type":"session","version":1,"engine":"e","cwd":"/w/` + canaryWord + `\u0000` + canaryNum + `"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "cwd" contains a NUL character; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_long_cwd",
			rel:          "longcwd1.jsonl",
			content:      `{"type":"session","version":1,"engine":"e","cwd":"` + longCwd + `"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "cwd" exceeds 4096 characters; xs leaves the whole session out.`},
			wantTurns:    1,
		},
		{
			name:         "line1_invalid_folder",
			rel:          "badfolder1.jsonl",
			content:      `{"type":"session","version":1,"engine":"e","folder":"` + canaryWord + ` ` + canaryNum + `","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "folder" may contain only`},
			wantTurns:    1,
		},
		{
			name:         "line1_invalid_project",
			rel:          "badproject1.jsonl",
			content:      `{"type":"session","version":1,"engine":"e","project":"` + canaryWord + ` ` + canaryNum + `","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons:  []string{`line 1: "project" may contain only`},
			wantTurns:    1,
		},
		{
			name:         "line1_multiple_reasons_all_reported",
			rel:          "multi1.jsonl",
			content:      `{"type":"` + canaryWord + `","version":` + canaryNum + `,"engine":"bad eng","cwd":"rel\u0000` + strings.Repeat("z", 4096) + `","folder":"bad folder ` + strings.Repeat("f", 200) + `","started":"` + canaryWord + `","parent":` + canaryNum + `}` + "\n" + goodTurn + "\n",
			wantLeaveOut: true,
			wantReasons: []string{
				`line 1: "type" must be "session"; xs leaves the whole session out.`,
				`line 1: "version" must be 1; xs leaves the whole session out.`,
				`line 1: "engine" may contain only`,
				`line 1: "cwd" must be an absolute path; xs leaves the whole session out.`,
				`line 1: "cwd" contains a NUL character; xs leaves the whole session out.`,
				`line 1: "cwd" exceeds 4096 characters; xs leaves the whole session out.`,
				`line 1: "folder" may contain only`,
				`line 1: "folder" is over 200 characters; xs cuts it after 200 characters.`,
				`line 1: "started" is not an RFC 3339 time; xs ignores it.`,
				`line 1: "parent" is not a valid session ID of at most 300 characters; xs ignores it.`,
			},
			wantTurns: 1,
		},
		{
			name:        "line1_folder_truncated_only",
			rel:         "truncfolder.jsonl",
			content:     `{"type":"session","version":1,"engine":"e","folder":"` + longFolder + `","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantReasons: []string{`line 1: "folder" is over 200 characters; xs cuts it after 200 characters.`},
			wantTurns:   1,
		},
		{
			name:        "line1_project_truncated_only",
			rel:         "truncproj.jsonl",
			content:     `{"type":"session","version":1,"engine":"e","project":"` + longFolder + `","cwd":"/w"}` + "\n" + goodTurn + "\n",
			wantReasons: []string{`line 1: "project" is over 200 characters; xs cuts it after 200 characters.`},
			wantTurns:   1,
		},
		{
			name:        "line1_bad_started",
			rel:         "badstarted.jsonl",
			content:     `{"type":"session","version":1,"engine":"e","cwd":"/w","started":"` + canaryWord + `-` + canaryNum + `"}` + "\n" + goodTurn + "\n",
			wantReasons: []string{`line 1: "started" is not an RFC 3339 time; xs ignores it.`},
			wantTurns:   1,
		},
		{
			name:        "line1_parent_ignored_no_colon",
			rel:         "parent-nocolon.jsonl",
			content:     `{"type":"session","version":1,"engine":"e","cwd":"/w","parent":"` + canaryWord + canaryNum + `"}` + "\n" + goodTurn + "\n",
			wantReasons: []string{`line 1: "parent" is not a valid session ID of at most 300 characters; xs ignores it.`},
			wantTurns:   1,
		},
		{
			name:        "line1_parent_ignored_too_long",
			rel:         "parent-long.jsonl",
			content:     `{"type":"session","version":1,"engine":"e","cwd":"/w","parent":"` + overParent + `"}` + "\n" + goodTurn + "\n",
			wantReasons: []string{`line 1: "parent" is not a valid session ID of at most 300 characters; xs ignores it.`},
			wantTurns:   1,
		},
		{
			name:        "line1_parent_ignored_wrong_type",
			rel:         "parent-num.jsonl",
			content:     `{"type":"session","version":1,"engine":"e","cwd":"/w","parent":` + canaryNum + `}` + "\n" + goodTurn + "\n",
			wantReasons: []string{`line 1: "parent" is not a valid session ID of at most 300 characters; xs ignores it.`},
			wantTurns:   1,
		},
		{
			name:        "line1_parent_ignored_object",
			rel:         "parent-obj.jsonl",
			content:     `{"type":"session","version":1,"engine":"e","cwd":"/w","parent":{"id":"` + canaryWord + `:` + canaryNum + `"}}` + "\n" + goodTurn + "\n",
			wantReasons: []string{`line 1: "parent" is not a valid session ID of at most 300 characters; xs ignores it.`},
			wantTurns:   1,
		},

		// Body line checks
		{
			name:          "body_invalid_json",
			rel:           "body-badjson.jsonl",
			content:       goodHdr + "\n" + `{"text":"` + canaryWord + `",` + canaryNum + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{"line 2: not valid JSON; xs skips the line."},
		},
		{
			name:          "body_not_object",
			rel:           "body-notobj.jsonl",
			content:       goodHdr + "\n" + `["` + canaryWord + `",` + canaryNum + `]` + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{"line 2: must be a JSON object; xs skips the line."},
		},
		{
			name:          "body_wrong_type_role",
			rel:           "body-badrole-type.jsonl",
			content:       goodHdr + "\n" + `{"type":"turn","role":` + canaryNum + `,"text":"` + canaryWord + `"}` + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{`line 2: "role" has the wrong type; xs skips the line.`},
		},
		{
			name:          "body_wrong_type_text",
			rel:           "body-badtext-type.jsonl",
			content:       goodHdr + "\n" + `{"type":"turn","role":"user","text":` + canaryNum + `}` + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{`line 2: "text" has the wrong type; xs skips the line.`},
		},
		{
			name:          "body_wrong_type_is_error",
			rel:           "body-baderr-type.jsonl",
			content:       goodHdr + "\n" + `{"type":"turn","role":"tool_result","text":"ok","is_error":"` + canaryWord + `"}` + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{`line 2: "is_error" has the wrong type; xs skips the line.`},
		},
		{
			name:          "body_wrong_type_time",
			rel:           "body-badtime-type.jsonl",
			content:       goodHdr + "\n" + `{"type":"turn","role":"user","time":` + canaryNum + `,"text":"ok"}` + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{`line 2: "time" has the wrong type; xs skips the line.`},
		},
		{
			name:          "body_unknown_type",
			rel:           "body-type.jsonl",
			content:       goodHdr + "\n" + `{"type":"` + canaryWord + canaryNum + `","text":"x"}` + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{`line 2: "type" must be "turn" or "end"; xs skips the line.`},
		},
		{
			name:          "body_unknown_role",
			rel:           "body-role.jsonl",
			content:       goodHdr + "\n" + `{"type":"turn","role":"` + canaryWord + canaryNum + `","text":"x"}` + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{`line 2: "role" must be user, assistant, tool_call, tool_result or system; xs skips the line.`},
		},
		{
			name:          "body_second_session_line",
			rel:           "body-session2.jsonl",
			content:       goodHdr + "\n" + goodHdr + "\n" + goodTurn + "\n",
			wantSkipCount: 1,
			wantTurns:     1,
			wantReasons:   []string{`line 2: extra "session" line; xs skips the line.`},
		},
		{
			name:      "body_turn_missing_time_and_text_with_content",
			rel:       "body-missing-time-text.jsonl",
			content:   goodHdr + "\n" + `{"type":"turn","role":"user","content":"` + canaryWord + ` ` + canaryNum + `"}` + "\n",
			wantTurns: 1,
			wantReasons: []string{
				`line 2: missing "time"; xs leaves the time empty.`,
				`line 2: missing "text"; xs indexes an empty turn.`,
			},
		},
		{
			name:        "body_turn_bad_time",
			rel:         "body-bad-time.jsonl",
			content:     goodHdr + "\n" + `{"type":"turn","time":"` + canaryWord + `-` + canaryNum + `","role":"user","text":"ok"}` + "\n",
			wantTurns:   1,
			wantReasons: []string{`line 2: "time" is not an RFC 3339 time; xs ignores it.`},
		},
		{
			name:        "body_end_missing_time",
			rel:         "body-end-notime.jsonl",
			content:     goodHdr + "\n" + goodTurn + "\n" + `{"type":"end"}` + "\n",
			wantTurns:   1,
			wantReasons: []string{`line 3: missing "time"; xs leaves the time empty.`},
		},
		{
			name:        "body_end_bad_time",
			rel:         "body-end-badtime.jsonl",
			content:     goodHdr + "\n" + goodTurn + "\n" + `{"type":"end","time":"` + canaryWord + `-` + canaryNum + `"}` + "\n",
			wantTurns:   1,
			wantReasons: []string{`line 3: "time" is not an RFC 3339 time; xs ignores it.`},
		},
		{
			name:          "body_mixed_blank_skips_and_turns",
			rel:           "body-mixed.jsonl",
			content:       goodHdr + "\n\n" + `{"type":"turn","role":"alien"}` + "\n" + goodTurn + "\n" + `{broken` + "\n" + goodHdr + "\n" + `{"type":"turn","time":"2026-04-01T10:00:02Z","role":"harness","text":"ok"}` + "\n" + goodEnd + "\n",
			wantSkipCount: 3,
			wantTurns:     2,
			wantReasons: []string{
				`line 3: "role" must be user, assistant, tool_call, tool_result or system; xs skips the line.`,
				`line 5: not valid JSON; xs skips the line.`,
				`line 6: extra "session" line; xs skips the line.`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.content != "" && !strings.HasSuffix(tc.content, "\n") {
				t.Fatalf("table case %q must end with a line break", tc.name)
			}
			checkMatchesParse(t, tc)
		})
	}
}

func TestCheckFileErrors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	good := filepath.Join(dir, "good.jsonl")
	writeFile(t, good, `{"type":"session","version":1,"engine":"e","cwd":"/w"}`+"\n")

	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "pipe.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctrl := filepath.Join(dir, "bad\x1b[31m\r\u202e.jsonl")

	cases := []struct {
		name string
		path string
		want string
	}{
		{"missing", filepath.Join(dir, "absent.jsonl"), "cannot open"},
		{"symlink", link, "symlink"},
		{"dir", sub, "not a regular file"},
		{"dir_trailing_slash", sub + "/", "not a regular file"},
		{"fifo", fifo, "not a regular file"},
		{"empty_path", "", "invalid path"},
		{"control_chars_sanitized", ctrl, "cannot open"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CheckFile(ctx, tc.path)
			if err == nil {
				t.Fatalf("CheckFile(%q) succeeded, want error", tc.path)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("CheckFile(%q) err = %q, want %q", tc.path, err.Error(), tc.want)
			}
			if strings.ContainsRune(err.Error(), 0x1b) || strings.ContainsRune(err.Error(), '\r') || strings.ContainsRune(err.Error(), '\u202e') {
				t.Errorf("CheckFile(%q) leaked raw control char: %q", tc.path, err.Error())
			}
		})
	}
}

func TestCheckTrailingNoNewline(t *testing.T) {
	ctx := context.Background()
	goodHdr := `{"type":"session","version":1,"engine":"e","cwd":"/w"}`
	goodTurn := `{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"ok"}`

	t.Run("trailing_turn_without_newline", func(t *testing.T) {
		res, err := Check(ctx, "j.jsonl", strings.NewReader(goodHdr+"\n"+goodTurn))
		if err != nil {
			t.Fatal(err)
		}
		if res.Lines != 2 || res.Turns != 0 {
			t.Errorf("got Lines=%d Turns=%d, want 2 and 0", res.Lines, res.Turns)
		}
		want := []string{
			"line 2: no trailing line break; xs collect waits for it.",
			"file: no turn that xs can use; a search never finds the session.",
		}
		var got []string
		for _, f := range res.Findings {
			got = append(got, f.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("findings =\n%v\nwant\n%v", got, want)
		}
	})

	t.Run("trailing_broken_line_reports_only_missing_break", func(t *testing.T) {
		content := goodHdr + "\n" + goodTurn + "\n" + `{broken "` + canaryWord + `" ` + canaryNum
		res, err := Check(ctx, "j.jsonl", strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		if res.Lines != 3 || res.Turns != 1 {
			t.Errorf("got Lines=%d Turns=%d, want 3 and 1", res.Lines, res.Turns)
		}
		if len(res.Findings) != 1 || res.Findings[0].String() != "line 3: no trailing line break; xs collect waits for it." {
			t.Errorf("findings = %+v, want only line 3 missing line break", res.Findings)
		}
	})

	t.Run("header_only_without_newline", func(t *testing.T) {
		res, err := Check(ctx, "j.jsonl", strings.NewReader(goodHdr))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"line 1: no trailing line break; xs collect waits for it.",
			"file: no turn that xs can use; a search never finds the session.",
		}
		var got []string
		for _, f := range res.Findings {
			got = append(got, f.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("findings =\n%v\nwant\n%v", got, want)
		}
	})

	t.Run("bad_header_without_newline_reports_both", func(t *testing.T) {
		res, err := Check(ctx, "j.jsonl", strings.NewReader(`{"type":"session","version":2,"engine":"e","cwd":"rel"}`))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range res.Findings {
			got = append(got, f.String())
		}
		joined := strings.Join(got, "\n")
		for _, want := range []string{
			`line 1: "version" must be 1`,
			`line 1: "cwd" must be an absolute path`,
			`line 1: no trailing line break; xs collect waits for it.`,
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("findings missing %q:\n%s", want, joined)
			}
		}
	})
}

type repeatReader struct {
	prefix []byte
	fill   byte
	left   int64
	read   int64
}

func (r *repeatReader) Read(p []byte) (int, error) {
	if len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		r.left -= int64(n)
		r.read += int64(n)
		return n, nil
	}
	if r.left <= 0 {
		return 0, errors.New("unexpected read past end")
	}
	n := len(p)
	if int64(n) > r.left {
		n = int(r.left)
	}
	for i := 0; i < n; i++ {
		p[i] = r.fill
	}
	r.left -= int64(n)
	r.read += int64(n)
	return n, nil
}

func TestCheckGrownPastLimit(t *testing.T) {
	prefix := []byte(`{"type":"session","version":1,"engine":"e","cwd":"/w"}` + "\n")
	rr := &repeatReader{prefix: prefix, fill: 'a', left: MaxFileSize + 1024}
	res, err := Check(context.Background(), "grown.jsonl", rr)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if len(res.Findings) != 1 || res.Findings[0].String() != "file: file is over 64 MiB; xs leaves the whole session out." {
		t.Errorf("findings = %+v, want over 64 MiB", res.Findings)
	}
	if rr.read != MaxFileSize+1 {
		t.Errorf("read %d bytes, want exactly %d", rr.read, MaxFileSize+1)
	}
}
