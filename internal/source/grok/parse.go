package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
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

type summaryDoc struct {
	Info *struct {
		ID  string `json:"id"`
		Cwd string `json:"cwd"`
	} `json:"info"`
	GeneratedTitle string `json:"generated_title"`
	SessionSummary string `json:"session_summary"`
	CreatedAt      string `json:"created_at"`
	LastActiveAt   string `json:"last_active_at"`
	UpdatedAt      string `json:"updated_at"`
	SessionKind    string `json:"session_kind"`
}

type historyRecord struct {
	Type            string          `json:"type"`
	Content         json.RawMessage `json:"content"`
	PromptIndex     *int            `json:"prompt_index"`
	SyntheticReason json.RawMessage `json:"synthetic_reason"`
	ModelID         string          `json:"model_id"`
	ToolCalls       []toolCallItem  `json:"tool_calls"`
	ToolCallID      string          `json:"tool_call_id"`
	IsError         bool            `json:"is_error"`
	Kind            backendKind     `json:"kind"`
}

type toolCallItem struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type backendKind struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	ToolType string          `json:"tool_type"`
	Input    json.RawMessage `json:"input"`
	Action   json.RawMessage `json:"action"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type updateRecord struct {
	Timestamp json.RawMessage `json:"timestamp"`
	Params    struct {
		Meta struct {
			AgentTimestampMs json.RawMessage `json:"agentTimestampMs"`
		} `json:"_meta"`
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			ToolCallID    string `json:"toolCallId"`
			Status        string `json:"status"`
			Meta          *struct {
				PromptIndex *int `json:"promptIndex"`
			} `json:"_meta"`
		} `json:"update"`
	} `json:"params"`
}

type updateIndex struct {
	promptTimes      map[int]time.Time
	toolCallTimes    map[string]time.Time
	toolResultTimes  map[string]time.Time
	toolResultFailed map[string]bool
}

// Parse parses a Grok session from open using its current chat_history.jsonl,
// optional updates.jsonl, and summary.json.
func (s *Source) Parse(ctx context.Context, it source.Item, open source.Opener) ([]core.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("grok parse %s: %w", it.ID, err)
	}
	if open == nil {
		return nil, fmt.Errorf("grok parse %s: nil opener", it.ID)
	}

	var mainFile *source.File
	for i := range it.Files {
		f := it.Files[i]
		_, _, base, ok := splitSessionRel(f.Rel)
		if !ok || base != chatHistoryFile {
			continue
		}
		if mainFile == nil || betterFile(f, *mainFile) {
			cp := f
			mainFile = &cp
		}
	}
	if mainFile == nil {
		return nil, nil
	}

	mainDir := mainFile.Rel[:strings.LastIndexByte(mainFile.Rel, '/')]
	chosenSummary := pickCompanion(it.Files, mainDir, summaryFile)
	chosenUpdates := pickCompanion(it.Files, mainDir, updatesFile)

	var (
		folderCwds  []string
		summaryCwds []string
		seenFolder  = map[string]bool{}
		seenSummary = map[string]bool{}
		hasSummary  bool
		unplaced    bool
		meta        summaryDoc
		metaValid   bool
	)

	for _, f := range it.Files {
		encFolder, _, base, ok := splitSessionRel(f.Rel)
		if !ok || !isRecognizedFile(base) {
			continue
		}
		if dir, ok := decodeFolder(encFolder); ok && !seenFolder[dir] {
			seenFolder[dir] = true
			folderCwds = append(folderCwds, dir)
		}
		if base != summaryFile {
			continue
		}
		hasSummary = true
		sum, valid, err := readSummary(ctx, open, f)
		if err != nil {
			return nil, fmt.Errorf("grok parse %s/%s: %w", it.ID, f.Rel, err)
		}
		if !valid {
			unplaced = true
			continue
		}
		if chosenSummary != nil && f.Rel == chosenSummary.Rel {
			meta = sum
			metaValid = true
		}
		if sum.SessionKind == "subagent" {
			unplaced = true
		}
		if sum.Info == nil || strings.TrimSpace(sum.Info.Cwd) == "" {
			unplaced = true
			continue
		}
		if filepath.IsAbs(sum.Info.Cwd) && !strings.ContainsRune(sum.Info.Cwd, 0) {
			if !seenSummary[sum.Info.Cwd] {
				seenSummary[sum.Info.Cwd] = true
				summaryCwds = append(summaryCwds, sum.Info.Cwd)
			}
		} else {
			unplaced = true
		}
	}

	cwds := mergeCwds(summaryCwds, folderCwds)
	if !hasSummary || len(cwds) == 0 {
		unplaced = true
	}

	upd := updateIndex{
		promptTimes:      map[int]time.Time{},
		toolCallTimes:    map[string]time.Time{},
		toolResultTimes:  map[string]time.Time{},
		toolResultFailed: map[string]bool{},
	}
	if chosenUpdates != nil {
		if err := readUpdates(ctx, open, *chosenUpdates, &upd); err != nil {
			return nil, fmt.Errorf("grok parse %s/%s: %w", it.ID, chosenUpdates.Rel, err)
		}
	}

	sess := core.Session{
		ID:       core.SessionID{Source: s.name, Native: it.ID.Native},
		Engine:   "grok",
		Worker:   s.worker,
		Kind:     core.KindConversation,
		Finished: true,
		Cwds:     cwds,
		Unplaced: unplaced,
	}
	if len(cwds) > 0 {
		sess.Cwd = cwds[0]
	}
	if metaValid {
		sess.Title = firstNonEmpty(meta.GeneratedTitle, meta.SessionSummary)
		sess.Started = parseRFC3339(meta.CreatedAt)
		sess.Ended = parseRFC3339(meta.LastActiveAt)
		if sess.Ended.IsZero() {
			sess.Ended = parseRFC3339(meta.UpdatedAt)
		}
		if meta.SessionKind == "headless" {
			sess.Kind = core.KindJob
		}
	}

	if err := parseHistory(ctx, open, *mainFile, upd, &sess); err != nil {
		return nil, fmt.Errorf("grok parse %s/%s: %w", it.ID, mainFile.Rel, err)
	}
	return []core.Session{sess}, nil
}

func betterFile(cand, cur source.File) bool {
	if cand.Size != cur.Size {
		return cand.Size > cur.Size
	}
	return cand.Rel < cur.Rel
}

func pickCompanion(files []source.File, preferDir, wantBase string) *source.File {
	var inDir, fallback *source.File
	for i := range files {
		f := files[i]
		_, _, base, ok := splitSessionRel(f.Rel)
		if !ok || base != wantBase {
			continue
		}
		dir := f.Rel[:strings.LastIndexByte(f.Rel, '/')]
		if dir == preferDir {
			if inDir == nil || betterFile(f, *inDir) {
				cp := f
				inDir = &cp
			}
		} else {
			if fallback == nil || betterFile(f, *fallback) {
				cp := f
				fallback = &cp
			}
		}
	}
	if inDir != nil {
		return inDir
	}
	return fallback
}

func readUpdates(ctx context.Context, open source.Opener, f source.File, idx *updateIndex) error {
	rc, err := open(ctx, f)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	readErr := readJSONLLines(rc, func(line []byte, _ bool) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return
		}
		var rec updateRecord
		if json.Unmarshal(trimmed, &rec) != nil {
			return
		}
		t := parseUpdateTimestamp(rec.Params.Meta.AgentTimestampMs, rec.Timestamp)
		u := rec.Params.Update
		switch u.SessionUpdate {
		case "user_message_chunk":
			if u.Meta != nil && u.Meta.PromptIndex != nil && !t.IsZero() {
				p := *u.Meta.PromptIndex
				if _, exists := idx.promptTimes[p]; !exists {
					idx.promptTimes[p] = t
				}
			}
		case "tool_call":
			if u.ToolCallID != "" && !t.IsZero() {
				if _, exists := idx.toolCallTimes[u.ToolCallID]; !exists {
					idx.toolCallTimes[u.ToolCallID] = t
				}
			}
		case "tool_call_update":
			if u.ToolCallID != "" && (u.Status == "completed" || u.Status == "failed") {
				if !t.IsZero() {
					idx.toolResultTimes[u.ToolCallID] = t
				}
				if u.Status == "failed" {
					idx.toolResultFailed[u.ToolCallID] = true
				}
			}
		}
	})
	closeErr := rc.Close()
	if readErr != nil {
		return readErr
	}
	return closeErr
}

func parseHistory(ctx context.Context, open source.Opener, f source.File, upd updateIndex, sess *core.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rc, err := open(ctx, f)
	if err != nil {
		return err
	}

	curTime := sess.Started
	toolNames := map[string]string{}
	lineNum := 0

	readErr := readJSONLLines(rc, func(line []byte, hasNL bool) {
		seqBase := lineNum * maxBlocksPerRecord
		lineNum++
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			return
		}
		var rec historyRecord
		if trimmed[0] != '{' || json.Unmarshal(trimmed, &rec) != nil {
			if hasNL {
				sess.Skipped++
			}
			return
		}
		switch rec.Type {
		case "system", "reasoning":
			return
		case "user":
			isRealUser := rec.PromptIndex != nil && !hasSyntheticReason(rec.SyntheticReason)
			text := extractContentText(rec.Content)
			role := core.RoleHarness
			if isRealUser {
				role = core.RoleUser
				text = stripUserQueryTags(text)
				if t, ok := upd.promptTimes[*rec.PromptIndex]; ok && !t.IsZero() {
					curTime = t
				}
			}
			if strings.TrimSpace(text) == "" {
				return
			}
			sess.Turns = append(sess.Turns, core.Turn{
				Seq:  seqBase,
				Time: curTime,
				Role: role,
				Text: text,
			})
		case "assistant":
			if text := extractContentText(rec.Content); strings.TrimSpace(text) != "" {
				sess.Turns = append(sess.Turns, core.Turn{
					Seq:   seqBase,
					Time:  curTime,
					Role:  core.RoleAssistant,
					Model: rec.ModelID,
					Text:  text,
				})
			}
			limit := len(rec.ToolCalls)
			if limit > maxBlocksPerRecord-1 {
				limit = maxBlocksPerRecord - 1
			}
			for i := 0; i < limit; i++ {
				tc := rec.ToolCalls[i]
				if tc.ID != "" && tc.Name != "" {
					toolNames[tc.ID] = tc.Name
				}
				if t, ok := upd.toolCallTimes[tc.ID]; ok && !t.IsZero() {
					curTime = t
				}
				sess.Turns = append(sess.Turns, core.Turn{
					Seq:   seqBase + 1 + i,
					Time:  curTime,
					Role:  core.RoleToolCall,
					Tool:  tc.Name,
					Model: rec.ModelID,
					Text:  truncateRunes(decodeArguments(tc.Arguments), maxToolCallRunes),
				})
			}
		case "tool_result":
			if t, ok := upd.toolResultTimes[rec.ToolCallID]; ok && !t.IsZero() {
				curTime = t
			}
			text := truncateRunes(extractContentText(rec.Content), maxToolResultRunes)
			if strings.TrimSpace(text) == "" {
				return
			}
			sess.Turns = append(sess.Turns, core.Turn{
				Seq:     seqBase,
				Time:    curTime,
				Role:    core.RoleToolResult,
				Tool:    toolNames[rec.ToolCallID],
				Text:    text,
				IsError: rec.IsError || upd.toolResultFailed[rec.ToolCallID],
			})
		case "backend_tool_call":
			name := firstNonEmpty(rec.Kind.Name, rec.Kind.ToolType)
			if rec.Kind.ID != "" && name != "" {
				toolNames[rec.Kind.ID] = name
			}
			if t, ok := upd.toolCallTimes[rec.Kind.ID]; ok && !t.IsZero() {
				curTime = t
			}
			text := formatBackendToolText(rec.Kind)
			sess.Turns = append(sess.Turns, core.Turn{
				Seq:  seqBase,
				Time: curTime,
				Role: core.RoleToolCall,
				Tool: name,
				Text: truncateRunes(text, maxToolCallRunes),
			})
		default:
			sess.Skipped++
		}
	})
	closeErr := rc.Close()
	if readErr != nil {
		return readErr
	}
	return closeErr
}

func formatBackendToolText(k backendKind) string {
	trimmedAction := bytes.TrimSpace(k.Action)
	if len(trimmedAction) > 0 && trimmedAction[0] == '{' {
		var act struct {
			Query string `json:"query"`
		}
		if json.Unmarshal(trimmedAction, &act) == nil && act.Query != "" {
			return act.Query
		}
	}
	if in := decodeArguments(k.Input); in != "" {
		return in
	}
	return compactNonNullJSON(k.Action)
}

func hasSyntheticReason(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s != ""
		}
	}
	return true
}

func stripUserQueryTags(s string) string {
	trimmed := strings.TrimSpace(s)
	const openTag = "<user_query>"
	const closeTag = "</user_query>"
	if strings.HasPrefix(trimmed, openTag) && strings.HasSuffix(trimmed, closeTag) && len(trimmed) >= len(openTag)+len(closeTag) {
		inner := trimmed[len(openTag) : len(trimmed)-len(closeTag)]
		return strings.TrimSpace(inner)
	}
	return s
}

func extractContentText(raw json.RawMessage) string {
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
	if trimmed[0] != '[' {
		return ""
	}
	var blocks []contentBlock
	if json.Unmarshal(trimmed, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func decodeArguments(raw json.RawMessage) string {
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

func compactNonNullJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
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

func parseUpdateTimestamp(msRaw, secRaw json.RawMessage) time.Time {
	if t := parseUnixNumber(msRaw, true); !t.IsZero() {
		return t
	}
	return parseUnixNumber(secRaw, false)
}

func parseUnixNumber(raw json.RawMessage, isMillis bool) time.Time {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return time.Time{}
	}
	if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
		if iv <= 0 {
			return time.Time{}
		}
		if isMillis {
			return time.UnixMilli(iv).UTC()
		}
		return time.Unix(iv, 0).UTC()
	}
	fv, err := strconv.ParseFloat(s, 64)
	if err != nil || fv <= 0 || math.IsNaN(fv) || math.IsInf(fv, 0) {
		return time.Time{}
	}
	if isMillis {
		ms := int64(fv)
		return time.UnixMilli(ms).UTC()
	}
	sec, frac := math.Modf(fv)
	return time.Unix(int64(sec), int64(math.Round(frac*1e9))).UTC()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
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
