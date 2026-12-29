package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceAddCollectAndListE2E(t *testing.T) {
	_, home, runXS := buildXSAndEnv(t)
	settingsPath := filepath.Join(home, ".config", "xs", "settings.json")
	const fixedListSentence = "Once sources is in the file, only the sources in it count, so a tool that a later version of xs learns to read has to be added there too."
	const searchHint = `To search for the word "source": xs search source ...`

	// Done when #6: without settings file, xs source list names the three built-in sources,
	// and xs source code exits 2 with the search hint.
	lOut, lErr, lCode := runXS("", "source", "list")
	if lCode != 0 || lErr != "" {
		t.Fatalf("source list code=%d err=%q", lCode, lErr)
	}
	lLines := strings.Split(strings.TrimSuffix(lOut, "\n"), "\n")
	if len(lLines) != 3 {
		t.Fatalf("source list lines=%d, want 3:\n%s", len(lLines), lOut)
	}
	if !strings.HasPrefix(lLines[0], "claude kind=claude ") ||
		!strings.HasPrefix(lLines[1], "agy kind=agy ") ||
		!strings.HasPrefix(lLines[2], "grok kind=grok ") {
		t.Fatalf("unexpected source list lines:\n%s", lOut)
	}

	cOut, cErr, cCode := runXS("", "source", "code")
	if cCode != 2 || cOut != "" || !strings.Contains(cErr, searchHint) {
		t.Fatalf("source code: code=%d out=%q err=%q", cCode, cOut, cErr)
	}

	// Done when #5: no settings file -> collect Claude session -> source add --attended -> collect -> search.
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(home, ".claude", "projects")
	writeClaudeTurn(t, claudeDir, "-example-proj", "c1", proj, "2026-04-01T10:00:00Z", "cobaltword from claude")

	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect 1 failed: code=%d out=%s err=%s", code, out, errStr)
	}

	mkDrop := func(name, text string) string {
		t.Helper()
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeJSONL(t, filepath.Join(dir, "s1.jsonl"),
			`{"type":"session","version":1,"engine":"example-tool","cwd":`+jsonQuote(proj)+`,"started":"2026-04-01T10:05:00Z"}`,
			`{"type":"turn","time":"2026-04-01T10:05:01Z","role":"user","text":`+jsonQuote(text)+`}`,
			`{"type":"end","time":"2026-04-01T10:05:02Z"}`,
		)
		return dir
	}

	dropAtt1 := mkDrop("drop-att1", "cobaltword from chat1")
	dropUnatt := mkDrop("drop-unatt", "cobaltword from notes")
	dropAtt2 := mkDrop("drop-att2", "cobaltword from chat2")

	// First call creates settings.json with --attended at the start: prints fixed-list sentence,
	// no [unattended] guidance line.
	aOut, aErr, aCode := runXS("", "source", "add", "--attended", "chat1", dropAtt1)
	if aCode != 0 || aErr != "" {
		t.Fatalf("source add chat1: code=%d out=%q err=%q", aCode, aOut, aErr)
	}
	if !strings.Contains(aOut, settingsPath) || !strings.Contains(aOut, "xs collect") {
		t.Errorf("source add chat1 missing settings path or xs collect:\n%s", aOut)
	}
	if !strings.Contains(aOut, fixedListSentence) {
		t.Errorf("first source add missing fixed-list sentence:\n%s", aOut)
	}
	if strings.Contains(aOut, "[unattended]") {
		t.Errorf("attended source add unexpectedly mentioned [unattended]:\n%s", aOut)
	}

	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect 2 failed: code=%d out=%s err=%s", code, out, errStr)
	}

	sOut, sErr, sCode := runXS("", "-A", "cobaltword")
	if sCode != 0 {
		t.Fatalf("search 1 failed: code=%d out=%s err=%s", sCode, sOut, sErr)
	}
	if !strings.Contains(sOut, "SESSION claude:c1 ") || !strings.Contains(sOut, "SESSION chat1:s1 ") {
		t.Fatalf("search 1 missing claude or chat1:\n%s", sOut)
	}
	if strings.Contains(sOut, "[unattended]") {
		t.Fatalf("search 1 unexpectedly labelled a session [unattended]:\n%s", sOut)
	}

	// Second call without --attended: prints [unattended] guidance, does NOT print fixed-list sentence.
	aOut, aErr, aCode = runXS("", "source", "add", "notes", dropUnatt)
	if aCode != 0 || aErr != "" {
		t.Fatalf("source add notes: code=%d out=%q err=%q", aCode, aOut, aErr)
	}
	if strings.Contains(aOut, fixedListSentence) {
		t.Errorf("second source add unexpectedly printed fixed-list sentence:\n%s", aOut)
	}
	if !strings.Contains(aOut, "[unattended]") || !strings.Contains(aOut, `"unattended": false`) {
		t.Errorf("unattended source add missing guidance line:\n%s", aOut)
	}

	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect 3 failed: code=%d out=%s err=%s", code, out, errStr)
	}
	sOut, sErr, sCode = runXS("", "-A", "cobaltword")
	if sCode != 0 {
		t.Fatalf("search 2 failed: code=%d out=%s err=%s", sCode, sOut, sErr)
	}
	if !strings.Contains(sOut, "SESSION [unattended] notes:s1 ") {
		t.Fatalf("search 2 missing [unattended] on notes:s1:\n%s", sOut)
	}
	if !strings.Contains(sOut, "SESSION claude:c1 ") || !strings.Contains(sOut, "SESSION chat1:s1 ") {
		t.Fatalf("search 2 lost claude or chat1:\n%s", sOut)
	}

	// Third call with --attended at the end: same behavior as at the start.
	aOut, aErr, aCode = runXS("", "source", "add", "chat2", dropAtt2, "--attended")
	if aCode != 0 || aErr != "" {
		t.Fatalf("source add chat2: code=%d out=%q err=%q", aCode, aOut, aErr)
	}
	if strings.Contains(aOut, fixedListSentence) || strings.Contains(aOut, "[unattended]") {
		t.Errorf("source add chat2 stdout unexpected:\n%s", aOut)
	}
	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect 4 failed: code=%d out=%s err=%s", code, out, errStr)
	}
	sOut, sErr, sCode = runXS("", "-A", "cobaltword")
	if sCode != 0 {
		t.Fatalf("search 3 failed: code=%d out=%s err=%s", sCode, sOut, sErr)
	}
	if !strings.Contains(sOut, "SESSION chat2:s1 ") {
		t.Fatalf("search 3 missing attended chat2:s1:\n%s", sOut)
	}
	if strings.Contains(sOut, "SESSION [unattended] chat2:s1") {
		t.Fatalf("search 3 unexpectedly marked chat2:s1 [unattended]:\n%s", sOut)
	}
}

func TestSourceAddSymlinkAndRelativeE2E(t *testing.T) {
	_, home, runXS := buildXSAndEnv(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "settings.json")
	if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(settingsDir, "settings.json")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}

	parent := t.TempDir()
	drop := filepath.Join(parent, "rel-drop")
	if err := os.MkdirAll(drop, 0o700); err != nil {
		t.Fatal(err)
	}

	out, errStr, code := runXS(parent, "source", "add", "--attended", "reldrop", "rel-drop")
	if code != 0 || errStr != "" {
		t.Fatalf("source add rel-drop: code=%d out=%q err=%q", code, out, errStr)
	}
	lfi, err := os.Lstat(linkPath)
	if err != nil || lfi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("settings.json is no longer a symlink: err=%v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), drop) {
		t.Fatalf("expected absolute path %q in target:\n%s", drop, data)
	}
}
