package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"xs/internal/testkit"
)

type jsonSessionID struct {
	Source string `json:"source"`
	Native string `json:"native"`
}

func (id jsonSessionID) String() string {
	if id.Source == "" && id.Native == "" {
		return ""
	}
	return id.Source + ":" + id.Native
}

type jsonSessionSummary struct {
	ID        jsonSessionID `json:"id"`
	Engine    string        `json:"engine"`
	Room      string        `json:"folder"`
	Worker    bool          `json:"worker"`
	Untrusted bool          `json:"untrusted"`
}

type jsonHit struct {
	Session   jsonSessionSummary `json:"session"`
	Seq       int                `json:"seq"`
	Role      string             `json:"role"`
	Snippet   string             `json:"snippet"`
	Untrusted bool               `json:"untrusted"`
}

type jsonFindResult struct {
	Notice    string    `json:"notice"`
	Hits      []jsonHit `json:"hits"`
	Total     int       `json:"total"`
	Elsewhere int       `json:"elsewhere"`
}

type jsonTurn struct {
	Seq  int    `json:"seq"`
	Role string `json:"role"`
	Text string `json:"text"`
}

type jsonSession struct {
	ID     jsonSessionID `json:"id"`
	Worker bool          `json:"worker"`
	Turns  []jsonTurn    `json:"turns"`
}

type jsonShowResult struct {
	Notice    string       `json:"notice"`
	Session   *jsonSession `json:"session"`
	Untrusted bool         `json:"untrusted"`
}

func checkFakeSystemctl(t *testing.T, want string) {
	t.Helper()
	got, err := exec.LookPath("systemctl")
	if err != nil {
		t.Fatalf("exec.LookPath(systemctl) failed: %v (want %s)", err, want)
	}
	if got != want {
		t.Fatalf("exec.LookPath(systemctl) = %q, want %q", got, want)
	}
}

