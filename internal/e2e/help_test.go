package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func buildXSBin(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "xs")
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/xs")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/xs failed: %v\n%s", err, out)
	}
	return binPath
}

func runBin(t *testing.T, binPath, dir string, env []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Dir = dir
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run %s %v: %v", binPath, args, err)
		}
		code = exitErr.ExitCode()
	}
	return outBuf.String(), errBuf.String(), code
}

func homeEnv(home, extraPath string) []string {
	pathVal := "/usr/bin:/bin"
	if extraPath != "" {
		pathVal = extraPath + ":" + pathVal
	}
	return []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"PATH=" + pathVal,
	}
}

func discoverHelpCommands(t *testing.T, binPath, dir string, env []string) []string {
	t.Helper()
	out, errStr, code := runBin(t, binPath, dir, env, "--help")
	if code != 0 || errStr != "" {
		t.Fatalf("xs --help: code=%d err=%q", code, errStr)
	}
	lines := strings.Split(out, "\n")
	inCommands := false
	var cmds []string
	for _, l := range lines {
		if l == "Commands:" {
			inCommands = true
			continue
		}
		if !inCommands {
			continue
		}
		if strings.TrimSpace(l) == "" {
			break
		}
		if fields := strings.Fields(l); len(fields) > 0 {
			cmds = append(cmds, fields[0])
		}
	}
	if len(cmds) == 0 {
		t.Fatalf("no commands parsed from xs --help:\n%s", out)
	}
	return cmds
}

func extractExamples(helpText string) []string {
	var examples []string
	for _, l := range strings.Split(helpText, "\n") {
		if ex, ok := strings.CutPrefix(l, "  xs "); ok {
			ex, _, _ = strings.Cut(ex, "   ")
			examples = append(examples, "xs "+strings.TrimSpace(ex))
		}
	}
	return examples
}

