package claude

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"xs/internal/core"
	"xs/internal/source"
	"xs/internal/testkit"
)

func memOpener(files map[string]string) source.Opener {
	return func(_ context.Context, f source.File) (io.ReadCloser, error) {
		data, ok := files[f.Rel]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(data)), nil
	}
}

func srcOpener(src *Source, it source.Item) source.Opener {
	return func(ctx context.Context, f source.File) (io.ReadCloser, error) {
		return src.Open(ctx, it, f)
	}
}

func itemFromFiles(srcName, native string, files map[string]string) source.Item {
	it := source.Item{ID: core.SessionID{Source: srcName, Native: native}}
	for rel, content := range files {
		it.Files = append(it.Files, source.File{Rel: rel, Size: int64(len(content))})
	}
	sort.Slice(it.Files, func(i, j int) bool { return it.Files[i].Rel < it.Files[j].Rel })
	return it
}

func TestTranscripts(t *testing.T) {
	root := testkit.Transcripts(t)
	src := New("claude", root, false)
	if src.Name() != "claude" {
		t.Fatalf("Name() = %q, want claude", src.Name())
	}
	ctx := context.Background()

	items, err := src.List(ctx)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("List() got %d items, want 2: %+v", len(items), items)
	}

	var alpha source.Item
	for _, it := range items {
		if it.ID.Native == "sess-alpha-1" {
			alpha = it
		}
	}
	if alpha.ID.Native == "" {
		t.Fatalf("sess-alpha-1 not found in %+v", items)
	}

	sessions, err := src.Parse(ctx, alpha, srcOpener(src, alpha))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("Parse() got %d sessions, want 2", len(sessions))
	}

	main := sessions[0]
	if main.ID.String() != "claude:sess-alpha-1" || main.Engine != "claude" || main.Kind != core.KindConversation || !main.Finished || main.Room != "" || main.Unplaced || main.Skipped != 0 {
		t.Fatalf("unexpected main session: %+v", main)
	}
	wantRoles := []struct {
		seq  int
		role core.Role
		tool string
	}{
		{0, core.RoleUser, ""},
		{100, core.RoleToolCall, "shell"},
		{200, core.RoleToolResult, "shell"},
		{300, core.RoleAssistant, ""},
	}
	if len(main.Turns) != len(wantRoles) {
		t.Fatalf("main turns = %d, want %d: %+v", len(main.Turns), len(wantRoles), main.Turns)
	}
	for i, w := range wantRoles {
		got := main.Turns[i]
		if got.Seq != w.seq || got.Role != w.role || got.Tool != w.tool || got.IsError {
			t.Errorf("main.Turns[%d] = %+v, want seq=%d role=%s tool=%q is_error=false", i, got, w.seq, w.role, w.tool)
		}
	}

	sub := sessions[1]
	if sub.ID.String() != "claude:sess-alpha-1.agent-sub1" || sub.Parent != "claude:sess-alpha-1" || sub.Kind != core.KindSubagent || !sub.Finished || sub.Unplaced || sub.Skipped != 0 {
		t.Fatalf("unexpected subagent session: %+v", sub)
	}
	if len(sub.Turns) != 2 || sub.Turns[0].Seq != 0 || sub.Turns[1].Seq != 100 {
		t.Fatalf("unexpected subagent turns: %+v", sub.Turns)
	}

	cwds, placement, err := src.Cwds(ctx, alpha, srcOpener(src, alpha))
	if err != nil {
		t.Fatalf("Cwds() error = %v", err)
	}
	if placement != source.Placed || !reflect.DeepEqual(cwds, []string{"/workspace/alpha"}) {
		t.Fatalf("Cwds() = (%v, %v), want ([/workspace/alpha], placed)", cwds, placement)
	}
}

