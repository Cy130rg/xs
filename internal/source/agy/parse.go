package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"xs/internal/core"
	"xs/internal/source"
)

const (
	maxToolCallRunes   = 4000
	maxToolResultRunes = 2000
	maxBlocksPerRecord = 100
)

type transcriptRecord struct {
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"created_at"`
	Model     string          `json:"model"`
	Content   json.RawMessage `json:"content"`
	Error     json.RawMessage `json:"error"`
	ExitCode  *int            `json:"exit_code"`
	ToolCalls []toolCallItem  `json:"tool_calls"`
}

type toolCallItem struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Parse parses an agy session from open using only ID/session.json and
// ID/transcript_full.jsonl.
func (s *Source) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("agy parse %s: %w", it.ID, err)
	}
	if open == nil {
		return nil, fmt.Errorf("agy parse %s: nil opener", it.ID)
	}
	transFile := findItemFile(it, transcriptFile)
	if transFile == nil {
		return nil, nil
	}

	var (
		cwds     []string
		unplaced = true
		title    string
		kind     = core.KindJob
	)
	if metaFile := findItemFile(it, sessionMetaFile); metaFile != nil {
		meta, valid, err := readSessionMeta(ctx, open, *metaFile)
		if err != nil {
			return nil, fmt.Errorf("agy parse %s/%s: %w", it.ID, metaFile.Rel, err)
		}
		if valid {
			cwds, unplaced = validateMetaFolders(meta.Folders)
			title = meta.Title
			if meta.Typed {
				kind = core.KindConversation
			}
		}
	}

	sess := core.Session{
		ID:       core.SessionID{Source: s.name, Native: it.ID.Native},
		Engine:   "agy",
		Title:    title,
		Kind:     kind,
		Worker:   s.worker,
		Finished: true,
		Cwds:     cwds,
		Unplaced: unplaced,
	}
	if len(cwds) > 0 {
		sess.Cwd = cwds[0]
	}

	if err := parseTranscript(ctx, open, *transFile, &sess); err != nil {
		return nil, fmt.Errorf("agy parse %s/%s: %w", it.ID, transFile.Rel, err)
	}
	return []core.Session{sess}, nil
}

func parseTranscript(ctx context.Context, open source.Opener, f source.File, sess *core.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rc, err := open(ctx, f)
	if err != nil {
		return err
	}

	var (
		lineNum   int
		lastTime  time.Time
		started   time.Time
		ended     time.Time
		openCalls []string
	)
	readErr := readJSONLLines(rc, func(line []byte, hasNL bool) {
		seqBase := lineNum * maxBlocksPerRecord
		lineNum++
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			return
		}
		var rec transcriptRecord
		if trimmed[0] != '{' || json.Unmarshal(trimmed, &rec) != nil {
			if hasNL {
				sess.Skipped++
			}
			return
		}
		if t := parseRFC3339(rec.CreatedAt); !t.IsZero() {
			lastTime = t
			if started.IsZero() || t.Before(started) {
				started = t
			}
			if ended.IsZero() || t.After(ended) {
				ended = t
			}
		}
		turnTime := lastTime

		switch rec.Type {
		case "USER_INPUT":
			text := extractUserRequest(decodeText(rec.Content))
			if strings.TrimSpace(text) == "" {
				return
			}
			sess.Turns = append(sess.Turns, core.Turn{
				Seq:  seqBase,
				Time: turnTime,
				Role: core.RoleUser,
				Text: text,
			})
		case "PLANNER_RESPONSE":
			if content := decodeText(rec.Content); strings.TrimSpace(content) != "" {
				sess.Turns = append(sess.Turns, core.Turn{
					Seq:   seqBase,
					Time:  turnTime,
					Role:  core.RoleAssistant,
					Model: rec.Model,
					Text:  content,
				})
			}
			for i, tc := range rec.ToolCalls {
				openCalls = append(openCalls, tc.Name)
				if i < maxBlocksPerRecord-1 {
					sess.Turns = append(sess.Turns, core.Turn{
						Seq:   seqBase + 1 + i,
						Time:  turnTime,
						Role:  core.RoleToolCall,
						Tool:  tc.Name,
						Model: rec.Model,
						Text:  truncateRunes(decodeArgs(tc.Args), maxToolCallRunes),
					})
				}
			}
		case "GENERIC":
			var tool string
			if len(openCalls) > 0 {
				tool = openCalls[0]
				openCalls = openCalls[1:]
			}
			content := decodeText(rec.Content)
			errText := decodeText(rec.Error)
			isErr := rec.Status == "ERROR" || strings.TrimSpace(errText) != "" || (rec.ExitCode != nil && *rec.ExitCode != 0)
			text := truncateRunes(joinNonEmpty("\n", content, errText), maxToolResultRunes)
			if strings.TrimSpace(text) == "" && !isErr {
				return
			}
			sess.Turns = append(sess.Turns, core.Turn{
				Seq:     seqBase,
				Time:    turnTime,
				Role:    core.RoleToolResult,
				Tool:    tool,
				Text:    text,
				IsError: isErr,
			})
		case "SYSTEM_MESSAGE", "CHECKPOINT", "ERROR_MESSAGE":
			text := joinNonEmpty("\n", decodeText(rec.Content), decodeText(rec.Error))
			if strings.TrimSpace(text) == "" {
				return
			}
			sess.Turns = append(sess.Turns, core.Turn{
				Seq:  seqBase,
				Time: turnTime,
				Role: core.RoleHarness,
				Text: text,
			})
		default:
			sess.Skipped++
		}
	})
	closeErr := rc.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	sess.Started = started
	sess.Ended = ended
	return nil
}

func extractUserRequest(s string) string {
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	start := strings.Index(s, openTag)
	end := strings.LastIndex(s, closeTag)
	if start >= 0 && end >= start+len(openTag) {
		return strings.TrimSpace(s[start+len(openTag) : end])
	}
	return s
}

func decodeText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	return compactJSON(trimmed)
}

func decodeArgs(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
	}
	return compactJSON(trimmed)
}

func compactJSON(trimmed []byte) string {
	var buf bytes.Buffer
	if json.Compact(&buf, trimmed) != nil {
		return string(trimmed)
	}
	return buf.String()
}

func parseRFC3339(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func joinNonEmpty(sep string, vals ...string) string {
	var parts []string
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, sep)
}

func truncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	count := 0
	for i := range s {
		if count == max {
			return s[:i]
		}
		count++
	}
	return s
}