func setupExampleHome(t *testing.T, binPath string) (home, workHere, workMyApp string) {
	t.Helper()
	home = t.TempDir()
	workHere = filepath.Join(home, "work", "here")
	workMyApp = filepath.Join(home, "work", "my-app")
	privDir := filepath.Join(home, "private-notes")
	dropsChat := filepath.Join(home, "drops", "chat")
	settingsDir := filepath.Join(home, ".config", "xs")
	for _, d := range []string{
		filepath.Join(workHere, ".git"),
		filepath.Join(workMyApp, ".git"),
		privDir,
		dropsChat,
		settingsDir,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workHere, "notes.txt"), []byte("plain example notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(privDir, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Add(-time.Hour)
	ts := func(offsetSec int) string {
		return now.Add(time.Duration(offsetSec) * time.Second).Format(time.RFC3339)
	}

	// Valid session-format file for xs check ~/drops/chat/today.jsonl.
	writeJSONL(t, filepath.Join(dropsChat, "today.jsonl"),
		fmt.Sprintf(`{"type":"session","version":1,"engine":"example-tool","cwd":%s,"started":%s}`, jsonQuote(workHere), jsonQuote(ts(0))),
		fmt.Sprintf(`{"type":"turn","time":%s,"role":"user","text":"hello from drops"}`, jsonQuote(ts(1))),
		fmt.Sprintf(`{"type":"end","time":%s}`, jsonQuote(ts(2))),
	)

	// Claude session with 13 records so turns span seq 0..1200 (each record steps by 100).
	const mainID = "0b7e2c14-1111-4222-8333-444455556666"
	var mainLines []string
	for i := range 13 {
		text := fmt.Sprintf("step %d on login bug", i)
		switch i {
		case 0:
			text = "fix the login bug with the session cookie"
		case 4:
			text = "checking cookie OR token details"
		case 12:
			text = "confirmed the login bug fix"
		}
		mainLines = append(mainLines, fmt.Sprintf(
			`{"type":"user","sessionId":%q,"timestamp":%s,"cwd":%s,"message":{"role":"user","content":%s}}`,
			mainID, jsonQuote(ts(i)), jsonQuote(workHere), jsonQuote(text),
		))
	}
	writeJSONL(t, filepath.Join(home, ".claude", "projects", "-here", mainID+".jsonl"), mainLines...)

	// Claude session in my-app.
	writeClaudeTurn(t, filepath.Join(home, ".claude", "projects"), "-my-app", "my-app-1", workMyApp, ts(0), "login check in my-app")

	// Grok session in workHere.
	grokDir := filepath.Join(home, ".grok", "sessions", url.PathEscape(workHere), "grok-1")
	if err := os.MkdirAll(grokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	grokHistory := `{"type":"user","content":[{"type":"text","text":"<user_query>\ngrok session note\n</user_query>"}],"prompt_index":0}` + "\n"
	grokSummary := fmt.Sprintf(`{"info":{"id":"grok-1","cwd":%s},"generated_title":"Grok example","created_at":%s,"updated_at":%s}`+"\n",
		jsonQuote(workHere), jsonQuote(ts(0)), jsonQuote(ts(10)))
	if err := os.WriteFile(filepath.Join(grokDir, "chat_history.jsonl"), []byte(grokHistory), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(grokDir, "summary.json"), []byte(grokSummary), 0o600); err != nil {
		t.Fatal(err)
	}

	env := homeEnv(home, filepath.Dir(binPath))
	if out, errStr, code := runBin(t, binPath, workHere, env, "collect"); code != 0 {
		t.Fatalf("setup collect failed: code=%d out=%q err=%q", code, out, errStr)
	}
	return home, workHere, workMyApp
}

func TestHelpExamplesRunInShell(t *testing.T) {
	binPath := buildXSBin(t)
	probeHome := t.TempDir()
	probeEnv := homeEnv(probeHome, filepath.Dir(binPath))

	topOut, topErr, topCode := runBin(t, binPath, probeHome, probeEnv, "--help")
	if topCode != 0 || topErr != "" {
		t.Fatalf("xs --help: code=%d err=%q", topCode, topErr)
	}
	cmds := discoverHelpCommands(t, binPath, probeHome, probeEnv)

	type exampleCase struct {
		source string
		cmd    string
	}
	var cases []exampleCase
	for _, ex := range extractExamples(topOut) {
		cases = append(cases, exampleCase{source: "top", cmd: ex})
	}
	for _, c := range cmds {
		hOut, hErr, hCode := runBin(t, binPath, probeHome, probeEnv, "help", c)
		if hCode != 0 || hErr != "" {
			t.Fatalf("xs help %s: code=%d err=%q", c, hCode, hErr)
		}
		for _, ex := range extractExamples(hOut) {
			cases = append(cases, exampleCase{source: c, cmd: ex})
		}
	}
	if len(cases) < 30 {
		t.Fatalf("extracted only %d examples, want at least 30", len(cases))
	}

	for i, tc := range cases {
		t.Run(fmt.Sprintf("%02d_%s", i, tc.source), func(t *testing.T) {
			home, workHere, _ := setupExampleHome(t, binPath)
			sh := exec.Command("sh", "-c", tc.cmd)
			sh.Dir = workHere
			sh.Env = homeEnv(home, filepath.Dir(binPath))
			var outBuf, errBuf bytes.Buffer
			sh.Stdout = &outBuf
			sh.Stderr = &errBuf
			err := sh.Run()
			code := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("run %q: %v", tc.cmd, err)
				}
				code = exitErr.ExitCode()
			}
			needsPerson := tc.cmd == "xs setup" || strings.HasPrefix(tc.cmd, "xs forget --folder")
			if needsPerson {
				combined := strings.ToLower(outBuf.String() + errBuf.String())
				if code != 1 || !strings.Contains(combined, "a person has to run") {
					t.Errorf("%q: code=%d out=%q err=%q, want exit 1 saying a person has to run it", tc.cmd, code, outBuf.String(), errBuf.String())
				}
				return
			}
			if code != 0 {
				t.Errorf("%q (from %s): exit=%d, want 0\nstdout:\n%s\nstderr:\n%s", tc.cmd, tc.source, code, outBuf.String(), errBuf.String())
			}
		})
	}
}

type fileSnap struct {
	rel     string
	mode    fs.FileMode
	size    int64
	modTime int64
	body    []byte
}

func snapshotTree(t *testing.T, root string) []fileSnap {
	t.Helper()
	var snaps []fileSnap
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		sn := fileSnap{
			rel:     rel,
			mode:    info.Mode(),
			size:    info.Size(),
			modTime: info.ModTime().UnixNano(),
		}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sn.body = data
		}
		snaps = append(snaps, sn)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	slices.SortFunc(snaps, func(a, b fileSnap) int {
		return strings.Compare(a.rel, b.rel)
	})
	return snaps
}