func TestRolesAndHarness(t *testing.T) {
	cases := []struct {
		name     string
		line     string
		want     []core.Role
		wantText string
		wantErr  bool
		wantSkip int
	}{
		{
			name: "user_text",
			line: `{"type":"user","cwd":"/w","message":{"content":"hello world"}}`,
			want: []core.Role{core.RoleUser},
		},
		{
			name: "assistant_text_thinking_image",
			line: `{"type":"assistant","cwd":"/w","message":{"content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"hi"},{"type":"image","source":{}},{"type":"text","text":"   "}]}}`,
			want: []core.Role{core.RoleAssistant},
		},
		{
			name: "tool_use_and_server_tool_use",
			line: `{"type":"assistant","cwd":"/w","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"ls"}},{"type":"server_tool_use","id":"u2","name":"WebSearch","input":{"query":"go"}}]}}`,
			want: []core.Role{core.RoleToolCall, core.RoleToolCall},
		},
		{
			name:    "tool_result_blocks_error",
			line:    `{"type":"user","cwd":"/w","message":{"content":[{"type":"tool_result","tool_use_id":"u1","is_error":true,"content":[{"type":"text","text":"boom"},{"type":"image"}]}]}}`,
			want:    []core.Role{core.RoleToolResult},
			wantErr: true,
		},
		{
			name:     "tool_result_tool_reference",
			line:     `{"type":"user","cwd":"/w","message":{"content":[{"type":"tool_result","tool_use_id":"u1","content":[{"type":"tool_reference","tool_name":"WebFetch"},{"type":"tool_reference","tool_name":"Read"}]}]}}`,
			want:     []core.Role{core.RoleToolResult},
			wantText: "[tool WebFetch]\n[tool Read]",
		},
		{
			name: "is_meta_ignored",
			line: `{"type":"user","cwd":"/w","isMeta":true,"message":{"content":"meta text"}}`,
			want: nil,
		},
		{
			name: "is_compact_summary_ignored",
			line: `{"type":"user","cwd":"/w","isCompactSummary":true,"message":{"content":"summary"}}`,
			want: nil,
		},
		{
			name: "attachment_queued_command",
			line: `{"type":"attachment","cwd":"/w","attachment":{"type":"queued_command","prompt":"run next"}}`,
			want: []core.Role{core.RoleUser},
		},
		{
			name:     "attachment_queued_command_harness",
			line:     `{"type":"attachment","cwd":"/w","attachment":{"type":"queued_command","prompt":"<task-notification>done</task-notification>"}}`,
			want:     []core.Role{core.RoleSystem},
			wantText: "<task-notification>done</task-notification>",
		},
		{
			name: "attachment_other_no_skip",
			line: `{"type":"attachment","cwd":"/w","attachment":{"type":"other_note","prompt":"ignored"}}`,
			want: nil,
		},
		{
			name: "harness_task_notification",
			line: `{"type":"user","cwd":"/w","message":{"content":"<task-notification>done</task-notification>"}}`,
			want: []core.Role{core.RoleSystem},
		},
		{
			name: "harness_system_reminder",
			line: `{"type":"user","cwd":"/w","message":{"content":"<system-reminder>note</system-reminder>"}}`,
			want: []core.Role{core.RoleSystem},
		},
		{
			name: "harness_local_command_all",
			line: `{"type":"user","cwd":"/w","message":{"content":"<local-command-caveat>c</local-command-caveat>\n<local-command-stdout>o</local-command-stdout>\n<local-command-stderr>e</local-command-stderr>"}}`,
			want: []core.Role{core.RoleSystem},
		},
		{
			name: "harness_bash_stdout_stderr",
			line: `{"type":"user","cwd":"/w","message":{"content":"<bash-stdout>ok</bash-stdout><bash-stderr>warn</bash-stderr>"}}`,
			want: []core.Role{core.RoleSystem},
		},
		{
			name: "harness_interrupted",
			line: `{"type":"user","cwd":"/w","message":{"content":"[Request interrupted by user for tool use]"}}`,
			want: []core.Role{core.RoleSystem},
		},
		{
			name: "harness_unclosed_stays_user",
			line: `{"type":"user","cwd":"/w","message":{"content":"<system-reminder>open only"}}`,
			want: []core.Role{core.RoleUser},
		},
		{
			name: "mixed_harness_and_user_stays_user",
			line: `{"type":"user","cwd":"/w","message":{"content":"<system-reminder>note</system-reminder> actual question"}}`,
			want: []core.Role{core.RoleUser},
		},
	}

	src := New("claude", "", false)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"p/s1.jsonl": tc.line + "\n"}
			sessions, err := src.Parse(context.Background(), itemFromFiles("claude", "s1", files), memOpener(files))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if len(sessions) != 1 {
				t.Fatalf("got %d sessions, want 1", len(sessions))
			}
			sess := sessions[0]
			if sess.Skipped != tc.wantSkip {
				t.Errorf("Skipped = %d, want %d", sess.Skipped, tc.wantSkip)
			}
			var gotRoles []core.Role
			for _, tr := range sess.Turns {
				gotRoles = append(gotRoles, tr.Role)
				if tc.wantText != "" && tr.Text != tc.wantText {
					t.Errorf("turn text = %q, want %q", tr.Text, tc.wantText)
				}
				if tc.name == "tool_result_blocks_error" {
					if !tr.IsError || tr.Text != "boom\n[image]" {
						t.Errorf("tool_result turn = %+v, want error and 'boom\\n[image]'", tr)
					}
				}
			}
			if !reflect.DeepEqual(gotRoles, tc.want) {
				t.Errorf("roles = %v, want %v", gotRoles, tc.want)
			}
		})
	}
}

