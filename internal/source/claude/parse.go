package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"

	"xs/internal/core"
	"xs/internal/source"
)

const (
	maxToolCallRunes   = 4000
	maxToolResultRunes = 2000
	maxBlocksPerRecord = 100
)

var harnessTags = []string{
	"task-notification",
	"system-reminder",
	"local-command-stdout",
	"local-command-stderr",
	"local-command-caveat",
	"bash-stdout",
	"bash-stderr",
}

type rawRecord struct {
	Type             string          `json:"type"`
	Cwd              string          `json:"cwd"`
	GitBranch        string          `json:"gitBranch"`
	Timestamp        string          `json:"timestamp"`
	Entrypoint       string          `json:"entrypoint"`
	IsMeta           bool            `json:"isMeta"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	CustomTitle      string          `json:"customTitle"`
	AITitle          string          `json:"aiTitle"`
	Title            string          `json:"title"`
	Message          json.RawMessage `json:"message"`
	Attachment       json.RawMessage `json:"attachment"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	ToolName  string          `json:"tool_name"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type subagentEntry struct {
	native string
	file   source.File
}

// Parse parses a Claude Code session (main transcript first) and its subagents from open.
func (s *Source) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("claude parse %s: %w", it.ID, err)
	}
	if open == nil {
		return nil, fmt.Errorf("claude parse %s: nil opener", it.ID)
	}

	stem := it.ID.Native
	var mainFile *source.File
	subByNative := map[string]subagentEntry{}
	metaFiles := map[string]source.File{}

	for i := range it.Files {
		f := it.Files[i]
		if strings.HasSuffix(f.Rel, ".meta.json") {
			metaFiles[f.Rel] = f
			continue
		}
		if !strings.HasSuffix(f.Rel, ".jsonl") {
			continue
		}
		parts := strings.Split(f.Rel, "/")
		if (len(parts) == 2 && parts[1] == stem+".jsonl") || (len(parts) == 1 && parts[0] == stem+".jsonl") {
			if mainFile == nil || betterFile(f, *mainFile) {
				cp := f
				mainFile = &cp
			}
			continue
		}
		if subRel, ok := subagentRelPath(parts, stem); ok {
			native := stem + "." + strings.ReplaceAll(strings.TrimSuffix(subRel, ".jsonl"), "/", ".")
			if cur, exists := subByNative[native]; !exists || betterFile(f, cur.file) {
				subByNative[native] = subagentEntry{native: native, file: f}
			}
		}
	}

	mainID := core.SessionID{Source: s.name, Native: stem}
	var sessions []core.Session
	if mainFile != nil {
		sess, err := s.parseSession(ctx, open, *mainFile, mainID, "", false, "")
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, sess)
	}

	subs := make([]subagentEntry, 0, len(subByNative))
	for _, e := range subByNative {
		subs = append(subs, e)
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].native < subs[j].native })

	for _, sub := range subs {
		metaDesc := ""
		metaRel := strings.TrimSuffix(sub.file.Rel, ".jsonl") + ".meta.json"
		if mf, ok := metaFiles[metaRel]; ok {
			metaDesc = readMetaDescription(ctx, open, mf)
		}
		subID := core.SessionID{Source: s.name, Native: sub.native}
		sess, err := s.parseSession(ctx, open, sub.file, subID, mainID.String(), true, metaDesc)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, sess)
	}
	return sessions, nil
}

func betterFile(cand, cur source.File) bool {
	if cand.Size != cur.Size {
		return cand.Size > cur.Size
	}
	return cand.Rel < cur.Rel
}

func subagentRelPath(parts []string, stem string) (string, bool) {
	var sub []string
	switch {
	case len(parts) >= 4 && parts[1] == stem && parts[2] == "subagents":
		sub = parts[3:]
	case len(parts) >= 3 && parts[0] == stem && parts[1] == "subagents":
		sub = parts[2:]
	default:
		return "", false
	}
	if len(sub) >= 3 && sub[len(sub)-1] == "journal.jsonl" && sub[len(sub)-2] != "" && sub[len(sub)-3] == "workflows" {
		return "", false
	}
	return strings.Join(sub, "/"), true
}

func readMetaDescription(ctx context.Context, open source.Opener, f source.File) string {
	rc, err := open(ctx, f)
	if err != nil {
		return ""
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, 1<<20))
	if err != nil {
		return ""
	}
	var meta struct {
		Description string `json:"description"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return ""
	}
	return meta.Description
}