func TestFirstHit(t *testing.T) {
	// Build ./cmd/xs before testkit.Env changes HOME and before PATH changes.
	binPath := filepath.Join(t.TempDir(), "xs")
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/xs")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/xs failed: %v\n%s", err, out)
	}
	t.Logf("built xs binary at %s", binPath)

	// Install a made-up systemctl script in its own PATH folder.
	fakeBinDir := t.TempDir()
	systemctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	quotedLog := "'" + strings.ReplaceAll(systemctlLog, "'", `'\''`) + "'"
	fakeSystemctl := filepath.Join(fakeBinDir, "systemctl")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quotedLog + "\nexit 0\n"
	if err := os.WriteFile(fakeSystemctl, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake systemctl: %v", err)
	}

	home := testkit.Env(t)
	configHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	settingsDir := filepath.Join(configHome, "xs")
	dataDir := filepath.Join(dataHome, "xs")

	t.Setenv("PATH", fakeBinDir)
	checkFakeSystemctl(t, fakeSystemctl)
	t.Logf("verified fake systemctl at %s", fakeSystemctl)

	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=" + fakeBinDir,
	}
	runXS := func(stdin string, args ...string) (stdout, stderr string, exitCode int) {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Env = xsEnv
		cmd.Dir = home
		if stdin != "" {
			cmd.Stdin = testkit.Terminal(t, stdin)
		}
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

	// Prepare transcripts, a worker drop folder, a known-format key, and a secret file.
	claudeDir := testkit.Transcripts(t)
	betaFile := filepath.Join(claudeDir, "-workspace-beta", "sess-beta-1.jsonl")
	madeUpKey := "ghp_MadeUpKeyForFirstHitTest0123456789"
	keyLine := `{"type":"user","sessionId":"sess-beta-1","timestamp":"2026-01-11T12:00:05Z","cwd":"/workspace/beta","gitBranch":"dev","message":{"role":"user","content":"Check token ` + madeUpKey + ` in beta config."}}` + "\n"
	appendFile(t, betaFile, keyLine)

	madeUpPassword := "madeup-secret-passphrase-98765"
	secretFile := filepath.Join(t.TempDir(), "secrets.env")
	if err := os.WriteFile(secretFile, []byte("TEST_PASSWORD="+madeUpPassword+"\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	dropDir := t.TempDir()
	workerLines := "" +
		`{"type":"session","version":1,"engine":"example-engine","project":"acme/widgets","cwd":"/workspace/widgets","title":"Widget build check","job":"job-1","model":"example-model-1","started":"2026-01-12T08:00:00Z"}` + "\n" +
		`{"type":"turn","time":"2026-01-12T08:00:01Z","role":"user","text":"Check the build pipeline with ` + madeUpPassword + `."}` + "\n" +
		`{"type":"turn","time":"2026-01-12T08:00:02Z","role":"assistant","text":"The widget build pipeline quartzlantern succeeded."}` + "\n" +
		`{"type":"end","time":"2026-01-12T08:00:03Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(dropDir, "job-1.jsonl"), []byte(workerLines), 0o600); err != nil {
		t.Fatalf("write worker session: %v", err)
	}

	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings dir: %v", err)
	}
	settingsData, err := json.MarshalIndent(map[string]any{
		"secret_files": []string{secretFile},
		"sources": []map[string]any{
			{"name": "claude", "kind": "claude", "path": claudeDir, "worker": false},
			{"name": "workers", "kind": "worker", "path": dropDir, "worker": true},
		},
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), settingsData, 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	unitDir := filepath.Join(configHome, "systemd", "user")
	checkProbeOnly := func(label string) {
		t.Helper()
		logBytes, err := os.ReadFile(systemctlLog)
		if err != nil {
			t.Fatalf("%s: read systemctl log: %v", label, err)
		}
		lines := strings.Split(strings.TrimSuffix(string(logBytes), "\n"), "\n")
		if len(lines) == 0 || lines[0] == "" {
			t.Fatalf("%s: expected at least one systemctl probe call, got %q", label, string(logBytes))
		}
		for _, line := range lines {
			if line != "--user show --property=Version" {
				t.Fatalf("%s: unexpected systemctl call %q in %q", label, line, string(logBytes))
			}
		}
		for _, unit := range []string{"xs-collect.service", "xs-collect.timer"} {
			p := filepath.Join(unitDir, unit)
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: expected %s not to exist, got err=%v", label, p, err)
			}
		}
	}

	// Step A: xs setup with "no", then with "yes".
	stdout, stderr, code := runXS("no\n", "setup")
	t.Logf("setup no: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	if code != 1 {
		t.Fatalf("xs setup (no): exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("xs setup (no): expected data folder %s not to exist, got err=%v", dataDir, err)
	}
	checkProbeOnly("xs setup (no)")

	// A "yes" through a pipe is not a person's: nothing is copied.
	piped := exec.Command(binPath, "setup")
	piped.Env, piped.Dir, piped.Stdin = xsEnv, home, strings.NewReader("yes\n")
	if out, err := piped.Output(); err == nil || !strings.Contains(string(out), "- send nothing over the network") || !strings.Contains(string(out), "A person has to run xs setup in a terminal") {
		t.Fatalf("xs setup (piped yes): err=%v stdout:\n%s", err, out)
	}
	if _, err := os.Lstat(dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("xs setup (piped yes): expected data folder %s not to exist, got err=%v", dataDir, err)
	}
	checkProbeOnly("xs setup (piped yes)")

	stdout, stderr, code = runXS("yes\n", "setup")
	t.Logf("setup yes: exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs setup (yes): exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	setupOut, _, ok := strings.Cut(stdout, "\n\nOne step is left: tell your AI about xs.")
	if !ok {
		t.Fatalf("xs setup (yes): the lines for the AI's instructions file are missing:\n%s", stdout)
	}
	lines := strings.Split(setupOut, "\n")
	if len(lines) < 2 || lines[len(lines)-1] != "The timer is on. Try: xs WORDS -A" || !strings.HasPrefix(lines[len(lines)-2], "SESSION ") {
		t.Fatalf("xs setup (yes): expected SESSION line followed by timer line, got:\n%s", stdout)
	}
	_, recentTail, ok := strings.Cut(setupOut, "xs: Past session transcripts")
	if !ok {
		t.Fatalf("xs setup (yes): missing notice before session list:\n%s", stdout)
	}
	for _, wantID := range []string{"claude:sess-alpha-1", "claude:sess-beta-1"} {
		if !strings.Contains(recentTail, wantID) {
			t.Fatalf("xs setup (yes): trailing sessions missing %s:\n%s", wantID, recentTail)
		}
	}
	sysLogBytes, err := os.ReadFile(systemctlLog)
	if err != nil {
		t.Fatalf("read systemctl log: %v", err)
	}
	if !strings.Contains(string(sysLogBytes), "enable --now xs-collect.timer") {
		t.Fatalf("systemctl log %q missing %q", string(sysLogBytes), "enable --now xs-collect.timer")
	}
	serviceBytes, err := os.ReadFile(filepath.Join(unitDir, "xs-collect.service"))
	if err != nil {
		t.Fatalf("read xs-collect.service: %v", err)
	}
	if _, err := os.Stat(filepath.Join(unitDir, "xs-collect.timer")); err != nil {
		t.Fatalf("stat xs-collect.timer: %v", err)
	}
	var execLine string
	for _, l := range strings.Split(string(serviceBytes), "\n") {
		if strings.HasPrefix(l, "ExecStart=") {
			execLine = l
			break
		}
	}
	if !strings.Contains(execLine, binPath) || !strings.Contains(execLine, "collect") {
		t.Fatalf("xs-collect.service ExecStart line %q must name %q and collect", execLine, binPath)
	}
	t.Logf("setup yes verified: systemctl=%q service=%q", strings.TrimSpace(string(sysLogBytes)), execLine)

	// Step B: xs WORD -A and xs show ID (text and --json).
	stdout, stderr, code = runXS("", "build", "-A")
	t.Logf("search text (build -A): exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs build -A: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	alphaID := firstSessionID(t, stdout)
	if alphaID != "claude:sess-alpha-1" {
		t.Fatalf("xs build -A: first session id = %q, want claude:sess-alpha-1\nstdout:\n%s", alphaID, stdout)
	}
	if !strings.Contains(stdout, "build") {
		t.Fatalf("xs build -A: output missing word \"build\":\n%s", stdout)
	}
	if strings.Contains(stdout, "workers:job-1") {
		t.Fatalf("xs build -A: worker session unexpectedly shown without -W:\n%s", stdout)
	}

	stdout, stderr, code = runXS("", "show", alphaID)
	t.Logf("show text (%s): exit=%d stderr=%q", alphaID, code, stderr)
	if code != 0 {
		t.Fatalf("xs show %s: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", alphaID, code, stdout, stderr)
	}
	if !strings.Contains(stdout, alphaID) || !strings.Contains(stdout, "Check the build script.") {
		t.Fatalf("xs show %s: missing session id or expected turn:\n%s", alphaID, stdout)
	}

	stdout, stderr, code = runXS("", "build", "-A", "--json")
	t.Logf("search json (build -A --json): exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs build -A --json: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	var findRes jsonFindResult
	if err := json.Unmarshal([]byte(stdout), &findRes); err != nil {
		t.Fatalf("unmarshal search json: %v\n%s", err, stdout)
	}
	if findRes.Notice == "" || len(findRes.Hits) == 0 {
		t.Fatalf("xs build -A --json: expected notice and hits, got %+v", findRes)
	}
	jsonAlphaID := findRes.Hits[0].Session.ID.String()
	if jsonAlphaID != "claude:sess-alpha-1" {
		t.Fatalf("xs build -A --json: first hit session = %q, want claude:sess-alpha-1", jsonAlphaID)
	}
	for _, h := range findRes.Hits {
		if h.Session.ID.Source == "workers" || h.Session.Worker || h.Untrusted {
			t.Fatalf("xs build -A --json: worker hit unexpectedly present without -W: %+v", h)
		}
	}

	stdout, stderr, code = runXS("", "show", jsonAlphaID, "--json")
	t.Logf("show json (%s): exit=%d stderr=%q", jsonAlphaID, code, stderr)
	if code != 0 {
		t.Fatalf("xs show %s --json: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", jsonAlphaID, code, stdout, stderr)
	}
	var showRes jsonShowResult
	if err := json.Unmarshal([]byte(stdout), &showRes); err != nil {
		t.Fatalf("unmarshal show json: %v\n%s", err, stdout)
	}
	if showRes.Notice == "" || showRes.Session == nil || showRes.Session.ID.String() != jsonAlphaID {
		t.Fatalf("xs show %s --json: unexpected result %+v", jsonAlphaID, showRes)
	}
	foundTurn := false
	for _, turn := range showRes.Session.Turns {
		if strings.Contains(turn.Text, "Check the build script.") {
			foundTurn = true
			break
		}
	}
	if !foundTurn {
		t.Fatalf("xs show %s --json: expected turn not found in %+v", jsonAlphaID, showRes.Session.Turns)
	}

	// Step C: Worker session hidden without -W, shown and marked untrusted with -W.
	stdout, stderr, code = runXS("", "quartzlantern", "-A")
	t.Logf("search worker word without -W: exit=%d stderr=%q", code, stderr)
	if code != 1 {
		t.Fatalf("xs quartzlantern -A: exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	stdout, stderr, code = runXS("", "build", "-A", "-W")
	t.Logf("search text with -W: exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs build -A -W: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "workers:job-1") || !strings.Contains(stdout, "[unattended]") {
		t.Fatalf("xs build -A -W: expected worker id and unattended mark:\n%s", stdout)
	}
	if strings.Contains(stdout, "[UNTRUSTED WORKER]") {
		t.Fatalf("xs build -A -W: unexpectedly contains [UNTRUSTED WORKER]:\n%s", stdout)
	}
	if strings.Contains(stdout, "claude:sess-alpha-1") {
		t.Fatalf("xs build -A -W: non-worker session unexpectedly included:\n%s", stdout)
	}

	stdout, stderr, code = runXS("", "build", "-A", "-W", "--json")
	t.Logf("search json with -W: exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs build -A -W --json: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	var workerRes jsonFindResult
	if err := json.Unmarshal([]byte(stdout), &workerRes); err != nil {
		t.Fatalf("unmarshal worker search json: %v\n%s", err, stdout)
	}
	foundWorker := false
	for _, h := range workerRes.Hits {
		if h.Session.ID.String() == "workers:job-1" && h.Untrusted && h.Session.Worker && h.Session.Untrusted {
			foundWorker = true
			break
		}
	}
	if !foundWorker {
		t.Fatalf("xs build -A -W --json: expected untrusted workers:job-1 hit, got %+v", workerRes)
	}
	if !strings.Contains(stdout, `"unattended": true`) || !strings.Contains(stdout, `"worker": true`) {
		t.Fatalf("xs build -A -W --json: expected unattended and worker fields:\n%s", stdout)
	}

	// Step D: Append a new turn, run xs collect, and search the new word.
	newTurnLine := `{"type":"assistant","sessionId":"sess-beta-1","timestamp":"2026-01-11T12:01:00Z","cwd":"/workspace/beta","gitBranch":"dev","message":{"role":"assistant","model":"example-model-2","content":[{"type":"text","text":"Added copperfinch deployment note."}]}}` + "\n"
	appendFile(t, betaFile, newTurnLine)

	stdout, stderr, code = runXS("", "collect")
	t.Logf("collect after append: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	if code != 0 {
		t.Fatalf("xs collect: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	stdout, stderr, code = runXS("", "copperfinch", "-A")
	t.Logf("search appended word: exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs copperfinch -A: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "claude:sess-beta-1") || !strings.Contains(stdout, "copperfinch") {
		t.Fatalf("xs copperfinch -A: expected claude:sess-beta-1 hit:\n%s", stdout)
	}

	// Step E: xs leave-out DIR, then xs leave-out --undo DIR and xs collect.
	stdout, stderr, code = runXS("", "leave-out", "/workspace/beta")
	t.Logf("leave-out /workspace/beta: exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs leave-out /workspace/beta: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	stdout, stderr, code = runXS("", "copperfinch", "-A")
	t.Logf("search after leave-out: exit=%d stderr=%q", code, stderr)
	if code != 1 || strings.Contains(stdout, "claude:sess-beta-1") {
		t.Fatalf("xs copperfinch -A after leave-out: exit = %d, want 1 without claude:sess-beta-1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	stdout, stderr, code = runXS("", "leave-out", "--undo", "/workspace/beta")
	t.Logf("leave-out --undo /workspace/beta: exit=%d stderr=%q", code, stderr)
	if code != 0 {
		t.Fatalf("xs leave-out --undo /workspace/beta: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	stdout, stderr, code = runXS("", "collect")
	t.Logf("collect after undo: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	if code != 0 {
		t.Fatalf("xs collect after undo: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	stdout, stderr, code = runXS("", "copperfinch", "-A")
	t.Logf("search after undo+collect: exit=%d stderr=%q", code, stderr)
	if code != 0 || !strings.Contains(stdout, "claude:sess-beta-1") || !strings.Contains(stdout, "copperfinch") {
		t.Fatalf("xs copperfinch -A after undo+collect: exit = %d, want 0 with claude:sess-beta-1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	// Step F: xs forget ID, verify absent now, after collect, and after rebuild.
	stdout, stderr, code = runXS("", "forget", alphaID)
	t.Logf("forget %s: exit=%d stderr=%q", alphaID, code, stderr)
	if code != 0 {
		t.Fatalf("xs forget %s: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", alphaID, code, stdout, stderr)
	}
	for _, phase := range []string{"after forget", "after collect", "after rebuild"} {
		if phase == "after collect" {
			stdout, stderr, code = runXS("", "collect")
			t.Logf("collect (%s): exit=%d stdout=%q stderr=%q", phase, code, stdout, stderr)
			if code != 0 {
				t.Fatalf("xs collect %s: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", phase, code, stdout, stderr)
			}
		} else if phase == "after rebuild" {
			stdout, stderr, code = runXS("", "rebuild")
			t.Logf("rebuild (%s): exit=%d stdout=%q stderr=%q", phase, code, stdout, stderr)
			if code != 0 {
				t.Fatalf("xs rebuild %s: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", phase, code, stdout, stderr)
			}
		}
		for _, word := range []string{"script", "build"} {
			stdout, stderr, code = runXS("", word, "-A")
			t.Logf("search %q (%s): exit=%d", word, phase, code)
			if code != 1 {
				t.Fatalf("xs %s -A %s: exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", word, phase, code, stdout, stderr)
			}
		}
	}

	// Step G: Verify erased words, known key, and password are absent (including unpacked .zst),
	// and verify every directory is 0700 and every file is 0600.
	assertNoWordsInDataDir(t, dataDir, madeUpKey, madeUpPassword, "script", "README")
	assertPrivateModes(t, dataDir)
	t.Logf("verified no secrets/erased words in %s and private modes (0700 dirs, 0600 files)", dataDir)
}

func firstSessionID(t *testing.T, stdout string) string {
	t.Helper()
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "SESSION" {
			return fields[1]
		}
	}
	t.Fatalf("no SESSION line found in output:\n%s", stdout)
	return ""
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open %s for append: %v", path, err)
	}
	_, writeErr := f.WriteString(text)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("append %s: write=%v close=%v", path, writeErr, closeErr)
	}
}

func assertNoWordsInDataDir(t *testing.T, dataDir string, words ...string) {
	t.Helper()
	testkit.NoSecretIn(t, dataDir, words...)
	needles := make([][]byte, len(words))
	for i, w := range words {
		needles[i] = []byte(w)
	}
	err := filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".zst") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		dec, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		defer dec.Close()
		unpacked, err := io.ReadAll(dec)
		if err != nil {
			return err
		}
		for i, needle := range needles {
			if bytes.Contains(unpacked, needle) {
				t.Errorf("found forbidden word %q in unpacked %s", words[i], path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan unpacked .zst files in %s: %v", dataDir, err)
	}
}

func assertPrivateModes(t *testing.T, dataDir string) {
	t.Helper()
	var dirs, files int
	err := filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		mode := fi.Mode()
		switch {
		case mode&os.ModeSymlink != 0:
			t.Errorf("unexpected symlink in data dir: %s", path)
		case mode.IsDir():
			dirs++
			if perm := mode.Perm(); perm != 0o700 {
				t.Errorf("dir %s has mode %04o, want 0700", path, perm)
			}
		case mode.IsRegular():
			files++
			if perm := mode.Perm(); perm != 0o600 {
				t.Errorf("file %s has mode %04o, want 0600", path, perm)
			}
		default:
			t.Errorf("unexpected non-regular entry in data dir: %s (%v)", path, mode)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s for modes: %v", dataDir, err)
	}
	if dirs == 0 || files == 0 {
		t.Fatalf("expected non-empty data dir %s, got %d dirs and %d files", dataDir, dirs, files)
	}
}
