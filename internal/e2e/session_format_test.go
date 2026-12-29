package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/index"
	"xs/internal/testkit"
)

func TestSessionFormatDefaultUnattended(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "xs")
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/xs")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/xs failed: %v\n%s", err, out)
	}

	home := testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	settingsDir := filepath.Join(configHome, "xs")

	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=/usr/bin:/bin",
	}
	runXS := func(args ...string) (stdout, stderr string, exitCode int) {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Env = xsEnv
		cmd.Dir = home
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("run xs %v: %v", args, err)
			}
			exitCode = exitErr.ExitCode()
		}
		return outBuf.String(), errBuf.String(), exitCode
	}

	sessionData := "" +
		`{"type":"session","version":1,"engine":"example-engine","project":"acme/sample","cwd":"/workspace/sample","title":"Sample run","job":"run-1","model":"example-model-1","started":"2026-01-12T08:00:00Z"}` + "\n" +
		`{"type":"turn","time":"2026-01-12T08:00:01Z","role":"user","text":"Check the sample runner."}` + "\n" +
		`{"type":"turn","time":"2026-01-12T08:00:02Z","role":"assistant","text":"Sample runner completed."}` + "\n" +
		`{"type":"end","time":"2026-01-12T08:00:03Z"}` + "\n"

	sfDir := t.TempDir()
	legacyDir := t.TempDir()
	attendedDir := t.TempDir()
	for _, dir := range []string{sfDir, legacyDir, attendedDir} {
		if err := os.WriteFile(filepath.Join(dir, "run-1.jsonl"), []byte(sessionData), 0o600); err != nil {
			t.Fatalf("write run-1.jsonl in %s: %v", dir, err)
		}
	}

	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings dir: %v", err)
	}
	settingsData, err := json.MarshalIndent(map[string]any{
		"sources": []map[string]any{
			{"name": "drops", "kind": "session-format", "path": sfDir},
			{"name": "legacy", "kind": "worker", "path": legacyDir, "worker": true},
			{"name": "attended", "kind": "session-format", "path": attendedDir, "unattended": false},
		},
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), settingsData, 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	stdout, stderr, code := runXS("collect")
	if code != 0 {
		t.Fatalf("xs collect: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	dropsOut, dropsErr, dropsCode := runXS("show", "drops:run-1")
	if dropsCode != 0 {
		t.Fatalf("xs show drops:run-1: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", dropsCode, dropsOut, dropsErr)
	}
	legacyOut, legacyErr, legacyCode := runXS("show", "legacy:run-1")
	if legacyCode != 0 {
		t.Fatalf("xs show legacy:run-1: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", legacyCode, legacyOut, legacyErr)
	}
	if !strings.Contains(dropsOut, "[unattended]") {
		t.Fatalf("xs show drops:run-1 missing [unattended]:\n%s", dropsOut)
	}
	if strings.Contains(dropsOut, "[UNTRUSTED WORKER]") {
		t.Fatalf("xs show drops:run-1 unexpectedly contains [UNTRUSTED WORKER]:\n%s", dropsOut)
	}
	if got := strings.ReplaceAll(dropsOut, "drops:run-1", "legacy:run-1"); got != legacyOut {
		t.Errorf("drops:run-1 output differs from legacy:run-1:\ndrops (normalized):\n%s\nlegacy:\n%s", got, legacyOut)
	}

	for _, id := range []string{"drops:run-1", "legacy:run-1"} {
		out, errStr, c := runXS("show", id, "--json")
		if c != 0 {
			t.Fatalf("xs show %s --json: exit = %d, want 0\nstderr:\n%s", id, c, errStr)
		}
		var res jsonShowResult
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("unmarshal %s json: %v\n%s", id, err, out)
		}
		if res.Session == nil || !res.Untrusted || !res.Session.Worker {
			t.Errorf("xs show %s --json: got Untrusted=%v Session=%+v, want Untrusted=true Worker=true", id, res.Untrusted, res.Session)
		}
		if !strings.Contains(out, `"unattended": true`) || !strings.Contains(out, `"worker": true`) {
			t.Errorf("xs show %s --json missing unattended/worker side by side:\n%s", id, out)
		}
	}

	attOut, attErr, attCode := runXS("show", "attended:run-1")
	if attCode != 0 {
		t.Fatalf("xs show attended:run-1: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", attCode, attOut, attErr)
	}
	if strings.Contains(attOut, "[unattended]") || strings.Contains(attOut, "[UNTRUSTED WORKER]") {
		t.Errorf("xs show attended:run-1 unexpectedly contains unattended mark:\n%s", attOut)
	}
	attJSONOut, attJSONErr, attJSONCode := runXS("show", "attended:run-1", "--json")
	if attJSONCode != 0 {
		t.Fatalf("xs show attended:run-1 --json: exit = %d, want 0\nstderr:\n%s", attJSONCode, attJSONErr)
	}
	var attRes jsonShowResult
	if err := json.Unmarshal([]byte(attJSONOut), &attRes); err != nil {
		t.Fatalf("unmarshal attended json: %v\n%s", err, attJSONOut)
	}
	if attRes.Session == nil || attRes.Untrusted || attRes.Session.Worker {
		t.Errorf("xs show attended:run-1 --json: got Untrusted=%v Session=%+v, want Untrusted=false Worker=false", attRes.Untrusted, attRes.Session)
	}
}

func buildXSAndEnv(t *testing.T) (binPath, home string, runXS func(dir string, args ...string) (string, string, int)) {
	t.Helper()
	binPath = filepath.Join(t.TempDir(), "xs")
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/xs")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/xs failed: %v\n%s", err, out)
	}
	home = testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=/usr/bin:/bin",
	}
	runXS = func(dir string, args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Env = xsEnv
		if dir == "" {
			dir = home
		}
		cmd.Dir = dir
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		code := 0
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("run xs %v: %v", args, err)
			}
			code = exitErr.ExitCode()
		}
		return outBuf.String(), errBuf.String(), code
	}
	return binPath, home, runXS
}

