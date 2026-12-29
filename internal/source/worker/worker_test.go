package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"xs/internal/core"
	"xs/internal/source"
)

func readDocExample(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "session-format.md"))
	if err != nil {
		t.Fatalf("read session-format.md: %v", err)
	}
	const startTag = "```jsonl\n"
	_, rest, ok := strings.Cut(string(data), startTag)
	if !ok {
		t.Fatalf("session-format.md missing %q block", startTag)
	}
	block, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatalf("session-format.md unclosed jsonl code block")
	}
	if strings.Contains(rest[len(block)+3:], startTag) {
		t.Fatalf("session-format.md must contain exactly one jsonl example block")
	}
	return block
}

func memOpener(files map[string]string) source.Opener {
	return func(_ context.Context, f source.File) (io.ReadCloser, error) {
		data, ok := files[f.Rel]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(data)), nil
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return tm.UTC()
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestParseDocExample(t *testing.T) {
	example := readDocExample(t)
	src := New("workers", "", true)
	if src.Name() != "workers" {
		t.Fatalf("Name() = %q, want workers", src.Name())
	}
	it := source.Item{
		ID:    core.SessionID{Source: "workers", Native: "team~run-1"},
		Files: []source.File{{Rel: "team/run-1.jsonl", Size: int64(len(example))}},
	}
	sessions, err := src.Parse(context.Background(), it, memOpener(map[string]string{"team/run-1.jsonl": example}))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	want := []core.Session{{
		ID:       core.SessionID{Source: "workers", Native: "team~run-1"},
		Engine:   "example-engine",
		Room:     "acme/widgets",
		Cwd:      "/workspace/widgets",
		Title:    "Fix widget parser",
		Kind:     core.KindJob,
		Worker:   true,
		Finished: true,
		Started:  mustTime(t, "2026-04-01T10:00:00Z"),
		Ended:    mustTime(t, "2026-04-01T10:00:07Z"),
		Cwds:     []string{"/workspace/widgets"},
		Turns: []core.Turn{
			{Seq: 1, Time: mustTime(t, "2026-04-01T10:00:01Z"), Role: core.RoleUser, Model: "example-model-1", Text: "Fix the parser crash on empty input."},
			{Seq: 2, Time: mustTime(t, "2026-04-01T10:00:02Z"), Role: core.RoleSystem, Model: "example-model-1", Text: "Check workspace files first."},
			{Seq: 3, Time: mustTime(t, "2026-04-01T10:00:03Z"), Role: core.RoleAssistant, Model: "example-model-2", Text: "I will run the unit tests."},
			{Seq: 4, Time: mustTime(t, "2026-04-01T10:00:04Z"), Role: core.RoleToolCall, Tool: "shell", Model: "example-model-1", Text: "go test ./..."},
			{Seq: 5, Time: mustTime(t, "2026-04-01T10:00:05Z"), Role: core.RoleToolResult, Tool: "shell", Model: "example-model-1", Text: "ok acme/widgets", IsError: false},
			{Seq: 6, Time: mustTime(t, "2026-04-01T10:00:06Z"), Role: core.RoleAssistant, Model: "example-model-1", Text: "Parser fix verified and tests pass."},
		},
	}}
	if !reflect.DeepEqual(sessions, want) {
		t.Fatalf("Parse() mismatch:\ngot:  %+v\nwant: %+v", sessions, want)
	}
}

func TestParseUnfinishedAndCutoff(t *testing.T) {
	lines := strings.Split(strings.TrimSuffix(readDocExample(t), "\n"), "\n")
	if len(lines) < 2 || !strings.Contains(lines[len(lines)-1], `"type":"end"`) {
		t.Fatalf("unexpected doc example ending: %v", lines)
	}
	truncated := strings.Join(lines[:len(lines)-1], "\n") + "\n" + `{"type":"turn","time":"2026-04-01T10:00:09Z","role":"user","text":"cut`
	src := New("workers", "", true)
	it := source.Item{
		ID:    core.SessionID{Source: "workers", Native: "job-1"},
		Files: []source.File{{Rel: "job-1.jsonl"}},
	}
	sessions, err := src.Parse(context.Background(), it, memOpener(map[string]string{"job-1.jsonl": truncated}))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("len(sessions) = %d, want 1", len(sessions))
	}
	sess := sessions[0]
	if sess.Finished {
		t.Errorf("Finished = true, want false")
	}
	if sess.Skipped != 1 {
		t.Errorf("Skipped = %d, want 1", sess.Skipped)
	}
	if len(sess.Turns) != 6 {
		t.Errorf("len(Turns) = %d, want 6", len(sess.Turns))
	}
	if wantEnd := mustTime(t, "2026-04-01T10:00:06Z"); !sess.Ended.Equal(wantEnd) {
		t.Errorf("Ended = %v, want %v", sess.Ended, wantEnd)
	}
}

