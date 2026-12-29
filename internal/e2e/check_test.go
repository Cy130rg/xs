package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckTrailingLineBreakAndCollectE2E(t *testing.T) {
	_, home, runXS := buildXSAndEnv(t)
	base := t.TempDir()
	drop := filepath.Join(base, "drop")
	workDir := filepath.Join(base, "work")
	if err := os.MkdirAll(drop, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}

	firstLine := `{"type":"session","version":1,"engine":"example-tool","cwd":` + jsonQuote(workDir) + `,"started":"2026-04-01T10:00:00Z"}` + "\n"
	turn1 := `{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"firstturnmarker"}` + "\n"
	turn2NoBreak := `{"type":"turn","time":"2026-04-01T10:00:02Z","role":"assistant","text":"secondturnmarker"}`
	path := filepath.Join(drop, "run.jsonl")
	if err := os.WriteFile(path, []byte(firstLine+turn1+turn2NoBreak), 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 4, 1, 10, 0, 2, 0, time.UTC)
	if err := os.Chtimes(path, t0, t0); err != nil {
		t.Fatal(err)
	}

	out, errStr, code := runXS("", "check", path)
	if code != 1 {
		t.Fatalf("xs check (no trailing break) code = %d, want 1\nout=%q\nerr=%q", code, out, errStr)
	}
	if out != "line 3: no trailing line break; xs collect waits for it.\n" {
		t.Fatalf("xs check (no trailing break) out = %q, want only line 3 missing break", out)
	}
	if errStr != "" {
		t.Errorf("xs check stderr = %q, want empty", errStr)
	}

	writeSettingsJSON(t, home, []map[string]any{
		{"name": "runs", "kind": "session-format", "path": drop, "unattended": false},
	})
	if cOut, cErr, cCode := runXS("", "collect"); cCode != 0 {
		t.Fatalf("collect 1 failed: code=%d out=%s err=%s", cCode, cOut, cErr)
	}
	if sOut, sErr, sCode := runXS("", "-A", "firstturnmarker"); sCode != 0 || !strings.Contains(sOut, "firstturnmarker") {
		t.Fatalf("expected firstturnmarker before newline: code=%d out=%s err=%s", sCode, sOut, sErr)
	}
	if sOut, _, sCode := runXS("", "-A", "secondturnmarker"); sCode == 0 || strings.Contains(sOut, "secondturnmarker") {
		t.Fatalf("did not expect secondturnmarker before newline: code=%d out=%s", sCode, sOut)
	}

	// Add the trailing line break and bump mtime.
	if err := os.WriteFile(path, []byte(firstLine+turn1+turn2NoBreak+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t1 := t0.Add(time.Minute)
	if err := os.Chtimes(path, t1, t1); err != nil {
		t.Fatal(err)
	}

	out, errStr, code = runXS("", "check", path)
	if code != 0 || out != "Nothing wrong. Lines: 3, turns: 2.\n" || errStr != "" {
		t.Fatalf("xs check (with trailing break): code=%d out=%q err=%q", code, out, errStr)
	}
	if cOut, cErr, cCode := runXS("", "collect"); cCode != 0 {
		t.Fatalf("collect 2 failed: code=%d out=%s err=%s", cCode, cOut, cErr)
	}
	if sOut, sErr, sCode := runXS("", "-A", "secondturnmarker"); sCode != 0 || !strings.Contains(sOut, "secondturnmarker") {
		t.Fatalf("expected secondturnmarker after newline: code=%d out=%s err=%s", sCode, sOut, sErr)
	}
}

func TestCheckCLIE2E(t *testing.T) {
	_, _, runXS := buildXSAndEnv(t)
	dir := t.TempDir()
	const wantHint = `To search for the word "check": xs search check ...`

	// Good file including legacy harness role passes with exit 0 and no notice.
	good := filepath.Join(dir, "good.jsonl")
	writeJSONL(t, good,
		`{"type":"session","version":1,"engine":"e","cwd":"/w","started":"2026-04-01T10:00:00Z"}`,
		`{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"hi"}`,
		`{"type":"turn","time":"2026-04-01T10:00:02Z","role":"harness","text":"old"}`,
		`{"type":"end","time":"2026-04-01T10:00:03Z"}`,
	)
	out, errStr, code := runXS("", "check", good)
	if code != 0 || out != "Nothing wrong. Lines: 4, turns: 2.\n" || errStr != "" {
		t.Fatalf("good check: code=%d out=%q err=%q", code, out, errStr)
	}

	// 50 broken lines print 20 lines and "and 30 more." without leaking values.
	many := filepath.Join(dir, "many.jsonl")
	lines := []string{
		`{"type":"session","version":1,"engine":"e","cwd":"/w"}`,
		`{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"ok"}`,
	}
	for i := 0; i < 50; i++ {
		lines = append(lines, `{"type":"turn","role":"quuxflorb","text":"847291"}`)
	}
	writeJSONL(t, many, lines...)
	out, errStr, code = runXS("", "check", many)
	if code != 1 || errStr != "" {
		t.Fatalf("many check: code=%d err=%q out=%q", code, errStr, out)
	}
	gotLines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(gotLines) != 21 || gotLines[20] != "and 30 more." {
		t.Fatalf("many check lines (%d): last=%q\n%s", len(gotLines), gotLines[len(gotLines)-1], out)
	}
	if strings.Contains(out, "quuxflorb") || strings.Contains(out, "847291") {
		t.Fatalf("many check leaked canary values:\n%s", out)
	}

	// xs check login cookie exits 2 with search hint.
	out, errStr, code = runXS("", "check", "login", "cookie")
	if code != 2 || out != "" || !strings.Contains(errStr, wantHint) {
		t.Fatalf("check login cookie: code=%d out=%q err=%q", code, out, errStr)
	}

	// Missing file with control characters exits 1 with sanitized error and search hint.
	ctrlPath := filepath.Join(dir, "no\x1b[31mfile\r.jsonl")
	out, errStr, code = runXS("", "check", ctrlPath)
	if code != 1 || out != "" || !strings.Contains(errStr, wantHint) {
		t.Fatalf("check ctrl missing: code=%d out=%q err=%q", code, out, errStr)
	}
	if strings.ContainsRune(errStr, 0x1b) || strings.ContainsRune(errStr, '\r') {
		t.Fatalf("check ctrl missing leaked raw control char: %q", errStr)
	}
}