func TestHelpMatchesAcrossFormsAndWritesNothing(t *testing.T) {
	binPath := buildXSBin(t)
	home := t.TempDir()
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := homeEnv(home, filepath.Dir(binPath))
	before := snapshotTree(t, home)

	// General help: xs (no args) on stderr exit 2 matches help / -h / --help on stdout exit 0.
	noOut, noErr, noCode := runBin(t, binPath, home, env)
	if noCode != 2 || noOut != "" || noErr == "" {
		t.Fatalf("xs (no args): code=%d out=%q err=%q", noCode, noOut, noErr)
	}
	for _, arg := range []string{"help", "-h", "--help"} {
		out, errStr, code := runBin(t, binPath, home, env, arg)
		if code != 0 || errStr != "" || out != noErr {
			t.Errorf("xs %s: code=%d err=%q out!=want=%v", arg, code, errStr, out != noErr)
		}
	}

	cmds := discoverHelpCommands(t, binPath, home, env)
	for _, c := range cmds {
		t.Run(c, func(t *testing.T) {
			o1, e1, c1 := runBin(t, binPath, home, env, "help", c)
			o2, e2, c2 := runBin(t, binPath, home, env, c, "--help")
			o3, e3, c3 := runBin(t, binPath, home, env, c, "-h")
			if c1 != 0 || c2 != 0 || c3 != 0 {
				t.Errorf("%s exit codes: help=%d --help=%d -h=%d, want 0", c, c1, c2, c3)
			}
			if e1 != "" || e2 != "" || e3 != "" {
				t.Errorf("%s stderr not empty: help=%q --help=%q -h=%q", c, e1, e2, e3)
			}
			if o1 == "" {
				t.Fatalf("%s help stdout is empty", c)
			}
			if o1 != o2 || o1 != o3 {
				t.Errorf("%s help outputs differ:\n--- help ---\n%s\n--- --help ---\n%s\n--- -h ---\n%s", c, o1, o2, o3)
			}
		})
	}

	// source subcommands match xs help source.
	srcHelp, srcErr, srcCode := runBin(t, binPath, home, env, "help", "source")
	if srcCode != 0 || srcErr != "" {
		t.Fatalf("xs help source: code=%d err=%q", srcCode, srcErr)
	}
	for _, args := range [][]string{
		{"help", "source", "list"},
		{"help", "source", "add"},
		{"source", "list", "--help"},
		{"source", "add", "--help"},
	} {
		out, errStr, code := runBin(t, binPath, home, env, args...)
		if code != 0 || errStr != "" || out != srcHelp {
			t.Errorf("xs %v: code=%d err=%q match=%v", args, code, errStr, out == srcHelp)
		}
	}

	after := snapshotTree(t, home)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("help commands changed home directory:\nbefore: %+v\nafter:  %+v", before, after)
	}
}

func TestHelpNeverErasesForget(t *testing.T) {
	binPath := buildXSBin(t)
	home := t.TempDir()
	workMyApp := filepath.Join(home, "work", "my-app")
	if err := os.MkdirAll(filepath.Join(workMyApp, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	const fullNative = "0b7e2c14-1111-4222-8333-444455556666"
	const fullID = "claude:" + fullNative
	const markerWord = "keepthisword"
	writeClaudeTurn(t, filepath.Join(home, ".claude", "projects"), "-my-app", fullNative, workMyApp, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), markerWord)

	env := homeEnv(home, filepath.Dir(binPath))
	if out, errStr, code := runBin(t, binPath, workMyApp, env, "collect"); code != 0 {
		t.Fatalf("collect failed: code=%d out=%q err=%q", code, out, errStr)
	}
	if out, errStr, code := runBin(t, binPath, workMyApp, env, "show", fullID); code != 0 || !strings.Contains(out, markerWord) {
		t.Fatalf("initial show failed: code=%d out=%q err=%q", code, out, errStr)
	}

	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"help_forget_id", []string{"help", "forget", fullID}, "help: give only the command: xs help forget"},
		{"help_forget_folder_yes", []string{"help", "forget", "--folder", workMyApp, "--yes"}, "help: give only the command: xs help forget"},
		{"forget_id_help", []string{"forget", fullID, "--help"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errStr, code := runBin(t, binPath, workMyApp, env, tc.args...)
			if code != 2 || out != "" || errStr == "" {
				t.Errorf("xs %v: code=%d out=%q err=%q, want exit 2, empty stdout, non-empty stderr", tc.args, code, out, errStr)
			}
			if tc.wantErr != "" && !strings.Contains(errStr, tc.wantErr) {
				t.Errorf("xs %v: stderr=%q, want substring %q", tc.args, errStr, tc.wantErr)
			}
			sOut, sErr, sCode := runBin(t, binPath, workMyApp, env, "show", fullID)
			if sCode != 0 || !strings.Contains(sOut, markerWord) {
				t.Fatalf("session disappeared after xs %v: code=%d out=%q err=%q", tc.args, sCode, sOut, sErr)
			}
			fOut, fErr, fCode := runBin(t, binPath, workMyApp, env, "-A", markerWord)
			if fCode != 0 || !strings.Contains(fOut, fullID) {
				t.Fatalf("session not searchable after xs %v: code=%d out=%q err=%q", tc.args, fCode, fOut, fErr)
			}
		})
	}
}