func TestListHostileEntries(t *testing.T) {
	drop := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "secret.jsonl"), "{}\n")
	writeFile(t, filepath.Join(outside, "dir", "inside.jsonl"), "{}\n")
	writeFile(t, filepath.Join(drop, "good.jsonl"), "{}\n")
	writeFile(t, filepath.Join(drop, "archive.jsonl.zst"), "zst")
	writeFile(t, filepath.Join(drop, "other.zst"), "zst")
	writeFile(t, filepath.Join(drop, "has space.jsonl"), "{}\n")
	writeFile(t, filepath.Join(drop, ".hidden.jsonl"), "{}\n")
	writeFile(t, filepath.Join(drop, ".dotdir", "a.jsonl"), "{}\n")

	if err := os.Symlink(filepath.Join(outside, "secret.jsonl"), filepath.Join(drop, "link.jsonl")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "dir"), filepath.Join(drop, "linkdir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(drop, "pipe.jsonl"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	bigPath := filepath.Join(drop, "huge.jsonl")
	big, err := os.Create(bigPath)
	if err != nil {
		t.Fatalf("create huge: %v", err)
	}
	if err := big.Truncate(MaxFileSize + 1); err != nil {
		_ = big.Close()
		t.Fatalf("truncate huge: %v", err)
	}
	_ = big.Close()

	src := New("workers", drop, true)
	items, err := src.List(context.Background())
	if err == nil {
		t.Fatalf("List() expected error for refused/oversized files, got nil")
	}
	for _, want := range []string{`"has space.jsonl"`, `".hidden.jsonl"`, `".dotdir/a.jsonl"`, `"huge.jsonl"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("List() error %q missing %s", err.Error(), want)
		}
	}
	if len(items) != 1 || items[0].ID.String() != "workers:good" || items[0].Files[0].Rel != "good.jsonl" {
		t.Fatalf("List() items = %+v, want single good.jsonl", items)
	}

	// Missing drop folder returns empty list and no error.
	missingItems, err := New("workers", filepath.Join(t.TempDir(), "absent"), true).List(context.Background())
	if err != nil || len(missingItems) != 0 {
		t.Errorf("List(missing) = (%v, %v), want (empty, nil)", missingItems, err)
	}

	// Ordering: newest first.
	orderDrop := t.TempDir()
	oldPath := filepath.Join(orderDrop, "old.jsonl")
	newPath := filepath.Join(orderDrop, "new.jsonl")
	writeFile(t, oldPath, "{}\n")
	writeFile(t, newPath, "{}\n")
	tOld := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	_ = os.Chtimes(oldPath, tOld, tOld)
	_ = os.Chtimes(newPath, tNew, tNew)
	ordered, err := New("workers", orderDrop, true).List(context.Background())
	if err != nil {
		t.Fatalf("List(order) error = %v", err)
	}
	if len(ordered) != 2 || ordered[0].ID.Native != "new" || ordered[1].ID.Native != "old" {
		t.Fatalf("List(order) = %+v, want [new, old]", ordered)
	}
}

func TestOpenGrownPastLimit(t *testing.T) {
	drop := t.TempDir()
	rel := "job-1.jsonl"
	path := filepath.Join(drop, rel)
	writeFile(t, path, `{"type":"session","version":1,"engine":"e","project":"p","cwd":"/w"}`+"\n")

	src := New("workers", drop, true)
	items, err := src.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("List() = (%+v, %v), want 1 item and nil error", items, err)
	}

	if err := os.Truncate(path, MaxFileSize+1); err != nil {
		t.Fatalf("truncate past limit: %v", err)
	}
	rc, err := src.Open(context.Background(), items[0], items[0].Files[0])
	if err != nil {
		t.Fatalf("Open() unexpected upfront error = %v", err)
	}
	_, readErr := io.Copy(io.Discard, rc)
	_ = rc.Close()
	if readErr == nil || !strings.Contains(readErr.Error(), `"job-1.jsonl"`) {
		t.Fatalf("Open() reader error = %v, want size-limit error naming %q", readErr, rel)
	}

	// Exact MaxFileSize reads cleanly to EOF.
	exactRel := "exact.jsonl"
	exactPath := filepath.Join(drop, exactRel)
	writeFile(t, exactPath, "")
	if err := os.Truncate(exactPath, MaxFileSize); err != nil {
		t.Fatalf("truncate exact: %v", err)
	}
	rcExact, err := src.Open(context.Background(), source.Item{}, source.File{Rel: exactRel})
	if err != nil {
		t.Fatalf("Open(exact) error = %v", err)
	}
	n, err := io.Copy(io.Discard, rcExact)
	closeErr := rcExact.Close()
	if err != nil || closeErr != nil || n != MaxFileSize {
		t.Fatalf("read exact = (%d, %v, %v), want (%d, nil, nil)", n, err, closeErr, MaxFileSize)
	}

	// Open refuses symlinks and pipes.
	outside := filepath.Join(t.TempDir(), "out.jsonl")
	writeFile(t, outside, "{}\n")
	if err := os.Symlink(outside, filepath.Join(drop, "sym.jsonl")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := src.Open(context.Background(), source.Item{}, source.File{Rel: "sym.jsonl"}); err == nil {
		t.Errorf("Open(symlink) expected error")
	}
	if err := syscall.Mkfifo(filepath.Join(drop, "fifo.jsonl"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if _, err := src.Open(context.Background(), source.Item{}, source.File{Rel: "fifo.jsonl"}); err == nil {
		t.Errorf("Open(pipe) expected error")
	}
}

func TestIgnoreSpoofedTrustAndID(t *testing.T) {
	spoofed := `{"type":"session","version":1,"engine":"e","project":"p","cwd":"/w","worker":false,"id":"claude:sess-alpha-1","source":"claude"}` + "\n"
	it := source.Item{
		ID:    core.SessionID{Source: "workers", Native: "job-1"},
		Files: []source.File{{Rel: "job-1.jsonl"}},
	}
	sessions, err := New("workers", "", true).Parse(context.Background(), it, memOpener(map[string]string{"job-1.jsonl": spoofed}))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("len(sessions) = %d, want 1", len(sessions))
	}
	if !sessions[0].Worker {
		t.Errorf("Worker = false, want true from settings")
	}
	if sessions[0].ID != (core.SessionID{Source: "workers", Native: "job-1"}) {
		t.Errorf("ID = %q, want workers:job-1", sessions[0].ID)
	}

	flip := `{"type":"session","version":1,"engine":"e","project":"p","cwd":"/w","worker":true}` + "\n"
	sessions2, err := New("local", "", false).Parse(context.Background(), it, memOpener(map[string]string{"job-1.jsonl": flip}))
	if err != nil {
		t.Fatalf("Parse(local) error = %v", err)
	}
	if sessions2[0].Worker {
		t.Errorf("Worker = true, want false from settings")
	}
	if sessions2[0].ID.Source != "local" {
		t.Errorf("ID.Source = %q, want local", sessions2[0].ID.Source)
	}
}

func TestListPathCollisionTilde(t *testing.T) {
	drop := t.TempDir()
	writeFile(t, filepath.Join(drop, "a", "b.jsonl"), "{}\n")
	writeFile(t, filepath.Join(drop, "a~b.jsonl"), "{}\n")
	items, err := New("workers", drop, true).List(context.Background())
	if err == nil || !strings.Contains(err.Error(), `"a~b.jsonl"`) {
		t.Fatalf("List() error = %v, want error naming %q", err, "a~b.jsonl")
	}
	if len(items) != 1 || items[0].ID.Native != "a~b" || items[0].Files[0].Rel != "a/b.jsonl" {
		t.Fatalf("List() items = %+v, want only a/b.jsonl", items)
	}
}

func TestCwds(t *testing.T) {
	src := New("workers", "", true)
	ctx := context.Background()

	cases := []struct {
		name         string
		files        map[string]string
		wantCwds     []string
		wantUnplaced bool
	}{
		{
			name:         "missing cwd",
			files:        map[string]string{"j.jsonl": `{"type":"session","version":1,"engine":"e","project":"p"}` + "\n"},
			wantUnplaced: true,
		},
		{
			name:         "relative cwd",
			files:        map[string]string{"j.jsonl": `{"type":"session","version":1,"engine":"e","project":"p","cwd":"workspace/widgets"}` + "\n"},
			wantUnplaced: true,
		},
		{
			name:         "empty file",
			files:        map[string]string{"j.jsonl": ""},
			wantUnplaced: true,
		},
		{
			name:         "broken first line",
			files:        map[string]string{"j.jsonl": `{broken` + "\n"},
			wantUnplaced: true,
		},
		{
			name:         "turn on line 0",
			files:        map[string]string{"j.jsonl": `{"type":"turn","role":"user","text":"hi"}` + "\n"},
			wantUnplaced: true,
		},
		{
			name: "jsonl and prev-1",
			files: map[string]string{
				"j.jsonl":        `{"type":"session","version":1,"engine":"e","project":"p","cwd":"/host/two"}` + "\n",
				"j.jsonl.prev-1": `{"type":"session","version":1,"engine":"e","project":"p","cwd":"/host/one"}` + "\n",
			},
			wantCwds:     []string{"/host/two", "/host/one"},
			wantUnplaced: false,
		},
		{
			name: "prev-1 missing cwd",
			files: map[string]string{
				"j.jsonl":        `{"type":"session","version":1,"engine":"e","project":"p","cwd":"/host/two"}` + "\n",
				"j.jsonl.prev-1": `{"type":"session","version":1,"engine":"e","project":"p"}` + "\n",
			},
			wantCwds:     []string{"/host/two"},
			wantUnplaced: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := source.Item{ID: core.SessionID{Source: "workers", Native: "j"}}
			for _, rel := range []string{"j.jsonl", "j.jsonl.prev-1"} {
				if _, ok := tc.files[rel]; ok {
					it.Files = append(it.Files, source.File{Rel: rel})
				}
			}
			cwds, placement, err := src.Cwds(ctx, it, memOpener(tc.files))
			if err != nil {
				t.Fatalf("Cwds() error = %v", err)
			}
			wantPlacement := source.Placed
			if tc.wantUnplaced {
				wantPlacement = source.Unplaced
			}
			if placement != wantPlacement {
				t.Errorf("placement = %v, want %v", placement, wantPlacement)
			}
			if !reflect.DeepEqual(cwds, tc.wantCwds) {
				t.Errorf("cwds = %v, want %v", cwds, tc.wantCwds)
			}
		})
	}
}

func TestInvalidProjectAndEscapedErrorName(t *testing.T) {
	src := New("workers", "", true)
	ctx := context.Background()

	for _, proj := range []string{`x title=y`, `x\ny`} {
		content := `{"type":"session","version":1,"engine":"e","project":"` + proj + `","cwd":"/w"}` + "\n"
		it := source.Item{ID: core.SessionID{Source: "workers", Native: "j"}, Files: []source.File{{Rel: "j.jsonl"}}}
		if _, err := src.Parse(ctx, it, memOpener(map[string]string{"j.jsonl": content})); err == nil || !strings.Contains(err.Error(), `"j.jsonl"`) {
			t.Errorf("Parse(project=%q) error = %v, want error naming file", proj, err)
		}
		if _, placement, err := src.Cwds(ctx, it, memOpener(map[string]string{"j.jsonl": content})); err != nil || placement != source.Unplaced {
			t.Errorf("Cwds(project=%q) = (placement=%v, err=%v), want (unplaced, nil)", proj, placement, err)
		}
	}

	drop := t.TempDir()
	escName := "bad\x1b[31m.jsonl"
	writeFile(t, filepath.Join(drop, escName), "{}\n")
	items, err := New("workers", drop, true).List(ctx)
	if len(items) != 0 {
		t.Fatalf("List() items = %+v, want none", items)
	}
	if err == nil || !strings.Contains(err.Error(), `\x1b`) || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("List() error = %q, want escaped \\x1b and no raw ESC byte", err)
	}
}

func TestParseEdgeCases(t *testing.T) {
	src := New("workers", "", true)
	ctx := context.Background()

	// Title fallback, room cap at 200, skipped lines preserving Seq, rune truncation, >64 KiB line.
	longProject := strings.Repeat("p", 250)
	longCall := strings.Repeat("é", 4100)
	longResult := strings.Repeat("ü", 2100)
	longUser := strings.Repeat("a", 100<<10)
	body := strings.Join([]string{
		`{"type":"session","version":1,"engine":"eng","project":"` + longProject + `","cwd":"/w","job":"job-fallback","model":"m0"}`,
		`{"type":"unknown","text":"skip me"}`,
		`{"type":"turn","role":"alien","text":"skip me"}`,
		`not json at all`,
		`{"type":"session","version":1,"engine":"eng","project":"p","cwd":"/w"}`,
		`{"type":"turn","role":"tool_call","tool":"sh","text":"` + longCall + `"}`,
		`{"type":"turn","role":"tool_result","tool":"sh","text":"` + longResult + `","is_error":true}`,
		`{"type":"turn","role":"user","text":"` + longUser + `"}`,
	}, "\n") + "\n"
	it := source.Item{ID: core.SessionID{Source: "workers", Native: "j"}, Files: []source.File{{Rel: "j.jsonl"}}}
	sessions, err := src.Parse(ctx, it, memOpener(map[string]string{"j.jsonl": body}))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	s := sessions[0]
	if s.Title != "job-fallback" {
		t.Errorf("Title = %q, want job-fallback", s.Title)
	}
	if len(s.Room) != 200 {
		t.Errorf("len(Room) = %d, want 200", len(s.Room))
	}
	if s.Skipped != 4 {
		t.Errorf("Skipped = %d, want 4", s.Skipped)
	}
	if len(s.Turns) != 3 {
		t.Fatalf("len(Turns) = %d, want 3", len(s.Turns))
	}
	if s.Turns[0].Seq != 5 || utf8.RuneCountInString(s.Turns[0].Text) != 4000 {
		t.Errorf("turn 0 = (seq=%d, runes=%d), want (5, 4000)", s.Turns[0].Seq, utf8.RuneCountInString(s.Turns[0].Text))
	}
	if s.Turns[1].Seq != 6 || utf8.RuneCountInString(s.Turns[1].Text) != 2000 || !s.Turns[1].IsError {
		t.Errorf("turn 1 = (seq=%d, runes=%d, isErr=%v), want (6, 2000, true)", s.Turns[1].Seq, utf8.RuneCountInString(s.Turns[1].Text), s.Turns[1].IsError)
	}
	if s.Turns[2].Seq != 7 || len(s.Turns[2].Text) != 100<<10 {
		t.Errorf("turn 2 = (seq=%d, len=%d), want (7, %d)", s.Turns[2].Seq, len(s.Turns[2].Text), 100<<10)
	}

	// Unsupported version returns error naming file.
	badVer := `{"type":"session","version":2,"engine":"e","project":"p","cwd":"/w"}` + "\n"
	if _, err := src.Parse(ctx, it, memOpener(map[string]string{"j.jsonl": badVer})); err == nil || !strings.Contains(err.Error(), `"j.jsonl"`) {
		t.Errorf("Parse(version 2) error = %v, want error naming file", err)
	}

	// Path without .jsonl over 200 chars is refused by List.
	drop := t.TempDir()
	overName := strings.Repeat("x", 201) + ".jsonl"
	writeFile(t, filepath.Join(drop, overName), "{}\n")
	items, err := New("workers", drop, true).List(ctx)
	if len(items) != 0 || err == nil || !strings.Contains(err.Error(), overName) {
		t.Errorf("List(over 200) = (%+v, %v), want empty and error naming file", items, err)
	}
}

func TestListUnreadableDirEscapedErrorName(t *testing.T) {
	drop := t.TempDir()
	writeFile(t, filepath.Join(drop, "good.jsonl"), "{}\n")
	badRel := "bad\x1b[31m"
	badDir := filepath.Join(drop, badRel)
	if err := os.Mkdir(badDir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", badRel, err)
	}
	t.Cleanup(func() { _ = os.Chmod(badDir, 0o700) })
	if err := os.Chmod(badDir, 0o000); err != nil {
		t.Fatalf("chmod %q: %v", badRel, err)
	}

	items, err := New("workers", drop, true).List(context.Background())
	if len(items) != 1 || items[0].Files[0].Rel != "good.jsonl" {
		t.Fatalf("List() items = %+v, want single good.jsonl", items)
	}
	if err == nil {
		t.Fatalf("List() expected permission error for unreadable dir")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("List() error = %v, want os.ErrPermission", err)
	}
	if !strings.Contains(err.Error(), `\x1b`) || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("List() error = %q, want escaped \\x1b and no raw ESC byte", err)
	}

	for _, op := range []string{"openat", "readdirent", "lstat"} {
		pe := &os.PathError{Op: op, Path: badRel, Err: syscall.EACCES}
		got := pathCause(pe)
		if got != syscall.EACCES {
			t.Errorf("pathCause(%s) = %v, want %v", op, got, syscall.EACCES)
		}
		if strings.ContainsRune(got.Error(), 0x1b) {
			t.Errorf("pathCause(%s) leaked raw ESC byte: %q", op, got.Error())
		}
	}
}

func TestOpenListDirSkipsNonDirAndLinks(t *testing.T) {
	drop := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(drop, "regular.jsonl"), "{}\n")
	if err := os.Mkdir(filepath.Join(drop, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(drop, "swapped-fifo"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(drop, "symdir")); err != nil {
		t.Fatalf("symlink symdir: %v", err)
	}
	if err := os.Symlink("sub", filepath.Join(drop, "symin")); err != nil {
		t.Fatalf("symlink symin: %v", err)
	}

	r, err := os.OpenRoot(drop)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = r.Close() }()

	for _, skip := range []string{"swapped-fifo", "regular.jsonl", "symdir", "symin"} {
		f, err := openListDir(r, skip)
		if f != nil {
			_ = f.Close()
		}
		if f != nil || err != nil {
			t.Errorf("openListDir(%q) = (%v, %v), want (nil, nil)", skip, f, err)
		}
	}

	for _, dir := range []string{".", "sub"} {
		f, err := openListDir(r, dir)
		if err != nil || f == nil {
			t.Fatalf("openListDir(%q) = (%v, %v), want non-nil file and nil error", dir, f, err)
		}
		_ = f.Close()
	}
}

func TestListDeepFolderChain(t *testing.T) {
	drop := t.TempDir()
	writeFile(t, filepath.Join(drop, "good.jsonl"), "{}\n")

	parts := make([]string, 300)
	for i := range parts {
		parts[i] = "a"
	}
	deepDir := filepath.Join(append([]string{drop}, parts...)...)
	writeFile(t, filepath.Join(deepDir, "deep.jsonl"), "{}\n")

	items, err := New("workers", drop, true).List(context.Background())
	if len(items) != 1 || items[0].ID.String() != "workers:good" || items[0].Files[0].Rel != "good.jsonl" {
		t.Fatalf("List() items = %+v, want single good.jsonl", items)
	}
	if err == nil {
		t.Fatalf("List() expected error for deep folder chain, got nil")
	}
	me, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("List() error %T does not implement Unwrap() []error: %v", err, err)
	}
	if got := len(me.Unwrap()); got != 1 {
		t.Fatalf("List() returned %d errors, want 1: %v", got, err)
	}
	wantPath := fmt.Sprintf("%q", strings.Join(parts[:101], "/"))
	if !strings.Contains(err.Error(), wantPath) {
		t.Errorf("List() error %q missing %s", err.Error(), wantPath)
	}

	escDrop := t.TempDir()
	escDir := filepath.Join(escDrop, strings.Repeat("x", maxIDLen)+"\x1b[31m")
	if err := os.Mkdir(escDir, 0o700); err != nil {
		t.Fatalf("mkdir escDir: %v", err)
	}
	escItems, escErr := New("workers", escDrop, true).List(context.Background())
	if len(escItems) != 0 {
		t.Fatalf("List(escDir) items = %+v, want none", escItems)
	}
	if escErr == nil || !strings.Contains(escErr.Error(), `\x1b`) || strings.ContainsRune(escErr.Error(), 0x1b) {
		t.Fatalf("List(escDir) error = %q, want escaped \\x1b and no raw ESC byte", escErr)
	}
}

func TestListErrRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	if items, err := New("workers", missing, true).List(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("List(missing) = (%v, %v), want (empty, nil)", items, err)
	}

	// Non-directory root wraps source.ErrRoot.
	fileRoot := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(fileRoot, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New("workers", fileRoot, true).List(context.Background()); !errors.Is(err, source.ErrRoot) {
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
	if _, err := New("workers", lockedRoot, true).List(context.Background()); !errors.Is(err, source.ErrRoot) {
		t.Errorf("List(lockedRoot) err = %v, want errors.Is(source.ErrRoot)", err)
	}

	// Unreadable subfolder below readable root does NOT wrap source.ErrRoot.
	drop := t.TempDir()
	badDir := filepath.Join(drop, "bad")
	if err := os.Mkdir(badDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(badDir, 0o700) })
	if err := os.Chmod(badDir, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := New("workers", drop, true).List(context.Background()); err == nil || errors.Is(err, source.ErrRoot) {
		t.Errorf("List(unreadable subdir) err = %v, want non-nil without source.ErrRoot", err)
	}
}

func TestFolderProjectAndCwdLimit(t *testing.T) {
	ctx := context.Background()
	src := New("runs", "", true)
	it := source.Item{ID: core.SessionID{Source: "runs", Native: "j"}, Files: []source.File{{Rel: "j.jsonl"}}}

	cases := []struct {
		name     string
		header   string
		wantRoom string
		wantErr  bool
	}{
		{
			name:     "folder_only",
			header:   `{"type":"session","version":1,"engine":"e","folder":"acme/app","cwd":"/w"}`,
			wantRoom: "acme/app",
		},
		{
			name:     "project_only",
			header:   `{"type":"session","version":1,"engine":"e","project":"acme/old","cwd":"/w"}`,
			wantRoom: "acme/old",
		},
		{
			name:     "both_folder_wins",
			header:   `{"type":"session","version":1,"engine":"e","folder":"acme/new","project":"acme/old","cwd":"/w"}`,
			wantRoom: "acme/new",
		},
		{
			name:     "empty_folder_falls_back_to_project",
			header:   `{"type":"session","version":1,"engine":"e","folder":"","project":"acme/old","cwd":"/w"}`,
			wantRoom: "acme/old",
		},
		{
			name:     "folder_with_empty_project",
			header:   `{"type":"session","version":1,"engine":"e","folder":"acme/new","project":"","cwd":"/w"}`,
			wantRoom: "acme/new",
		},
		{
			name:     "neither_leaves_room_empty",
			header:   `{"type":"session","version":1,"engine":"e","cwd":"/w/sub"}`,
			wantRoom: "",
		},
		{
			name:     "both_empty_leaves_room_empty",
			header:   `{"type":"session","version":1,"engine":"e","folder":"","project":"","cwd":"/w/sub"}`,
			wantRoom: "",
		},
		{
			name:     "folder_capped_at_200",
			header:   `{"type":"session","version":1,"engine":"e","folder":"` + strings.Repeat("f", 250) + `","cwd":"/w"}`,
			wantRoom: strings.Repeat("f", 200),
		},
		{
			name:    "invalid_folder_chars",
			header:  `{"type":"session","version":1,"engine":"e","folder":"a b","cwd":"/w"}`,
			wantErr: true,
		},
		{
			name:     "cwd_4096_accepted",
			header:   `{"type":"session","version":1,"engine":"e","cwd":"/` + strings.Repeat("a", 4095) + `"}`,
			wantRoom: "",
		},
		{
			name:    "cwd_4097_rejected",
			header:  `{"type":"session","version":1,"engine":"e","cwd":"/` + strings.Repeat("a", 4096) + `"}`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"j.jsonl": tc.header + "\n"}
			sessions, err := src.Parse(ctx, it, memOpener(files))
			_, placement, cerr := src.Cwds(ctx, it, memOpener(files))
			if cerr != nil {
				t.Fatalf("Cwds() err = %v", cerr)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Parse() succeeded, want error")
				}
				if placement != source.Unplaced {
					t.Errorf("Cwds() placement = %v, want Unplaced", placement)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse() err = %v", err)
			}
			if placement != source.Placed {
				t.Errorf("Cwds() placement = %v, want Placed", placement)
			}
			if len(sessions) != 1 || sessions[0].Room != tc.wantRoom {
				t.Errorf("Room = %q, want %q", sessions[0].Room, tc.wantRoom)
			}
		})
	}
}

func TestAttendedMatrixAndInvalid(t *testing.T) {
	ctx := context.Background()
	it := source.Item{ID: core.SessionID{Source: "runs", Native: "j"}, Files: []source.File{{Rel: "j.jsonl"}}}

	cases := []struct {
		name           string
		sourceUnattend bool
		field          string
		wantUnattend   bool
		wantKind       core.Kind
	}{
		{"unattended_src_true", true, `,"attended":true`, true, core.KindJob},
		{"unattended_src_false", true, `,"attended":false`, true, core.KindJob},
		{"unattended_src_missing", true, ``, true, core.KindJob},
		{"unattended_src_null", true, `,"attended":null`, true, core.KindJob},
		{"attended_src_true", false, `,"attended":true`, false, core.KindConversation},
		{"attended_src_false", false, `,"attended":false`, true, core.KindJob},
		{"attended_src_missing", false, ``, false, core.KindJob},
		{"attended_src_null", false, `,"attended":null`, false, core.KindJob},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := New("runs", "", tc.sourceUnattend)
			body := `{"type":"session","version":1,"engine":"e","cwd":"/w"` + tc.field + "}\n"
			sessions, err := src.Parse(ctx, it, memOpener(map[string]string{"j.jsonl": body}))
			if err != nil {
				t.Fatalf("Parse() err = %v", err)
			}
			s := sessions[0]
			if s.Worker != tc.wantUnattend || s.Kind != tc.wantKind {
				t.Errorf("got (Worker=%v, Kind=%q), want (Worker=%v, Kind=%q)", s.Worker, s.Kind, tc.wantUnattend, tc.wantKind)
			}
		})
	}

	src := New("runs", "", false)
	for _, bad := range []string{`"true"`, `1`, `0`, `{}`, `[]`} {
		body := `{"type":"session","version":1,"engine":"e","cwd":"/w","attended":` + bad + "}\n"
		if _, err := src.Parse(ctx, it, memOpener(map[string]string{"j.jsonl": body})); err == nil {
			t.Errorf("Parse(attended=%s) succeeded, want error", bad)
		}
		if _, placement, err := src.Cwds(ctx, it, memOpener(map[string]string{"j.jsonl": body})); err != nil || placement != source.Unplaced {
			t.Errorf("Cwds(attended=%s) = (%v, %v), want (Unplaced, nil)", bad, placement, err)
		}
	}
}

func TestParentValidationAndTurnFields(t *testing.T) {
	ctx := context.Background()
	src := New("runs", "", false)
	it := source.Item{ID: core.SessionID{Source: "runs", Native: "j"}, Files: []source.File{{Rel: "j.jsonl"}}}

	maxParent := "claude:" + strings.Repeat("a", 300-len("claude:"))
	overParent := "claude:" + strings.Repeat("a", 301-len("claude:"))
	cases := []struct {
		name       string
		parentJSON string
		wantParent string
	}{
		{"valid_id", `"claude:0b7e2c14"`, "claude:0b7e2c14"},
		{"exactly_300", `"` + maxParent + `"`, maxParent},
		{"over_300_ignored", `"` + overParent + `"`, ""},
		{"no_colon_ignored", `"0b7e2c14"`, ""},
		{"slash_ignored", `"claude:a/b"`, ""},
		{"space_ignored", `"claude:a b"`, ""},
		{"empty_ignored", `""`, ""},
		{"null_ignored", `null`, ""},
		{"number_ignored", `123`, ""},
		{"object_ignored", `{"id":"claude:1"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"type":"session","version":1,"engine":"e","cwd":"/w","kind":"subagent","parent":` + tc.parentJSON + "}\n" +
				`{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"hello","parent":123,"attended":"yes"}` + "\n"
			sessions, err := src.Parse(ctx, it, memOpener(map[string]string{"j.jsonl": body}))
			if err != nil {
				t.Fatalf("Parse() err = %v", err)
			}
			s := sessions[0]
			if s.Parent != tc.wantParent {
				t.Errorf("Parent = %q, want %q", s.Parent, tc.wantParent)
			}
			if s.Kind != core.KindJob {
				t.Errorf("Kind = %q, want job (file kind must be ignored)", s.Kind)
			}
			if s.Skipped != 0 || len(s.Turns) != 1 {
				t.Errorf("turn with parent/attended skipped: Skipped=%d len(Turns)=%d, want 0 and 1", s.Skipped, len(s.Turns))
			}
		})
	}
}

func TestParseLegacyHarnessRole(t *testing.T) {
	src := New("runs", "", false)
	it := source.Item{ID: core.SessionID{Source: "runs", Native: "legacy"}, Files: []source.File{{Rel: "legacy.jsonl"}}}
	body := strings.Join([]string{
		`{"type":"session","version":1,"engine":"e","cwd":"/w","started":"2026-04-01T10:00:00Z"}`,
		`{"type":"turn","time":"2026-04-01T10:00:01Z","role":"harness","text":"old notice"}`,
		`{"type":"turn","time":"2026-04-01T10:00:02Z","role":"system","text":"new notice"}`,
		`{"type":"turn","time":"2026-04-01T10:00:03Z","role":"alien","text":"skip me"}`,
	}, "\n") + "\n"

	sessions, err := src.Parse(context.Background(), it, memOpener(map[string]string{"legacy.jsonl": body}))
	if err != nil {
		t.Fatalf("Parse() err = %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("len(sessions) = %d, want 1", len(sessions))
	}
	s := sessions[0]
	if s.Skipped != 1 {
		t.Errorf("Skipped = %d, want 1", s.Skipped)
	}
	if len(s.Turns) != 2 {
		t.Fatalf("len(Turns) = %d, want 2: %+v", len(s.Turns), s.Turns)
	}
	if s.Turns[0].Role != core.RoleSystem || s.Turns[0].Seq != 1 || s.Turns[0].Text != "old notice" {
		t.Errorf("turn 0 = %+v, want Role=system Seq=1", s.Turns[0])
	}
	if s.Turns[1].Role != core.RoleSystem || s.Turns[1].Seq != 2 || s.Turns[1].Text != "new notice" {
		t.Errorf("turn 1 = %+v, want Role=system Seq=2", s.Turns[1])
	}
}