func (s *Source) parseSession(ctx context.Context, open source.Opener, f source.File, id core.SessionID, parent string, isSub bool, metaDesc string) (core.Session, error) {
	rc, err := open(ctx, f)
	if err != nil {
		return core.Session{}, fmt.Errorf("claude parse %s/%s: %w", id, f.Rel, err)
	}
	sess := core.Session{
		ID:       id,
		Engine:   "claude",
		Parent:   parent,
		Worker:   s.worker,
		Finished: true,
	}

	seenCwds := map[string]bool{}
	toolNames := map[string]string{}
	var (
		lineNum         int
		unplaced        bool
		firstEntrypoint string
		lastCustomTitle string
		lastAITitle     string
		lastTime        time.Time
		started         time.Time
		ended           time.Time
	)

	readErr := readJSONLLines(rc, func(line []byte, hasNL bool) {
		seqBase := lineNum * maxBlocksPerRecord
		lineNum++
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			return
		}
		var rec rawRecord
		if trimmed[0] != '{' || json.Unmarshal(trimmed, &rec) != nil {
			if hasNL {
				sess.Skipped++
			}
			return
		}
		if rec.Cwd != "" && !seenCwds[rec.Cwd] {
			seenCwds[rec.Cwd] = true
			sess.Cwds = append(sess.Cwds, rec.Cwd)
		}
		if carriesConversation(rec.Type, rec.Message) && rec.Cwd == "" {
			unplaced = true
		}
		if firstEntrypoint == "" && rec.Entrypoint != "" {
			firstEntrypoint = rec.Entrypoint
		}
		if rec.Timestamp != "" {
			if t, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
				t = t.UTC()
				lastTime = t
				if started.IsZero() || t.Before(started) {
					started = t
				}
				if ended.IsZero() || t.After(ended) {
					ended = t
				}
			}
		}

		switch rec.Type {
		case "custom-title":
			if v := firstNonEmpty(rec.CustomTitle, rec.Title); v != "" {
				lastCustomTitle = v
			}
		case "ai-title":
			if v := firstNonEmpty(rec.AITitle, rec.Title); v != "" {
				lastAITitle = v
			}
		case "system", "summary", "last-prompt", "queue-operation", "file-history-snapshot", "progress", "api-request", "api-request-blob":
		case "attachment":
			if rec.IsMeta || rec.IsCompactSummary {
				return
			}
			if text, ok := queuedCommandText(rec.Attachment); ok && strings.TrimSpace(text) != "" {
				role := core.RoleUser
				if isHarnessText(text) {
					role = core.RoleHarness
				}
				sess.Turns = append(sess.Turns, core.Turn{
					Seq:    seqBase,
					Time:   lastTime,
					Role:   role,
					Cwd:    rec.Cwd,
					Branch: rec.GitBranch,
					Text:   text,
				})
			}
		case "user", "assistant":
			if rec.IsMeta || rec.IsCompactSummary {
				return
			}
			turns := decodeMessageTurns(rec, seqBase, lastTime, toolNames)
			sess.Turns = append(sess.Turns, turns...)
		default:
			sess.Skipped++
		}
	})
	closeErr := rc.Close()
	if readErr != nil {
		return core.Session{}, fmt.Errorf("claude parse %s/%s: %w", id, f.Rel, readErr)
	}
	if closeErr != nil {
		return core.Session{}, fmt.Errorf("claude parse %s/%s: close: %w", id, f.Rel, closeErr)
	}

	switch {
	case isSub:
		sess.Kind = core.KindSubagent
		sess.Title = firstNonEmpty(metaDesc, lastCustomTitle, lastAITitle)
	case firstEntrypoint == "sdk-cli":
		sess.Kind = core.KindJob
		sess.Title = firstNonEmpty(lastCustomTitle, lastAITitle)
	default:
		sess.Kind = core.KindConversation
		sess.Title = firstNonEmpty(lastCustomTitle, lastAITitle)
	}
	if len(sess.Cwds) > 0 {
		sess.Cwd = sess.Cwds[0]
	}
	sess.Unplaced = unplaced || len(sess.Cwds) == 0
	sess.Started = started
	sess.Ended = ended
	return sess, nil
}

func decodeMessageTurns(rec rawRecord, seqBase int, turnTime time.Time, toolNames map[string]string) []core.Turn {
	var msg struct {
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(rec.Message, &msg) != nil {
		return nil
	}
	content := bytes.TrimSpace(msg.Content)
	if len(content) == 0 {
		return nil
	}
	textRole := func(t string) core.Role {
		if rec.Type == "assistant" {
			return core.RoleAssistant
		}
		if isHarnessText(t) {
			return core.RoleHarness
		}
		return core.RoleUser
	}
	if content[0] == '"' {
		var s string
		if json.Unmarshal(content, &s) != nil || strings.TrimSpace(s) == "" {
			return nil
		}
		return []core.Turn{{
			Seq:    seqBase,
			Time:   turnTime,
			Role:   textRole(s),
			Model:  msg.Model,
			Cwd:    rec.Cwd,
			Branch: rec.GitBranch,
			Text:   s,
		}}
	}
	if content[0] != '[' {
		return nil
	}
	var blocks []contentBlock
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	limit := len(blocks)
	if limit > maxBlocksPerRecord {
		limit = maxBlocksPerRecord
	}
	var out []core.Turn
	for i := 0; i < limit; i++ {
		b := blocks[i]
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			out = append(out, core.Turn{
				Seq:    seqBase + i,
				Time:   turnTime,
				Role:   textRole(b.Text),
				Model:  msg.Model,
				Cwd:    rec.Cwd,
				Branch: rec.GitBranch,
				Text:   b.Text,
			})
		case "tool_use", "server_tool_use":
			if b.ID != "" && b.Name != "" {
				toolNames[b.ID] = b.Name
			}
			out = append(out, core.Turn{
				Seq:    seqBase + i,
				Time:   turnTime,
				Role:   core.RoleToolCall,
				Tool:   b.Name,
				Model:  msg.Model,
				Cwd:    rec.Cwd,
				Branch: rec.GitBranch,
				Text:   truncateRunes(formatToolCall(b.Name, b.Input), maxToolCallRunes),
			})
		case "tool_result":
			text := truncateRunes(extractContentText(b.Content, true), maxToolResultRunes)
			if strings.TrimSpace(text) == "" {
				continue
			}
			out = append(out, core.Turn{
				Seq:     seqBase + i,
				Time:    turnTime,
				Role:    core.RoleToolResult,
				Tool:    toolNames[b.ToolUseID],
				Model:   msg.Model,
				Cwd:     rec.Cwd,
				Branch:  rec.GitBranch,
				Text:    text,
				IsError: b.IsError,
			})
		}
	}
	return out
}

