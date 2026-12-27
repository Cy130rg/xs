package claude

import (
	"context"
	"strings"
	"testing"

	"xs/internal/core"
)

const workflowJournalLines = `{"type":"launched","timestamp":"2026-02-01T10:00:00Z","workflowId":"wf_1"}` + "\n" +
	`{"type":"started","timestamp":"2026-02-01T10:00:01Z","workflowId":"wf_1"}` + "\n" +
	`{"type":"result","timestamp":"2026-02-01T10:00:05Z","workflowId":"wf_1","status":"completed"}` + "\n"

func TestParseSkipsWorkflowJournal(t *testing.T) {
	files := map[string]string{
		"p/s1.jsonl": "" +
			`{"type":"user","cwd":"/w","message":{"content":"run workflow"}}` + "\n" +
			`{"type":"assistant","cwd":"/w","message":{"content":"done"}}` + "\n",
		"p/s1/subagents/workflows/wf_1/agent-a1.jsonl": "" +
			`{"type":"user","cwd":"/w","message":{"content":"subagent task"}}` + "\n" +
			`{"type":"assistant","cwd":"/w","message":{"content":"subagent done"}}` + "\n",
		"p/s1/subagents/workflows/wf_1/journal.jsonl": workflowJournalLines,
	}

	sessions, err := New("claude", "", false).Parse(context.Background(), itemFromFiles("claude", "s1", files), memOpener(files))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("Parse() got %d sessions, want 2: %+v", len(sessions), sessions)
	}

	main := sessions[0]
	if main.ID.String() != "claude:s1" || main.Kind != core.KindConversation || main.Unplaced {
		t.Errorf("unexpected main session: id=%s kind=%s unplaced=%v", main.ID, main.Kind, main.Unplaced)
	}

	sub := sessions[1]
	if sub.ID.String() != "claude:s1.workflows.wf_1.agent-a1" || sub.Kind != core.KindSubagent || sub.Parent != "claude:s1" || sub.Unplaced {
		t.Errorf("unexpected subagent session: id=%s kind=%s parent=%s unplaced=%v", sub.ID, sub.Kind, sub.Parent, sub.Unplaced)
	}
}

func TestParseKeepsOtherJournalAndWorkflowSubagents(t *testing.T) {
	cases := []struct {
		name       string
		subRel     string
		wantNative string
	}{
		{
			name:       "agent-b2_in_workflow",
			subRel:     "p/s1/subagents/workflows/wf_1/agent-b2.jsonl",
			wantNative: "s1.workflows.wf_1.agent-b2",
		},
		{
			name:       "journal_directly_under_subagents",
			subRel:     "p/s1/subagents/journal.jsonl",
			wantNative: "s1.journal",
		},
	}

	src := New("claude", "", false)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				"p/s1.jsonl": `{"type":"user","cwd":"/w","message":{"content":"hello"}}` + "\n",
				tc.subRel:    workflowJournalLines,
			}
			sessions, err := src.Parse(context.Background(), itemFromFiles("claude", "s1", files), memOpener(files))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if len(sessions) != 2 {
				t.Fatalf("Parse() got %d sessions, want 2: %+v", len(sessions), sessions)
			}
			if sessions[0].Unplaced {
				t.Errorf("main session unexpectedly Unplaced")
			}
			sub := sessions[1]
			if sub.ID.Native != tc.wantNative || sub.Kind != core.KindSubagent || !sub.Unplaced {
				t.Errorf("subagent = (native=%q kind=%s unplaced=%v), want (%q %s true)", sub.ID.Native, sub.Kind, sub.Unplaced, tc.wantNative, core.KindSubagent)
			}
		})
	}
}

func TestSubagentRelPathWorkflowJournal(t *testing.T) {
	cases := []struct {
		rel     string
		stem    string
		wantRel string
		wantOK  bool
	}{
		{
			rel:     "p/s1/subagents/workflows/wf_1/journal.jsonl",
			stem:    "s1",
			wantRel: "",
			wantOK:  false,
		},
		{
			rel:     "s1/subagents/workflows/wf_1/journal.jsonl",
			stem:    "s1",
			wantRel: "",
			wantOK:  false,
		},
		{
			rel:     "p/s1/subagents/nested/workflows/wf_1/journal.jsonl",
			stem:    "s1",
			wantRel: "",
			wantOK:  false,
		},
		{
			rel:     "p/s1/subagents/workflows/wf_1/agent-a1.jsonl",
			stem:    "s1",
			wantRel: "workflows/wf_1/agent-a1.jsonl",
			wantOK:  true,
		},
		{
			rel:     "p/s1/subagents/workflows/wf_1/agent-b2.jsonl",
			stem:    "s1",
			wantRel: "workflows/wf_1/agent-b2.jsonl",
			wantOK:  true,
		},
		{
			rel:     "p/s1/subagents/journal.jsonl",
			stem:    "s1",
			wantRel: "journal.jsonl",
			wantOK:  true,
		},
		{
			rel:     "p/workflows/subagents/journal.jsonl",
			stem:    "workflows",
			wantRel: "journal.jsonl",
			wantOK:  true,
		},
		{
			rel:     "p/s1/subagents/workflows/journal.jsonl",
			stem:    "s1",
			wantRel: "workflows/journal.jsonl",
			wantOK:  true,
		},
		{
			rel:     "p/s1/subagents/other/wf_1/journal.jsonl",
			stem:    "s1",
			wantRel: "other/wf_1/journal.jsonl",
			wantOK:  true,
		},
		{
			rel:     "p/s1/subagents/workflows/wf_1/nested/journal.jsonl",
			stem:    "s1",
			wantRel: "workflows/wf_1/nested/journal.jsonl",
			wantOK:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.rel, func(t *testing.T) {
			gotRel, gotOK := subagentRelPath(strings.Split(tc.rel, "/"), tc.stem)
			if gotRel != tc.wantRel || gotOK != tc.wantOK {
				t.Errorf("subagentRelPath(%q, %q) = (%q, %v), want (%q, %v)", tc.rel, tc.stem, gotRel, gotOK, tc.wantRel, tc.wantOK)
			}
		})
	}
}