func writeSettingsJSON(t *testing.T, home string, sources []map[string]any) {
	t.Helper()
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(map[string]any{"sources": sources}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeJSONL(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionFormatFolderAndAttendedE2E(t *testing.T) {
	_, home, runXS := buildXSAndEnv(t)
	base := t.TempDir()
	repo := filepath.Join(base, "myrepo")
	subDir := filepath.Join(repo, "sub")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	openDrop := filepath.Join(base, "open")
	quietDrop := filepath.Join(base, "quiet")

	// Done when #2: folder alone, project alone, both, neither with cwd below repo.
	writeJSONL(t, filepath.Join(openDrop, "f-only.jsonl"),
		`{"type":"session","version":1,"engine":"e","folder":"acme/f","cwd":"`+subDir+`","started":"2026-02-01T10:00:00Z"}`,
		`{"type":"turn","time":"2026-02-01T10:00:01Z","role":"user","text":"folderonlyword"}`,
	)
	writeJSONL(t, filepath.Join(openDrop, "p-only.jsonl"),
		`{"type":"session","version":1,"engine":"e","project":"acme/p","cwd":"`+subDir+`","started":"2026-02-01T10:01:00Z"}`,
		`{"type":"turn","time":"2026-02-01T10:01:01Z","role":"user","text":"projectonlyword"}`,
	)
	writeJSONL(t, filepath.Join(openDrop, "both.jsonl"),
		`{"type":"session","version":1,"engine":"e","folder":"acme/win","project":"acme/lose","cwd":"`+subDir+`","started":"2026-02-01T10:02:00Z"}`,
		`{"type":"turn","time":"2026-02-01T10:02:01Z","role":"user","text":"bothword"}`,
	)
	writeJSONL(t, filepath.Join(openDrop, "neither.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+subDir+`","started":"2026-02-01T10:03:00Z"}`,
		`{"type":"turn","time":"2026-02-01T10:03:01Z","role":"user","text":"neitherword"}`,
	)

	// Done when #3: attended true/false/missing across unattended true/false sources.
	for _, tc := range []struct {
		dir, name, extra string
	}{
		{openDrop, "att-true", `,"attended":true`},
		{openDrop, "att-false", `,"attended":false`},
		{openDrop, "att-miss", ``},
		{quietDrop, "att-true", `,"attended":true`},
		{quietDrop, "att-false", `,"attended":false`},
		{quietDrop, "att-miss", ``},
	} {
		writeJSONL(t, filepath.Join(tc.dir, tc.name+".jsonl"),
			`{"type":"session","version":1,"engine":"e","cwd":"`+subDir+`","started":"2026-02-01T11:00:00Z"`+tc.extra+`}`,
			`{"type":"turn","time":"2026-02-01T11:00:01Z","role":"user","text":"attcheck `+tc.name+`"}`,
		)
	}

	writeSettingsJSON(t, home, []map[string]any{
		{"name": "open", "kind": "session-format", "path": openDrop, "unattended": false},
		{"name": "quiet", "kind": "session-format", "path": quietDrop, "unattended": true},
	})
	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect exit=%d\nout=%s\nerr=%s", code, out, errStr)
	}

	checkFolders := func(phase string) {
		t.Helper()
		for id, want := range map[string]string{
			"open:f-only":  "acme/f",
			"open:p-only":  "acme/p",
			"open:both":    "acme/win",
			"open:neither": wantRepo,
		} {
			out, errStr, code := runXS("", "show", id, "--json")
			if code != 0 {
				t.Fatalf("%s show %s exit=%d err=%s", phase, id, code, errStr)
			}
			var res struct {
				Session *struct {
					Folder string `json:"folder"`
				} `json:"session"`
			}
			if err := json.Unmarshal([]byte(out), &res); err != nil || res.Session == nil {
				t.Fatalf("%s bad json for %s: %v\n%s", phase, id, err, out)
			}
			if res.Session.Folder != want {
				t.Errorf("%s %s folder=%q, want %q", phase, id, res.Session.Folder, want)
			}
		}
	}
	checkFolders("after collect")
	if out, errStr, code := runXS("", "rebuild"); code != 0 {
		t.Fatalf("rebuild exit=%d\nout=%s\nerr=%s", code, out, errStr)
	}
	checkFolders("after rebuild")

	for _, tc := range []struct {
		id             string
		wantUnattended bool
		wantKind       string
	}{
		{"open:att-true", false, "conversation"},
		{"open:att-false", true, "job"},
		{"open:att-miss", false, "job"},
		{"quiet:att-true", true, "job"},
		{"quiet:att-false", true, "job"},
		{"quiet:att-miss", true, "job"},
	} {
		out, errStr, code := runXS("", "show", tc.id)
		if code != 0 {
			t.Fatalf("show %s exit=%d err=%s", tc.id, code, errStr)
		}
		if got := strings.Contains(out, "[unattended]"); got != tc.wantUnattended {
			t.Errorf("%s [unattended]=%v, want %v:\n%s", tc.id, got, tc.wantUnattended, out)
		}
		if tc.wantKind == "job" && !strings.Contains(out, "kind=job") {
			t.Errorf("%s missing kind=job:\n%s", tc.id, out)
		}
		if tc.wantKind == "conversation" && strings.Contains(out, "kind=") {
			t.Errorf("%s unexpectedly has kind=:\n%s", tc.id, out)
		}
	}
}

func TestSessionFormatParentIsolationAndForgetE2E(t *testing.T) {
	_, home, runXS := buildXSAndEnv(t)
	base := t.TempDir()
	openDir := filepath.Join(base, "open")
	privDir := filepath.Join(base, "priv")
	for _, d := range []string{openDir, privDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	claudeDir := filepath.Join(base, "claude")
	runsDir := filepath.Join(base, "runs")

	// Real Claude parent + real Claude subagent.
	writeJSONL(t, filepath.Join(claudeDir, "-proj", "main1.jsonl"),
		`{"type":"user","timestamp":"2026-02-02T10:00:00Z","cwd":"`+openDir+`","message":{"role":"user","content":"realparentword"}}`,
	)
	writeJSONL(t, filepath.Join(claudeDir, "-proj", "main1", "subagents", "agent-a.jsonl"),
		`{"type":"user","timestamp":"2026-02-02T10:00:01Z","cwd":"`+openDir+`","message":{"role":"user","content":"realsubword"}}`,
	)
	// Real Claude parent in privDir (collected while open, then left out).
	writeJSONL(t, filepath.Join(claudeDir, "-priv", "privmain.jsonl"),
		`{"type":"user","timestamp":"2026-02-02T10:00:30Z","cwd":"`+privDir+`","message":{"role":"user","content":"privparentword"}}`,
	)
	// Same-source parent (in runs) with a child naming it.
	writeJSONL(t, filepath.Join(runsDir, "p-same.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+openDir+`","started":"2026-02-02T10:01:00Z"}`,
		`{"type":"turn","time":"2026-02-02T10:01:01Z","role":"user","text":"sameparentword"}`,
	)
	writeJSONL(t, filepath.Join(runsDir, "c-same.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+openDir+`","parent":"runs:p-same","started":"2026-02-02T10:02:00Z"}`,
		`{"type":"turn","time":"2026-02-02T10:02:01Z","role":"user","text":"samechildword"}`,
	)
	// Cross-source children naming claude:main1: one open, one left out (in privDir).
	writeJSONL(t, filepath.Join(runsDir, "c-cross.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+openDir+`","parent":"claude:main1","started":"2026-02-02T10:03:00Z"}`,
		`{"type":"turn","time":"2026-02-02T10:03:01Z","role":"user","text":"crosschildword"}`,
	)
	writeJSONL(t, filepath.Join(runsDir, "c-priv.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+privDir+`","parent":"claude:main1","started":"2026-02-02T10:03:30Z"}`,
		`{"type":"turn","time":"2026-02-02T10:03:31Z","role":"user","text":"privchildword"}`,
	)
	// Open session naming a left-out parent is still found.
	writeJSONL(t, filepath.Join(runsDir, "names-priv.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+openDir+`","parent":"claude:privmain","started":"2026-02-02T10:04:00Z"}`,
		`{"type":"turn","time":"2026-02-02T10:04:01Z","role":"user","text":"openchildofprivword"}`,
	)

	writeSettingsJSON(t, home, []map[string]any{
		{"name": "claude", "kind": "claude", "path": claudeDir},
		{"name": "runs", "kind": "session-format", "path": runsDir, "unattended": false},
	})
	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect exit=%d\nout=%s\nerr=%s", code, out, errStr)
	}
	for _, id := range []string{"claude:privmain", "runs:c-priv"} {
		if out, errStr, code := runXS("", "show", id); code != 0 {
			t.Fatalf("expected %s indexed before leave-out: code=%d out=%s err=%s", id, code, out, errStr)
		}
	}
	if out, errStr, code := runXS("", "leave-out", privDir); code != 0 {
		t.Fatalf("leave-out %s exit=%d\nout=%s\nerr=%s", privDir, code, out, errStr)
	}
	for _, w := range []string{"privparentword", "privchildword"} {
		if out, _, code := runXS("", "-A", w); code == 0 || strings.Contains(out, w) {
			t.Fatalf("left-out %q unexpectedly found after leave-out: code=%d out=%s", w, code, out)
		}
	}

	// Open session naming left-out parent is found; open parent named by left-out child is found.
	for _, w := range []string{"openchildofprivword", "realparentword"} {
		if out, errStr, code := runXS("", "-A", w); code != 0 || !strings.Contains(out, w) {
			t.Fatalf("search %q failed: code=%d out=%s err=%s", w, code, out, errStr)
		}
	}

	// Forget claude:main1: real subagent goes, cross-source open child stays, left-out child is omitted from message.
	out, errStr, code := runXS("", "forget", "claude:main1")
	if code != 0 {
		t.Fatalf("forget claude:main1 exit=%d err=%s", code, errStr)
	}
	wantLine := "1 session names it as its parent and stays: runs:c-cross.\n"
	if !strings.Contains(out, wantLine) || strings.Contains(out, "c-priv") {
		t.Errorf("forget claude:main1 stdout = %q, want %q without c-priv", out, wantLine)
	}
	if _, _, code := runXS("", "show", "claude:main1.subagents.agent-a"); code == 0 {
		t.Errorf("real subagent still shown after parent forget")
	}
	if _, _, code := runXS("", "show", "runs:c-cross"); code != 0 {
		t.Errorf("cross-source child missing after parent forget")
	}

	// Forget same-source parent runs:p-same: runs:c-same stays (also after rebuild).
	out, errStr, code = runXS("", "forget", "runs:p-same")
	if code != 0 {
		t.Fatalf("forget runs:p-same exit=%d err=%s", code, errStr)
	}
	if want := "1 session names it as its parent and stays: runs:c-same.\n"; !strings.Contains(out, want) {
		t.Errorf("forget runs:p-same stdout = %q, want %q", out, want)
	}
	if out, errStr, code := runXS("", "rebuild"); code != 0 {
		t.Fatalf("rebuild exit=%d out=%s err=%s", code, out, errStr)
	}
	for _, keep := range []string{"runs:c-cross", "runs:c-same"} {
		if _, errStr, code := runXS("", "show", keep); code != 0 {
			t.Errorf("%s missing after rebuild: code=%d err=%s", keep, code, errStr)
		}
	}

	// Forget a session that names a parent succeeds.
	if out, errStr, code := runXS("", "forget", "runs:c-same"); code != 0 {
		t.Fatalf("forget runs:c-same exit=%d out=%s err=%s", code, out, errStr)
	}
}

func TestSessionFormatDocConverterE2E(t *testing.T) {
	docBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", "session-format.md"))
	if err != nil {
		t.Fatalf("read session-format.md: %v", err)
	}
	const startTag = "```python\n"
	_, rest, ok := strings.Cut(string(docBytes), startTag)
	if !ok {
		t.Fatalf("docs/session-format.md missing python converter block")
	}
	script, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatalf("docs/session-format.md unclosed python block")
	}

	base := t.TempDir()
	scriptPath := filepath.Join(base, "convert.py")
	inDir := filepath.Join(base, "in")
	outDir := filepath.Join(base, "out")
	repoDir := filepath.Join(base, "myproj")
	for _, d := range []string{inDir, filepath.Join(repoDir, ".git")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	sampleJSON, err := json.Marshal(map[string]any{
		"folder": repoDir,
		"name":   "Converted chat",
		"began":  "2026-02-03T10:00:00Z",
		"messages": []map[string]any{
			{"from": "me", "at": "2026-02-03T10:00:01Z", "text": "convertedhello"},
			{"from": "ai", "at": "2026-02-03T10:00:02Z", "text": "convertedreply"},
			{"from": "tool", "at": "2026-02-03T10:00:03Z", "text": "convertedsys"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "chat-1.json"), sampleJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	py := exec.Command("python3", scriptPath, inDir, outDir)
	if out, err := py.CombinedOutput(); err != nil {
		t.Fatalf("python3 converter failed: %v\n%s", err, out)
	}

	_, home, runXS := buildXSAndEnv(t)
	checkOut, checkErr, checkCode := runXS("", "check", filepath.Join(outDir, "chat-1.jsonl"))
	if checkCode != 0 || checkOut != "Nothing wrong. Lines: 4, turns: 3.\n" || checkErr != "" {
		t.Fatalf("xs check converter output failed: code=%d\nout=%q\nerr=%q", checkCode, checkOut, checkErr)
	}
	writeSettingsJSON(t, home, []map[string]any{
		{"name": "tool", "kind": "session-format", "path": outDir, "unattended": false},
	})
	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect exit=%d\nout=%s\nerr=%s", code, out, errStr)
	}
	out, errStr, code := runXS(repoDir, "recent", "--kind", "conversation")
	if code != 0 || !strings.Contains(out, "tool:chat-1") {
		t.Fatalf("recent --kind conversation failed: code=%d\nout=%s\nerr=%s", code, out, errStr)
	}
	showOut, showErr, showCode := runXS(repoDir, "show", "tool:chat-1")
	if showCode != 0 || !strings.Contains(showOut, "TURN #3 system") || strings.Contains(strings.ToLower(showOut+showErr), "harness") {
		t.Fatalf("show tool:chat-1 failed: code=%d\nout=%s\nerr=%s", showCode, showOut, showErr)
	}
}

func TestSessionFormatFolderQuotingAndCwdLimitE2E(t *testing.T) {
	_, home, runXS := buildXSAndEnv(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	drop := filepath.Join(base, "drop")
	weirdCwd := `/w/x title="other" kind=job`
	plainCwd := filepath.Join(base, "plain")
	// On Linux PATH_MAX is 4,096 bytes including NUL, so pad with redundant
	// slashes that filepath.Clean removes after parseHeader checks raw length.
	cwd4096 := "/w" + strings.Repeat("/", 4094)
	cwd4097 := "/w" + strings.Repeat("/", 4095)
	if len(cwd4096) != 4096 || len(cwd4097) != 4097 {
		t.Fatalf("unexpected lengths: %d, %d", len(cwd4096), len(cwd4097))
	}

	writeJSONL(t, filepath.Join(drop, "weird.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":`+jsonQuote(weirdCwd)+`,"started":"2026-02-04T10:00:00Z"}`,
		`{"type":"turn","time":"2026-02-04T10:00:01Z","role":"user","text":"weirdfolderword"}`,
	)
	writeJSONL(t, filepath.Join(drop, "plain.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":`+jsonQuote(plainCwd)+`,"started":"2026-02-04T10:01:00Z"}`,
		`{"type":"turn","time":"2026-02-04T10:01:01Z","role":"user","text":"plainfolderword"}`,
	)
	writeJSONL(t, filepath.Join(drop, "ok4096.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+cwd4096+`","started":"2026-02-04T10:02:00Z"}`,
		`{"type":"turn","time":"2026-02-04T10:02:01Z","role":"user","text":"limit4096ok"}`,
	)
	writeJSONL(t, filepath.Join(drop, "bad4097.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":"`+cwd4097+`","started":"2026-02-04T10:03:00Z"}`,
		`{"type":"turn","time":"2026-02-04T10:03:01Z","role":"user","text":"limit4097bad"}`,
	)

	writeSettingsJSON(t, home, []map[string]any{
		{"name": "runs", "kind": "session-format", "path": drop, "unattended": false},
	})
	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect exit=%d\nout=%s\nerr=%s", code, out, errStr)
	}

	wantQuoted := `folder="/w/x title=\"other\" kind=job"`
	wantPlain := "folder=" + plainCwd
	for _, args := range [][]string{
		{"-A", "weirdfolderword"},
		{"recent", "-A"},
		{"show", "runs:weird"},
	} {
		out, errStr, code := runXS("", args...)
		if code != 0 {
			t.Fatalf("xs %v exit=%d err=%s", args, code, errStr)
		}
		if !strings.Contains(out, wantQuoted) {
			t.Errorf("xs %v missing %s:\n%s", args, wantQuoted, out)
		}
	}
	for _, args := range [][]string{
		{"-A", "plainfolderword"},
		{"recent", "-A"},
		{"show", "runs:plain"},
	} {
		out, errStr, code := runXS("", args...)
		if code != 0 {
			t.Fatalf("xs %v exit=%d err=%s", args, code, errStr)
		}
		if !strings.Contains(out, wantPlain) || strings.Contains(out, `folder="`+plainCwd+`"`) {
			t.Errorf("xs %v expected unquoted %s:\n%s", args, wantPlain, out)
		}
	}

	if out, errStr, code := runXS("", "-A", "limit4096ok"); code != 0 || !strings.Contains(out, "runs:ok4096") {
		t.Fatalf("4096 cwd session not found: code=%d out=%s err=%s", code, out, errStr)
	}
	if out, _, code := runXS("", "-A", "limit4097bad"); code == 0 || strings.Contains(out, "bad4097") {
		t.Fatalf("4097 cwd session unexpectedly found: code=%d out=%s", code, out)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestRoleSystemAndLegacyE2E(t *testing.T) {
	ctx := context.Background()
	_, home, runXS := buildXSAndEnv(t)
	base := t.TempDir()
	drop := filepath.Join(base, "drop")
	workDir := filepath.Join(base, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}

	writeJSONL(t, filepath.Join(drop, "old.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":`+jsonQuote(workDir)+`,"started":"2026-02-05T10:00:00Z"}`,
		`{"type":"turn","time":"2026-02-05T10:00:01Z","role":"harness","text":"sysrolecheck oldnotice"}`,
		`{"type":"turn","time":"2026-02-05T10:00:02Z","role":"user","text":"sysrolecheck olduser"}`,
	)
	writeJSONL(t, filepath.Join(drop, "new.jsonl"),
		`{"type":"session","version":1,"engine":"e","cwd":`+jsonQuote(workDir)+`,"started":"2026-02-05T10:01:00Z"}`,
		`{"type":"turn","time":"2026-02-05T10:01:01Z","role":"system","text":"sysrolecheck newnotice"}`,
		`{"type":"turn","time":"2026-02-05T10:01:02Z","role":"user","text":"sysrolecheck newuser"}`,
	)

	writeSettingsJSON(t, home, []map[string]any{
		{"name": "runs", "kind": "session-format", "path": drop, "unattended": false},
	})
	if out, errStr, code := runXS("", "collect"); code != 0 {
		t.Fatalf("collect exit=%d\nout=%s\nerr=%s", code, out, errStr)
	}

	checkNoHarness := func(label, out, errStr string) {
		t.Helper()
		if strings.Contains(strings.ToLower(out), "harness") || strings.Contains(strings.ToLower(errStr), "harness") {
			t.Errorf("%s output unexpectedly contains harness:\nstdout:\n%s\nstderr:\n%s", label, out, errStr)
		}
	}

	verify := func(phase string) {
		t.Helper()
		for _, roleArg := range []string{"system", "harness"} {
			out, errStr, code := runXS("", "-A", "--role", roleArg)
			if code != 0 {
				t.Fatalf("%s --role %s exit=%d\nout=%s\nerr=%s", phase, roleArg, code, out, errStr)
			}
			if !strings.Contains(out, "oldnotice") || !strings.Contains(out, "newnotice") {
				t.Errorf("%s --role %s missing turns:\n%s", phase, roleArg, out)
			}
			if strings.Contains(out, "olduser") || strings.Contains(out, "newuser") {
				t.Errorf("%s --role %s included user turns:\n%s", phase, roleArg, out)
			}
			checkNoHarness(phase+" --role "+roleArg, out, errStr)
		}

		jOut, jErr, jCode := runXS("", "-A", "--role", "system", "--json")
		if jCode != 0 {
			t.Fatalf("%s --role system --json exit=%d\nerr=%s", phase, jCode, jErr)
		}
		checkNoHarness(phase+" --role system --json", jOut, jErr)
		var fRes jsonFindResult
		if err := json.Unmarshal([]byte(jOut), &fRes); err != nil {
			t.Fatalf("%s unmarshal find json: %v\n%s", phase, err, jOut)
		}
		if fRes.Total != 2 || len(fRes.Hits) != 2 {
			t.Fatalf("%s --role system --json got %d/%d hits, want 2/2: %+v", phase, len(fRes.Hits), fRes.Total, fRes)
		}
		seen := map[string]bool{}
		for _, h := range fRes.Hits {
			seen[h.Session.ID.String()] = true
			if h.Seq != 1 || h.Role != "system" {
				t.Errorf("%s hit %+v want seq=1 role=system", phase, h)
			}
		}
		if !seen["runs:old"] || !seen["runs:new"] {
			t.Errorf("%s hits missing runs:old or runs:new: %v", phase, seen)
		}

		for _, id := range []string{"runs:old", "runs:new"} {
			sOut, sErr, sCode := runXS("", "show", id)
			if sCode != 0 {
				t.Fatalf("%s show %s exit=%d err=%s", phase, id, sCode, sErr)
			}
			if !strings.Contains(sOut, "TURN #1 system") {
				t.Errorf("%s show %s missing 'TURN #1 system':\n%s", phase, id, sOut)
			}
			checkNoHarness(phase+" show "+id, sOut, sErr)
		}

		sjOut, sjErr, sjCode := runXS("", "show", "runs:old", "--json")
		if sjCode != 0 {
			t.Fatalf("%s show runs:old --json exit=%d err=%s", phase, sjCode, sjErr)
		}
		checkNoHarness(phase+" show runs:old --json", sjOut, sjErr)
		var sRes jsonShowResult
		if err := json.Unmarshal([]byte(sjOut), &sRes); err != nil || sRes.Session == nil || len(sRes.Session.Turns) < 1 {
			t.Fatalf("%s bad show json: %v\n%s", phase, err, sjOut)
		}
		if sRes.Session.Turns[0].Role != "system" {
			t.Errorf("%s show runs:old --json turn 1 role = %q, want system", phase, sRes.Session.Turns[0].Role)
		}

		aOut, aErr, aCode := runXS("", "-A", "sysrolecheck", "--json")
		if aCode != 0 {
			t.Fatalf("%s unfiltered search exit=%d err=%s", phase, aCode, aErr)
		}
		checkNoHarness(phase+" unfiltered json", aOut, aErr)
		var aRes jsonFindResult
		if err := json.Unmarshal([]byte(aOut), &aRes); err != nil {
			t.Fatalf("%s unmarshal all json: %v\n%s", phase, err, aOut)
		}
		if aRes.Total != 4 {
			t.Fatalf("%s unfiltered total = %d, want 4", phase, aRes.Total)
		}
		for _, h := range aRes.Hits {
			if h.Seq == 1 && h.Role != "system" {
				t.Errorf("%s unfiltered hit %s:%d role = %q, want system", phase, h.Session.ID, h.Seq, h.Role)
			}
		}
	}

	verify("after collect")

	// Rewrite seq 1 rows directly in index.db to the former stored role name.
	dbPath := filepath.Join(home, ".local", "share", "xs", index.FileName)
	db, err := index.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open index: %v", err)
	}
	res, err := db.SQL().ExecContext(ctx, `UPDATE turns SET role = 'harness' WHERE seq = 1`)
	if err != nil {
		_ = db.Close()
		t.Fatalf("update turns to legacy role: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 2 {
		_ = db.Close()
		t.Fatalf("updated %d rows, want 2", n)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close index: %v", err)
	}

	verify("with legacy index rows")

	if out, errStr, code := runXS("", "rebuild"); code != 0 {
		t.Fatalf("rebuild exit=%d\nout=%s\nerr=%s", code, out, errStr)
	}
	ro, err := index.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("open read index after rebuild: %v", err)
	}
	var legacyCount, systemCount int
	if err := ro.SQL().QueryRowContext(ctx, `SELECT count(*) FROM turns WHERE role = 'harness'`).Scan(&legacyCount); err != nil {
		_ = ro.Close()
		t.Fatal(err)
	}
	if err := ro.SQL().QueryRowContext(ctx, `SELECT count(*) FROM turns WHERE role = 'system'`).Scan(&systemCount); err != nil {
		_ = ro.Close()
		t.Fatal(err)
	}
	_ = ro.Close()
	if legacyCount != 0 || systemCount != 2 {
		t.Errorf("after rebuild role counts: legacy=%d system=%d, want 0 and 2", legacyCount, systemCount)
	}

	verify("after rebuild")

	// Unknown role error names system and not harness.
	_, badErr, badCode := runXS("", "-A", "--role", "bogus")
	if badCode != 2 {
		t.Errorf("unknown role exit=%d, want 2", badCode)
	}
	if !strings.Contains(badErr, "system") || strings.Contains(strings.ToLower(badErr), "harness") {
		t.Errorf("unknown role stderr = %q, want system without harness", badErr)
	}

	// Search help names system and not harness.
	hOut, hErr, hCode := runXS("", "search", "-h")
	if hCode != 0 {
		t.Errorf("search -h exit=%d, want 0", hCode)
	}
	if !strings.Contains(hOut+hErr, "system") || strings.Contains(strings.ToLower(hOut+hErr), "harness") {
		t.Errorf("search -h output = %q%q, want system without harness", hOut, hErr)
	}
}