func TestToolCallFormattingAndTruncation(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"Bash", `{"command":"go test ./..."}`, "go test ./..."},
		{"Edit", `{"file_path":"a.go","new_string":"return nil"}`, "a.go\nreturn nil"},
		{"Write", `{"file_path":"b.go","content":"package b"}`, "b.go\npackage b"},
		{"Read", `{"file_path":"c.go"}`, "c.go"},
		{"Grep", `{"pattern":"Err","path":"internal"}`, "Err\ninternal"},
		{"Glob", `{"pattern":"*.go","path":"cmd"}`, "*.go\ncmd"},
		{"WebSearch", `{"query":"golang fts5"}`, "golang fts5"},
		{"web_search", `{"query":"go docs"}`, "go docs"},
		{"WebFetch", `{"url":"https://example.invalid/doc"}`, "https://example.invalid/doc"},
		{"web_fetch", `{"url":"https://example.invalid/page"}`, "https://example.invalid/page"},
		{"Agent", `{"description":"check logs","prompt":"find errors"}`, "check logs\nfind errors"},
		{"Task", `{"description":"audit","prompt":"review diff"}`, "audit\nreview diff"},
		{"CustomTool", `{ "alpha": 1, "beta": "two" }`, `{"alpha":1,"beta":"two"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatToolCall(tc.name, []byte(tc.input))
			if got != tc.want {
				t.Errorf("formatToolCall(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
	t.Run("WebFetch_with_prompt", func(t *testing.T) {
		if got, want := formatToolCall("WebFetch", []byte(`{"url":"https://example.invalid/doc","prompt":"summarize the API"}`)), "https://example.invalid/doc\nsummarize the API"; got != want {
			t.Errorf("formatToolCall(WebFetch) = %q, want %q", got, want)
		}
		if got, want := formatToolCall("web_fetch", []byte(`{"url":"https://example.invalid/page","prompt":"extract links"}`)), "https://example.invalid/page\nextract links"; got != want {
			t.Errorf("formatToolCall(web_fetch) = %q, want %q", got, want)
		}
	})

	// Verify rune-boundary truncation for tool calls (4000) and tool results (2000).
	longCall := strings.Repeat("é", 4100)
	longRes := strings.Repeat("日", 2100)
	files := map[string]string{
		"p/s1.jsonl": "" +
			`{"type":"assistant","cwd":"/w","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"` + longCall + `"}}]}}` + "\n" +
			`{"type":"user","cwd":"/w","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"` + longRes + `"}]}}` + "\n",
	}
	sessions, err := New("claude", "", false).Parse(context.Background(), itemFromFiles("claude", "s1", files), memOpener(files))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	turns := sessions[0].Turns
	if len(turns) != 2 {
		t.Fatalf("turns = %d, want 2", len(turns))
	}
	if !utf8.ValidString(turns[0].Text) || utf8.RuneCountInString(turns[0].Text) != maxToolCallRunes {
		t.Errorf("tool_call text valid=%v runes=%d, want true/%d", utf8.ValidString(turns[0].Text), utf8.RuneCountInString(turns[0].Text), maxToolCallRunes)
	}
	if !utf8.ValidString(turns[1].Text) || utf8.RuneCountInString(turns[1].Text) != maxToolResultRunes {
		t.Errorf("tool_result text valid=%v runes=%d, want true/%d", utf8.ValidString(turns[1].Text), utf8.RuneCountInString(turns[1].Text), maxToolResultRunes)
	}
}