func queuedCommandText(raw json.RawMessage) (string, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", false
	}
	var att struct {
		Type    string          `json:"type"`
		Prompt  json.RawMessage `json:"prompt"`
		Content json.RawMessage `json:"content"`
		Text    string          `json:"text"`
	}
	if json.Unmarshal(raw, &att) != nil || att.Type != "queued_command" {
		return "", false
	}
	if t := extractContentText(att.Prompt, false); t != "" {
		return t, true
	}
	if t := extractContentText(att.Content, false); t != "" {
		return t, true
	}
	return att.Text, true
}

func extractContentText(raw json.RawMessage, inToolResult bool) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	if trimmed[0] != '[' {
		return ""
	}
	var blocks []contentBlock
	if json.Unmarshal(trimmed, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		case "image":
			if inToolResult {
				parts = append(parts, "[image]")
			}
		case "tool_reference":
			if name := strings.TrimSpace(b.ToolName); inToolResult && name != "" {
				parts = append(parts, "[tool "+name+"]")
			}
		}
	}
	return strings.Join(parts, "\n")
}

func isHarnessText(s string) bool {
	rest := strings.TrimLeftFunc(s, unicode.IsSpace)
	if rest == "" {
		return false
	}
	matched := false
	for rest != "" {
		if strings.HasPrefix(rest, "[Request interrupted by user") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return false
			}
			if strings.ContainsRune(rest[:end], '\n') {
				return false
			}
			rest = strings.TrimLeftFunc(rest[end+1:], unicode.IsSpace)
			matched = true
			continue
		}
		tagMatched := false
		for _, tag := range harnessTags {
			openTag := "<" + tag + ">"
			closeTag := "</" + tag + ">"
			if strings.HasPrefix(rest, openTag) {
				end := strings.Index(rest[len(openTag):], closeTag)
				if end < 0 {
					return false
				}
				rest = strings.TrimLeftFunc(rest[len(openTag)+end+len(closeTag):], unicode.IsSpace)
				tagMatched = true
				matched = true
				break
			}
		}
		if !tagMatched {
			return false
		}
	}
	return matched
}

func formatToolCall(name string, raw json.RawMessage) string {
	var in struct {
		Command     string `json:"command"`
		FilePath    string `json:"file_path"`
		Path        string `json:"path"`
		NewString   string `json:"new_string"`
		Content     string `json:"content"`
		Pattern     string `json:"pattern"`
		Query       string `json:"query"`
		URL         string `json:"url"`
		Description string `json:"description"`
		Prompt      string `json:"prompt"`
	}
	if json.Unmarshal(raw, &in) == nil {
		path := firstNonEmpty(in.FilePath, in.Path)
		var out string
		switch name {
		case "Bash":
			out = in.Command
		case "Edit":
			out = joinNonEmpty("\n", path, in.NewString)
		case "Write":
			out = joinNonEmpty("\n", path, in.Content)
		case "Read":
			out = path
		case "Grep", "Glob":
			out = joinNonEmpty("\n", in.Pattern, path)
		case "WebSearch", "web_search":
			out = joinNonEmpty("\n", in.Query, in.URL)
		case "WebFetch", "web_fetch":
			out = joinNonEmpty("\n", in.URL, in.Prompt)
		case "Agent", "Task":
			out = joinNonEmpty("\n", in.Description, in.Prompt)
		}
		if out != "" {
			return out
		}
	}
	return compactJSON(raw)
}

func compactJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}"
	}
	var buf bytes.Buffer
	if json.Compact(&buf, trimmed) != nil {
		return string(trimmed)
	}
	return buf.String()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func joinNonEmpty(sep string, vals ...string) string {
	var parts []string
	for _, v := range vals {
		if v != "" {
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
