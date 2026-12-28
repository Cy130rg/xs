package testkit

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TempDir returns t.TempDir() with symlinks resolved.
func TempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("resolve temp dir %s: %v", dir, err)
	}
	return resolved
}

// Env points HOME, XDG_CONFIG_HOME, and XDG_DATA_HOME into a fresh temporary
// directory for the duration of t and returns that home path.
func Env(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	return home
}

// Clock is a controllable clock safe for concurrent use in tests.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a Clock initially set to start.
func NewClock(start time.Time) *Clock {
	return &Clock{now: start}
}

// Now returns the clock's current time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Set moves the clock to t.
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// Advance moves the clock forward by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Transcripts creates a small made-up Claude Code projects folder in a temp
// directory containing two projects, a subagent, a tool result, and a trailing
// line cut off mid-record. It returns the path to the projects root directory.
func Transcripts(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	alphaDir := filepath.Join(root, "-workspace-alpha")
	subDir := filepath.Join(alphaDir, "sess-alpha-1", "subagents")
	betaDir := filepath.Join(root, "-workspace-beta")
	for _, dir := range []string{alphaDir, subDir, betaDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	alphaLines := "" +
		`{"type":"user","sessionId":"sess-alpha-1","timestamp":"2026-01-10T09:00:00Z","cwd":"/workspace/alpha","gitBranch":"main","message":{"role":"user","content":"Check the build script."}}` + "\n" +
		`{"type":"assistant","sessionId":"sess-alpha-1","timestamp":"2026-01-10T09:00:05Z","cwd":"/workspace/alpha","gitBranch":"main","message":{"role":"assistant","model":"example-model-1","content":[{"type":"tool_use","id":"tool-1","name":"shell","input":{"cmd":"ls"}}]}}` + "\n" +
		`{"type":"user","sessionId":"sess-alpha-1","timestamp":"2026-01-10T09:00:06Z","cwd":"/workspace/alpha","gitBranch":"main","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","content":"build.sh\nREADME.md","is_error":false}]}}` + "\n" +
		`{"type":"assistant","sessionId":"sess-alpha-1","timestamp":"2026-01-10T09:00:10Z","cwd":"/workspace/alpha","gitBranch":"main","message":{"role":"assistant","model":"example-model-1","content":[{"type":"text","text":"Found build.sh and README.md."}]}}` + "\n" +
		`{"type":"user","sessionId":"sess-alpha-1","timestamp":"2026-01-10T09:01:00Z","message":{"role":"user","content":"cut off mid`

	subLines := "" +
		`{"type":"user","sessionId":"sess-alpha-1","isSidechain":true,"timestamp":"2026-01-10T09:00:07Z","cwd":"/workspace/alpha","message":{"role":"user","content":"Summarize README.md."}}` + "\n" +
		`{"type":"assistant","sessionId":"sess-alpha-1","isSidechain":true,"timestamp":"2026-01-10T09:00:09Z","cwd":"/workspace/alpha","message":{"role":"assistant","model":"example-model-1","content":[{"type":"text","text":"README describes the alpha service."}]}}` + "\n"

	betaLines := "" +
		`{"type":"user","sessionId":"sess-beta-1","timestamp":"2026-01-11T12:00:00Z","cwd":"/workspace/beta","gitBranch":"dev","message":{"role":"user","content":"List open tasks."}}` + "\n" +
		`{"type":"assistant","sessionId":"sess-beta-1","timestamp":"2026-01-11T12:00:03Z","cwd":"/workspace/beta","gitBranch":"dev","message":{"role":"assistant","model":"example-model-2","content":[{"type":"text","text":"Two tasks are open in beta."}]}}` + "\n"

	files := map[string]string{
		filepath.Join(alphaDir, "sess-alpha-1.jsonl"): alphaLines,
		filepath.Join(subDir, "agent-sub1.jsonl"):     subLines,
		filepath.Join(betaDir, "sess-beta-1.jsonl"):   betaLines,
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return root
}

// NoSecretIn reads every regular file under dir, including database files, and
// fails t if any of words appears anywhere in those bytes.
func NoSecretIn(t *testing.T, dir string, words ...string) {
	t.Helper()
	if err := CheckNoSecretIn(dir, words...); err != nil {
		t.Fatal(err)
	}
}

// CheckNoSecretIn walks dir and returns an error if any regular file contains
// any byte sequence in words, or if any word is empty.
func CheckNoSecretIn(dir string, words ...string) error {
	for _, w := range words {
		if w == "" {
			return fmt.Errorf("secret word must not be empty")
		}
	}
	needles := make([][]byte, len(words))
	for i, w := range words {
		needles[i] = []byte(w)
	}

	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		for i, needle := range needles {
			if bytes.Contains(data, needle) {
				return fmt.Errorf("found secret %q in %s", words[i], path)
			}
		}
		return nil
	})
}