func TestUnknownAndBrokenLinesPreserveSeq(t *testing.T) {
	knownNoTurn := strings.Join([]string{
		`{"type":"system","cwd":"/w"}`,
		`{"type":"summary","summary":"s"}`,
		`{"type":"last-prompt","prompt":"p"}`,
		`{"type":"queue-operation"}`,
		`{"type":"file-history-snapshot"}`,
		`{"type":"progress"}`,
		`{"type":"api-request","message":{"x":1}}`,
		`{"type":"api-request-blob","message":{"x":1}}`,
		`{"type":"attachment","cwd":"/w","attachment":{"type":"misc"}}`,
	}, "\n")

	base := strings.Join([]string{
		knownNoTurn,
		`{"type":"user","cwd":"/w","message":{"content":"first"}}`,
		`{"type":"system","cwd":"/w"}`,
		`{"type":"assistant","cwd":"/w","message":{"content":"second"}}`,
	}, "\n") + "\n"

	withUnknown := strings.Join([]string{
		knownNoTurn,
		`{"type":"user","cwd":"/w","message":{"content":"first"}}`,
		`{"type":"future-record","cwd":"/w"}`,
		`{"type":"assistant","cwd":"/w","message":{"content":"second"}}`,
		`{not valid json`,
		`null`,
	}, "\n") + "\n"

	src := New("claude", "", false)
	sBase, err := src.Parse(context.Background(), itemFromFiles("claude", "s1", map[string]string{"p/s1.jsonl": base}), memOpener(map[string]string{"p/s1.jsonl": base}))
	if err != nil {
		t.Fatalf("Parse(base) error = %v", err)
	}
	sUnk, err := src.Parse(context.Background(), itemFromFiles("claude", "s1", map[string]string{"p/s1.jsonl": withUnknown}), memOpener(map[string]string{"p/s1.jsonl": withUnknown}))
	if err != nil {
		t.Fatalf("Parse(withUnknown) error = %v", err)
	}
	if sBase[0].Skipped != 0 {
		t.Errorf("base Skipped = %d, want 0", sBase[0].Skipped)
	}
	if sUnk[0].Skipped != 3 {
		t.Errorf("withUnknown Skipped = %d, want 3 (unknown + broken + null)", sUnk[0].Skipped)
	}
	if sBase[0].Turns[0].Seq != sUnk[0].Turns[0].Seq || sBase[0].Turns[1].Seq != sUnk[0].Turns[1].Seq {
		t.Errorf("Seq shifted: base=(%d,%d) unknown=(%d,%d)", sBase[0].Turns[0].Seq, sBase[0].Turns[1].Seq, sUnk[0].Turns[0].Seq, sUnk[0].Turns[1].Seq)
	}

	// More than 100 blocks in a single record skips blocks >= 100.
	var blocks []string
	for i := 0; i < 105; i++ {
		blocks = append(blocks, `{"type":"text","text":"b"}`)
	}
	many := `{"type":"assistant","cwd":"/w","message":{"content":[` + strings.Join(blocks, ",") + `]}}` + "\n"
	sMany, err := src.Parse(context.Background(), itemFromFiles("claude", "s1", map[string]string{"p/s1.jsonl": many}), memOpener(map[string]string{"p/s1.jsonl": many}))
	if err != nil {
		t.Fatalf("Parse(many) error = %v", err)
	}
	if len(sMany[0].Turns) != 100 || sMany[0].Turns[99].Seq != 99 {
		t.Fatalf("many blocks got %d turns, last seq=%d, want 100/99", len(sMany[0].Turns), sMany[0].Turns[len(sMany[0].Turns)-1].Seq)
	}
}

func TestCwds(t *testing.T) {
	files := map[string]string{
		"p/s1.jsonl": "" +
			`{"type":"user","cwd":"/dir/one","message":{"content":"hi","cwd":"/ignored/in/message"}}` + "\n" +
			`{"type":"assistant","cwd":"/dir/two","message":{"content":"yo"}}` + "\n" +
			`{"type":"api-request","message":{"content":"no cwd needed"}}` + "\n" +
			`{"type":"api-request-blob","message":{"content":"no cwd needed"}}` + "\n" +
			`{broken line` + "\n",
		"p/s1/subagents/agent-a.jsonl": `{"type":"user","cwd":"/dir/three","message":{"content":"sub"}}` + "\n",
		"p/s1.jsonl.prev-1":            `{"type":"user","cwd":"/dir/four","message":{"content":"old"}}` + "\n",
	}
	src := New("claude", "", false)
	it := itemFromFiles("claude", "s1", files)
	cwds, placement, err := src.Cwds(context.Background(), it, memOpener(files))
	if err != nil {
		t.Fatalf("Cwds() error = %v", err)
	}
	if placement != source.Placed {
		t.Errorf("placement = %v, want placed", placement)
	}
	want := []string{"/dir/one", "/dir/two", "/dir/four", "/dir/three"}
	if !reflect.DeepEqual(cwds, want) {
		t.Errorf("cwds = %v, want %v", cwds, want)
	}

	// Missing cwd on conversation record sets unplaced.
	missingFiles := map[string]string{
		"p/s2.jsonl": "" +
			`{"type":"user","cwd":"/dir/one","message":{"content":"ok"}}` + "\n" +
			`{"type":"user","message":{"content":"missing cwd"}}` + "\n",
	}
	_, placement, err = src.Cwds(context.Background(), itemFromFiles("claude", "s2", missingFiles), memOpener(missingFiles))
	if err != nil {
		t.Fatalf("Cwds(missing) error = %v", err)
	}
	if placement != source.Unplaced {
		t.Errorf("expected placement=unplaced when a conversation record has no cwd, got %v", placement)
	}

	// No files at all -> unplaced.
	_, placement, err = src.Cwds(context.Background(), source.Item{ID: core.SessionID{Source: "claude", Native: "empty"}}, memOpener(nil))
	if err != nil || placement != source.Unplaced {
		t.Errorf("Cwds(empty) = (placement=%v, err=%v), want (unplaced, nil)", placement, err)
	}

	// Unreadable file -> unplaced and non-nil error.
	badIt := source.Item{ID: core.SessionID{Source: "claude", Native: "bad"}, Files: []source.File{{Rel: "p/bad.jsonl"}}}
	_, placement, err = src.Cwds(context.Background(), badIt, memOpener(map[string]string{}))
	if err == nil || placement != source.Unplaced {
		t.Errorf("Cwds(unreadable) = (placement=%v, err=%v), want (unplaced, non-nil)", placement, err)
	}
}

func TestCwdsRequiresMainFile(t *testing.T) {
	src := New("claude", "", false)
	cases := []struct {
		name          string
		native        string
		files         map[string]string
		wantCwds      []string
		wantPlacement source.Placement
	}{
		{
			name:   "subagent_only",
			native: "s1",
			files: map[string]string{
				"p/s1/subagents/agent-a.jsonl": `{"type":"user","cwd":"/sub","message":{"content":"hi"}}` + "\n",
			},
			wantCwds:      []string{"/sub"},
			wantPlacement: source.MainGone,
		},
		{
			name:   "nested_same_basename_as_native",
			native: "s1",
			files: map[string]string{
				"p/s1/subagents/s1.jsonl": `{"type":"user","cwd":"/sub","message":{"content":"hi"}}` + "\n",
				"p/s1/s1.jsonl":           `{"type":"user","cwd":"/nested","message":{"content":"hi"}}` + "\n",
			},
			wantCwds:      []string{"/nested", "/sub"},
			wantPlacement: source.MainGone,
		},
		{
			name:   "gzip_main_and_subagent",
			native: "s1",
			files: map[string]string{
				"p/s1.jsonl.gz":                "gzbytes",
				"p/s1/subagents/agent-a.jsonl": `{"type":"user","cwd":"/sub","message":{"content":"hi"}}` + "\n",
			},
			wantCwds:      []string{"/sub"},
			wantPlacement: source.MainGone,
		},
		{
			name:   "prev_only",
			native: "s1",
			files: map[string]string{
				"p/s1.jsonl.prev-1": `{"type":"user","cwd":"/main","message":{"content":"old"}}` + "\n",
			},
			wantCwds:      []string{"/main"},
			wantPlacement: source.Placed,
		},
		{
			name:   "prev_and_subagent",
			native: "s1",
			files: map[string]string{
				"p/s1.jsonl.prev-1":            `{"type":"user","cwd":"/main","message":{"content":"old"}}` + "\n",
				"p/s1/subagents/agent-a.jsonl": `{"type":"user","cwd":"/sub","message":{"content":"sub"}}` + "\n",
			},
			wantCwds:      []string{"/main", "/sub"},
			wantPlacement: source.Placed,
		},
		{
			name:   "bare_main_and_prev",
			native: "s1",
			files: map[string]string{
				"s1.jsonl":        `{"type":"user","cwd":"/main","message":{"content":"hi"}}` + "\n",
				"s1.jsonl.prev-2": `{"type":"user","cwd":"/old","message":{"content":"old"}}` + "\n",
			},
			wantCwds:      []string{"/main", "/old"},
			wantPlacement: source.Placed,
		},
		{
			name:   "malformed_prev_suffix",
			native: "s1",
			files: map[string]string{
				"p/s1.jsonl.prev-":             `{"type":"user","cwd":"/bad1","message":{"content":"hi"}}` + "\n",
				"p/s1.jsonl.prev-1a":           `{"type":"user","cwd":"/bad2","message":{"content":"hi"}}` + "\n",
				"p/s1/subagents/agent-a.jsonl": `{"type":"user","cwd":"/sub","message":{"content":"sub"}}` + "\n",
			},
			wantCwds:      []string{"/sub"},
			wantPlacement: source.MainGone,
		},
		{
			name:   "wrong_stem",
			native: "s1",
			files: map[string]string{
				"p/other.jsonl": `{"type":"user","cwd":"/other","message":{"content":"hi"}}` + "\n",
			},
			wantCwds:      []string{"/other"},
			wantPlacement: source.MainGone,
		},
		{
			name:   "main_gone_and_missing_cwd",
			native: "s1",
			files: map[string]string{
				"p/s1/subagents/agent-a.jsonl": `{"type":"user","cwd":"/sub","message":{"content":"hi"}}` + "\n" +
					`{"type":"user","message":{"content":"no cwd"}}` + "\n",
			},
			wantCwds:      []string{"/sub"},
			wantPlacement: source.Unplaced,
		},
		{
			name:   "main_gone_and_no_cwds",
			native: "s1",
			files: map[string]string{
				"p/s1/subagents/agent-a.jsonl": `{"type":"progress"}` + "\n",
			},
			wantCwds:      nil,
			wantPlacement: source.Unplaced,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCwds, gotPlacement, err := src.Cwds(context.Background(), itemFromFiles("claude", tc.native, tc.files), memOpener(tc.files))
			if err != nil {
				t.Fatalf("Cwds() error = %v", err)
			}
			if gotPlacement != tc.wantPlacement {
				t.Errorf("placement = %v, want %v", gotPlacement, tc.wantPlacement)
			}
			if !reflect.DeepEqual(gotCwds, tc.wantCwds) {
				t.Errorf("cwds = %v, want %v", gotCwds, tc.wantCwds)
			}
		})
	}

	t.Run("main_gone_and_unreadable_file", func(t *testing.T) {
		it := source.Item{
			ID: core.SessionID{Source: "claude", Native: "s1"},
			Files: []source.File{
				{Rel: "p/s1/subagents/agent-a.jsonl"},
				{Rel: "p/s1/subagents/missing.jsonl"},
			},
		}
		files := map[string]string{
			"p/s1/subagents/agent-a.jsonl": `{"type":"user","cwd":"/sub","message":{"content":"hi"}}` + "\n",
		}
		gotCwds, gotPlacement, err := src.Cwds(context.Background(), it, memOpener(files))
		if err == nil || gotPlacement != source.Unplaced {
			t.Fatalf("Cwds(main gone + unreadable) = (%v, %v, %v), want unplaced and error", gotCwds, gotPlacement, err)
		}
	})
}

func TestListSecurityAndFiltering(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "-proj-a")
	stemDir := filepath.Join(proj, "sess-1")
	subDir := filepath.Join(stemDir, "subagents")
	resDir := filepath.Join(stemDir, "tool-results")
	memDir := filepath.Join(root, "memory")
	projMem := filepath.Join(proj, "memory")
	outside := t.TempDir()

	for _, d := range []string{proj, subDir, resDir, memDir, projMem} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	write := func(p, data string) {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	write(filepath.Join(root, "credentials.json"), "secret")
	write(filepath.Join(root, "settings.json"), "{}")
	write(filepath.Join(memDir, "x.md"), "mem")
	write(filepath.Join(projMem, "x.md"), "mem")
	write(filepath.Join(proj, "sess-1.jsonl"), `{"type":"user","cwd":"/w","message":{"content":"hi"}}`+"\n")
	write(filepath.Join(subDir, "agent-a.jsonl"), `{"type":"user","cwd":"/w","message":{"content":"sub"}}`+"\n")
	write(filepath.Join(subDir, "agent-a.meta.json"), `{"description":"helper"}`)
	write(filepath.Join(resDir, "out.txt"), "result")
	write(filepath.Join(stemDir, "unrelated.txt"), "nope")
	write(filepath.Join(outside, "ext.jsonl"), "{}\n")

	if err := os.Symlink(filepath.Join(outside, "ext.jsonl"), filepath.Join(proj, "link.jsonl")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "-proj-link")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(stemDir, "link-dir")); err != nil {
		t.Fatalf("symlink stem dir: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(proj, "pipe.jsonl"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	src := New("claude", root, false)
	items, err := src.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 1 || items[0].ID.Native != "sess-1" {
		t.Fatalf("List() = %+v, want only sess-1", items)
	}
	wantRels := []string{
		"-proj-a/sess-1.jsonl",
		"-proj-a/sess-1/subagents/agent-a.jsonl",
		"-proj-a/sess-1/subagents/agent-a.meta.json",
		"-proj-a/sess-1/tool-results/out.txt",
	}
	var gotRels []string
	for _, f := range items[0].Files {
		gotRels = append(gotRels, f.Rel)
	}
	if !reflect.DeepEqual(gotRels, wantRels) {
		t.Errorf("files = %v, want %v", gotRels, wantRels)
	}

	// Open refuses symlink and pipe.
	if _, err := src.Open(context.Background(), items[0], source.File{Rel: "-proj-a/link.jsonl"}); err == nil {
		t.Errorf("Open() allowed symlink")
	}
	if _, err := src.Open(context.Background(), items[0], source.File{Rel: "-proj-a/pipe.jsonl"}); err == nil {
		t.Errorf("Open() allowed pipe")
	}

	// Unreadable project directory returns remaining items and an error naming it.
	if os.Geteuid() != 0 {
		badProj := filepath.Join(root, "-proj-unreadable")
		if err := os.MkdirAll(badProj, 0o700); err != nil {
			t.Fatalf("mkdir badProj: %v", err)
		}
		if err := os.Chmod(badProj, 0o000); err != nil {
			t.Fatalf("chmod badProj: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(badProj, 0o700) })

		items, err = src.List(context.Background())
		if err == nil || !strings.Contains(err.Error(), badProj) {
			t.Errorf("List() with unreadable dir err = %v, want error naming %s", err, badProj)
		}
		if len(items) != 1 || items[0].ID.Native != "sess-1" {
			t.Errorf("List() with unreadable dir items = %+v, want sess-1", items)
		}
	}
}

func TestListEdgeCases(t *testing.T) {
	// Missing source folder returns empty list and nil error.
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	items, err := New("claude", missing, false).List(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("List(missing) = (%v, %v), want (empty, nil)", items, err)
	}

	root := t.TempDir()
	projA := filepath.Join(root, "-proj-a")
	projB := filepath.Join(root, "-proj-b")
	orphanSub := filepath.Join(projA, "orphan", "subagents")
	for _, d := range []string{projA, projB, orphanSub} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	write := func(p, data string) {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	// STEM/ without STEM.jsonl.
	write(filepath.Join(orphanSub, "agent-only.jsonl"), `{"type":"user","cwd":"/w","message":{"content":"hi"}}`+"\n")
	// Same STEM in two projects; projB is larger so Parse picks it.
	smallMain := `{"type":"user","cwd":"/a","message":{"content":"small"}}` + "\n"
	largeMain := `{"type":"user","cwd":"/b","message":{"content":"much larger transcript body"}}` + "\n"
	write(filepath.Join(projA, "shared.jsonl"), smallMain)
	write(filepath.Join(projB, "shared.jsonl"), largeMain)

	src := New("claude", root, false)
	items, err = src.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("List() got %d items, want 2: %+v", len(items), items)
	}
	byID := map[string]source.Item{}
	for _, it := range items {
		byID[it.ID.Native] = it
	}
	shared := byID["shared"]
	if len(shared.Files) != 2 {
		t.Fatalf("shared files = %+v, want 2", shared.Files)
	}
	sessions, err := src.Parse(context.Background(), shared, srcOpener(src, shared))
	if err != nil {
		t.Fatalf("Parse(shared) error = %v", err)
	}
	if len(sessions) != 1 || sessions[0].Cwd != "/b" {
		t.Fatalf("Parse(shared) = %+v, want larger file from /b", sessions)
	}
	orphan := byID["orphan"]
	sessions, err = src.Parse(context.Background(), orphan, srcOpener(src, orphan))
	if err != nil {
		t.Fatalf("Parse(orphan) error = %v", err)
	}
	if len(sessions) != 1 || sessions[0].Parent != "claude:orphan" || sessions[0].Kind != core.KindSubagent {
		t.Fatalf("Parse(orphan) = %+v, want subagent with parent claude:orphan", sessions)
	}
}

func TestLargeLine20MB(t *testing.T) {
	payload := strings.Repeat("a", 20*1024*1024)
	var buf bytes.Buffer
	buf.WriteString(`{"type":"user","cwd":"/big","message":{"content":"`)
	buf.WriteString(payload)
	buf.WriteString("\"}}\n")
	line := buf.String()

	files := map[string]string{"p/big.jsonl": line}
	src := New("claude", "", false)
	it := itemFromFiles("claude", "big", files)

	cwds, placement, err := src.Cwds(context.Background(), it, memOpener(files))
	if err != nil || placement != source.Placed || !reflect.DeepEqual(cwds, []string{"/big"}) {
		t.Fatalf("Cwds(20MB) = (%v, %v, %v), want ([/big], placed, nil)", cwds, placement, err)
	}
	sessions, err := src.Parse(context.Background(), it, memOpener(files))
	if err != nil {
		t.Fatalf("Parse(20MB) error = %v", err)
	}
	if len(sessions) != 1 || len(sessions[0].Turns) != 1 || len(sessions[0].Turns[0].Text) != len(payload) {
		t.Fatalf("Parse(20MB) returned unexpected session lengths")
	}
}

func TestMetadataFields(t *testing.T) {
	files := map[string]string{
		"p/s1.jsonl": "" +
			`{"type":"user","entrypoint":"sdk-cli","timestamp":"2026-02-01T10:00:00Z","cwd":"/w","message":{"content":"start"}}` + "\n" +
			`{"type":"ai-title","aiTitle":"first ai"}` + "\n" +
			`{"type":"ai-title","aiTitle":"last ai"}` + "\n" +
			`{"type":"custom-title","customTitle":"first custom"}` + "\n" +
			`{"type":"custom-title","customTitle":"final custom"}` + "\n" +
			`{"type":"assistant","cwd":"/w","message":{"content":"no timestamp inherits"}}` + "\n" +
			`{"type":"assistant","timestamp":"2026-02-01T10:05:00Z","cwd":"/w","message":{"content":"end"}}` + "\n",
		"p/s1/subagents/nested/agent-b.jsonl": "" +
			`{"type":"user","timestamp":"2026-02-01T10:01:00Z","cwd":"/sub","message":{"content":"go"}}` + "\n",
		"p/s1/subagents/nested/agent-b.meta.json": `{"description":"nested worker"}`,
		"p/s1.jsonl.prev-1":                       `{"type":"user","cwd":"/ignored","message":{"content":"old"}}` + "\n",
		"p/s1/tool-results/r.txt":                 "not parsed",
	}
	src := New("claude", "", true)
	sessions, err := src.Parse(context.Background(), itemFromFiles("claude", "s1", files), memOpener(files))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(sessions))
	}
	main := sessions[0]
	wantStart := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 2, 1, 10, 5, 0, 0, time.UTC)
	if main.Kind != core.KindJob || main.Title != "final custom" || !main.Worker || !main.Finished || main.Room != "" {
		t.Errorf("unexpected main metadata: %+v", main)
	}
	if !main.Started.Equal(wantStart) || !main.Ended.Equal(wantEnd) {
		t.Errorf("started/ended = (%v, %v), want (%v, %v)", main.Started, main.Ended, wantStart, wantEnd)
	}
	if !main.Turns[1].Time.Equal(wantStart) {
		t.Errorf("turn without timestamp got %v, want inherited %v", main.Turns[1].Time, wantStart)
	}
	sub := sessions[1]
	if sub.ID.Native != "s1.nested.agent-b" || sub.Title != "nested worker" || sub.Parent != "claude:s1" || !sub.Worker {
		t.Errorf("unexpected nested subagent: %+v", sub)
	}
	if _, err := src.Parse(context.Background(), source.Item{}, nil); err == nil {
		t.Errorf("Parse(nil opener) expected error")
	}
}

func TestListErrRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	if items, err := New("claude", missing, false).List(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("List(missing) = (%v, %v), want (empty, nil)", items, err)
	}

	// Non-directory root wraps source.ErrRoot.
	fileRoot := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(fileRoot, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New("claude", fileRoot, false).List(context.Background()); !errors.Is(err, source.ErrRoot) {
		t.Errorf("List(fileRoot) err = %v, want errors.Is(source.ErrRoot)", err)
	}

	// Unreadable root wraps source.ErrRoot.
	lockedRoot := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(lockedRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedRoot, 0o700) })
	if err := os.Chmod(lockedRoot, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := New("claude", lockedRoot, false).List(context.Background()); !errors.Is(err, source.ErrRoot) {
		t.Errorf("List(lockedRoot) err = %v, want errors.Is(source.ErrRoot)", err)
	}

	// Unreadable subfolder below readable root does NOT wrap source.ErrRoot.
	root := t.TempDir()
	badProj := filepath.Join(root, "-bad")
	if err := os.Mkdir(badProj, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(badProj, 0o700) })
	if err := os.Chmod(badProj, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := New("claude", root, false).List(context.Background()); err == nil || errors.Is(err, source.ErrRoot) {
		t.Errorf("List(unreadable subdir) err = %v, want non-nil without source.ErrRoot", err)
	}
}
