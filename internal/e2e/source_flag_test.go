package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"xs/internal/testkit"
)

func TestSourceFlagAndHiddenSources(t *testing.T) {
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
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings dir: %v", err)
	}
	xsEnv := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"PATH=/usr/bin:/bin",
	}
	runXS := func(dir string, args ...string) (stdout, stderr string, exitCode int) {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Env = xsEnv
		cmd.Dir = dir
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
	writeSettings := func(sources []map[string]any) {
		t.Helper()
		data, err := json.MarshalIndent(map[string]any{"sources": sources}, "", "  ")
		if err != nil {
			t.Fatalf("marshal settings: %v", err)
		}
		if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), data, 0o600); err != nil {
			t.Fatalf("write settings.json: %v", err)
		}
	}
	mkDir := func(parts ...string) string {
		t.Helper()
		p := filepath.Join(parts...)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		return p
	}
	writeSession := func(srcDir, rel, project, cwd, title string, lines ...string) {
		t.Helper()
		full := filepath.Join(srcDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		var b strings.Builder
		head, _ := json.Marshal(map[string]any{
			"type":    "session",
			"version": 1,
			"engine":  "example-engine",
			"project": project,
			"cwd":     cwd,
			"title":   title,
			"job":     rel,
			"model":   "example-model-1",
			"started": "2026-01-12T08:00:00Z",
		})
		b.Write(head)
		b.WriteByte('\n')
		for _, text := range lines {
			turn, _ := json.Marshal(map[string]any{
				"type": "turn",
				"time": "2026-01-12T08:00:01Z",
				"role": "user",
				"text": text,
			})
			b.Write(turn)
			b.WriteByte('\n')
		}
		b.WriteString(`{"type":"end","time":"2026-01-12T08:00:05Z"}` + "\n")
		if err := os.WriteFile(full, []byte(b.String()), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}

	root := t.TempDir()
	projAlpha := mkDir(root, "alpha")
	projTree := mkDir(root, "tree")
	projHiddenSub := mkDir(projTree, "only-hidden")
	projBeta := mkDir(root, "beta")
	projLeftOut := mkDir(root, "leftout")
	if err := os.WriteFile(filepath.Join(projLeftOut, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatalf("write leave-out marker: %v", err)
	}

	srcAtt := mkDir(root, "src-attended")
	srcAuto := mkDir(root, "src-auto")
	srcCI := mkDir(root, "src-ci")
	srcQuiet := mkDir(root, "src-quiet")
	srcDropped := mkDir(root, "src-dropped")

	writeSession(srcAtt, "a1.jsonl", projAlpha, projAlpha, "Note with [unattended] inside", "beacon attic")
	writeSession(srcAtt, "a2.jsonl", projAlpha, projAlpha, "Amb title 1", "other alpha")
	writeSession(srcAuto, "u1.jsonl", projAlpha, projAlpha, "Auto run", "beacon auto1")
	writeSession(srcCI, "c1.jsonl", projHiddenSub, projHiddenSub, "CI hidden sub", "beacon ci1", "beacon ci2")
	writeSession(srcCI, "c2.jsonl", projBeta, projBeta, "CI beta", "beacon ci3")
	writeSession(srcCI, "c-dup1.jsonl", projBeta, projBeta, "CI dup 1", "dupnote one")
	writeSession(srcCI, "c-dup2.jsonl", projBeta, projBeta, "CI dup 2", "dupnote two")
	writeSession(srcCI, "c-secret.jsonl", projLeftOut, projLeftOut, "CI leftout", "ghostsecretword", "beacon nevercounted")
	writeSession(srcQuiet, "q1.jsonl", projBeta, projBeta, "Quiet run", "beacon quiet1", "beacon quiet2")
	writeSession(srcDropped, "d1.jsonl", projAlpha, projAlpha, "Dropped run", "beacon dropped1")

	allFive := []map[string]any{
		{"name": "attended", "kind": "session-format", "path": srcAtt, "unattended": false, "hidden": false},
		{"name": "auto", "kind": "session-format", "path": srcAuto, "unattended": true, "hidden": false},
		{"name": "ci", "kind": "session-format", "path": srcCI, "unattended": true, "hidden": true},
		{"name": "quiet", "kind": "session-format", "path": srcQuiet, "unattended": false, "hidden": true},
		{"name": "dropped", "kind": "session-format", "path": srcDropped, "unattended": false, "hidden": false},
	}
	writeSettings(allFive)
	if out, errOut, code := runXS(home, "collect"); code != 0 {
		t.Fatalf("xs collect exit=%d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}

	// Remove "dropped" from settings: it now counts as hidden without collect/rebuild.
	four := allFive[:4]
	writeSettings(four)

	// Done when #2 & #8: plain search shows attended + auto ([unattended] only on auto),
	// quotes title containing [unattended], never prints [UNTRUSTED WORKER], and counts
	// ci, dropped, quiet in order of name.
	out, errOut, code := runXS(projAlpha, "beacon")
	if code != 0 {
		t.Fatalf("plain search exit=%d stderr=%q stdout=%q", code, errOut, out)
	}
	if strings.Contains(out, "[UNTRUSTED WORKER]") {
		t.Fatalf("plain search unexpectedly printed [UNTRUSTED WORKER]:\n%s", out)
	}
	if !strings.Contains(out, "SESSION attended:a1 ") || !strings.Contains(out, `title="Note with [unattended] inside"`) {
		t.Fatalf("attended session line missing quoted title:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "SESSION ") && strings.Contains(line, "attended:a1 ") && strings.HasPrefix(line, "SESSION [unattended] ") {
			t.Errorf("attended session unexpectedly labelled [unattended]: %q", line)
		}
	}
	if !strings.Contains(out, "SESSION [unattended] auto:u1 ") {
		t.Errorf("auto session missing [unattended] label:\n%s", out)
	}
	if strings.Contains(out, "ci:") || strings.Contains(out, "quiet:") || strings.Contains(out, "dropped:") {
		t.Errorf("hidden source leaked into plain search hits:\n%s", out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	wantLast := "xs: 6 more hits in hidden sources; add --source ci (3), --source dropped (1) or --source quiet (2)"
	if lines[len(lines)-1] != wantLast {
		t.Errorf("last line = %q, want %q\nfull output:\n%s", lines[len(lines)-1], wantLast, out)
	}

	// Plain recent shows attended + auto, with no hidden count line.
	recOut, recErr, recCode := runXS(projAlpha, "recent")
	if recCode != 0 {
		t.Fatalf("xs recent exit=%d stderr=%q", recCode, recErr)
	}
	if strings.Contains(recOut, "hidden sources") || strings.Contains(recOut, "ci:") || strings.Contains(recOut, "quiet:") || strings.Contains(recOut, "dropped:") {
		t.Errorf("xs recent leaked hidden sources or printed count:\n%s", recOut)
	}

	// Flip hidden in settings without collect/rebuild: next search changes at once.
	flipped := []map[string]any{
		{"name": "attended", "kind": "session-format", "path": srcAtt, "unattended": false, "hidden": false},
		{"name": "auto", "kind": "session-format", "path": srcAuto, "unattended": true, "hidden": true},
		{"name": "ci", "kind": "session-format", "path": srcCI, "unattended": true, "hidden": true},
		{"name": "quiet", "kind": "session-format", "path": srcQuiet, "unattended": false, "hidden": false},
	}
	writeSettings(flipped)
	flipOut, flipErr, flipCode := runXS(home, "beacon", "-A")
	if flipCode != 0 {
		t.Fatalf("flipped search exit=%d stderr=%q", flipCode, flipErr)
	}
	if strings.Contains(flipOut, "SESSION [unattended] auto:u1") || !strings.Contains(flipOut, "SESSION quiet:q1 ") {
		t.Errorf("flipped settings did not take effect immediately:\n%s", flipOut)
	}
	if !strings.Contains(flipOut, "add --source auto (1), --source ci (3) or --source dropped (1)") {
		t.Errorf("flipped hidden count wrong:\n%s", flipOut)
	}
	writeSettings(four)

	// Done when #3: for each source in hidden count, adding --source NAME gives that total
	// (without --folder, with -A, and with --folder PATH covering a hidden-only subfolder).
	type hiddenEntry struct {
		Source string `json:"source"`
		Hits   int    `json:"hits"`
	}
	type searchPayload struct {
		Total  int           `json:"total"`
		Hidden []hiddenEntry `json:"hidden"`
	}
	for _, tc := range []struct {
		name string
		dir  string
		args []string
		want []hiddenEntry
	}{
		{"no_folder", projAlpha, []string{"beacon"}, []hiddenEntry{{Source: "ci", Hits: 3}, {Source: "dropped", Hits: 1}, {Source: "quiet", Hits: 2}}},
		{"all_folders", projAlpha, []string{"beacon", "-A"}, []hiddenEntry{{Source: "ci", Hits: 3}, {Source: "dropped", Hits: 1}, {Source: "quiet", Hits: 2}}},
		{"folder_path_hidden_sub", projAlpha, []string{"beacon", "--folder", projTree}, []hiddenEntry{{Source: "ci", Hits: 2}}},
	} {
		t.Run("match_total_"+tc.name, func(t *testing.T) {
			jOut, jErr, jCode := runXS(tc.dir, append(append([]string(nil), tc.args...), "--json")...)
			if jCode != 0 && jCode != 1 {
				t.Fatalf("plain %v exit=%d stderr=%q", tc.args, jCode, jErr)
			}
			var got searchPayload
			if err := json.Unmarshal([]byte(jOut), &got); err != nil {
				t.Fatalf("unmarshal %v: %v\n%s", tc.args, err, jOut)
			}
			if !reflect.DeepEqual(got.Hidden, tc.want) {
				t.Fatalf("plain %v hidden=%+v, want %+v", tc.args, got.Hidden, tc.want)
			}
			for _, h := range got.Hidden {
				sArgs := append(append([]string(nil), tc.args...), "--source", h.Source, "--json")
				sOut, sErr, sCode := runXS(tc.dir, sArgs...)
				if sCode != 0 {
					t.Fatalf("%v exit=%d stderr=%q", sArgs, sCode, sErr)
				}
				var sg searchPayload
				if err := json.Unmarshal([]byte(sOut), &sg); err != nil {
					t.Fatalf("unmarshal %v: %v\n%s", sArgs, err, sOut)
				}
				if sg.Total != h.Hits {
					t.Errorf("%v Total=%d, want %d", sArgs, sg.Total, h.Hits)
				}
				if sg.Hidden == nil || len(sg.Hidden) != 0 {
					t.Errorf("%v Hidden=%+v, want empty non-nil", sArgs, sg.Hidden)
				}
			}
		})
	}

	// Done when #4: left-out folder in hidden source gives identical output to nonexistent word.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"plain_text", []string{"-A"}},
		{"plain_json", []string{"-A", "--json"}},
		{"source_text", []string{"--source", "ci"}},
		{"source_json", []string{"--source", "ci", "--json"}},
	} {
		t.Run("leftout_"+tc.name, func(t *testing.T) {
			gOut, gErr, gCode := runXS(home, append([]string{"ghostsecretword"}, tc.args...)...)
			nOut, nErr, nCode := runXS(home, append([]string{"nowheretokenxyz"}, tc.args...)...)
			cmpG, cmpN := gOut, nOut
			if strings.HasSuffix(tc.name, "_text") {
				cmpG = strings.Replace(gOut, "xs -A 'ghos*'", "xs -A 'WORD*'", 1)
				cmpN = strings.Replace(nOut, "xs -A 'nowh*'", "xs -A 'WORD*'", 1)
			}
			if gCode != 1 || gCode != nCode || cmpG != cmpN || gErr != nErr {
				t.Fatalf("left-out mismatch:\nghost:   (%d, %q, %q)\nnowhere: (%d, %q, %q)", gCode, gOut, gErr, nCode, nOut, nErr)
			}
		})
	}

	// Done when #5: -W returns unattended sessions (hidden or not); -W --source exits 2;
	// search --help lists -source and neither -W nor -worker.
	wOut, wErr, wCode := runXS(home, "beacon", "-W")
	if wCode != 0 {
		t.Fatalf("-W exit=%d stderr=%q", wCode, wErr)
	}
	if !strings.Contains(wOut, "auto:u1") || !strings.Contains(wOut, "ci:c1") || strings.Contains(wOut, "attended:") || strings.Contains(wOut, "quiet:") || strings.Contains(wOut, "dropped:") {
		t.Errorf("-W returned wrong sessions:\n%s", wOut)
	}
	if strings.Contains(wOut, "hidden sources") {
		t.Errorf("-W printed hidden sources count:\n%s", wOut)
	}
	for _, cmdArgs := range [][]string{
		{"search", "-W", "--source", "ci", "beacon"},
		{"recent", "-W", "--source", "ci"},
		{"show", "-W", "--source", "ci", "ci:c1"},
	} {
		if _, _, c := runXS(home, cmdArgs...); c != 2 {
			t.Errorf("%v exit=%d, want 2", cmdArgs, c)
		}
	}
	hOut, hErr, hCode := runXS(home, "search", "--help")
	helpText := hOut + hErr
	if hCode != 0 || !strings.Contains(helpText, "-source") {
		t.Errorf("search --help code=%d missing -source:\n%s", hCode, helpText)
	}
	if strings.Contains(helpText, "-W") || strings.Contains(helpText, "-worker") {
		t.Errorf("search --help unexpectedly mentions -W or -worker:\n%s", helpText)
	}

	// Done when #6: show finds hidden source session by ID and with --folder; --source filters it.
	if o, e, c := runXS(home, "show", "ci:c1"); c != 0 || !strings.Contains(o, "SESSION [unattended] ci:c1 ") {
		t.Errorf("show ci:c1 = (%d, %q, %q)", c, o, e)
	}
	if o, e, c := runXS(home, "show", "--folder", "only-hidden", "ci:c1"); c != 0 || !strings.Contains(o, "ci:c1") {
		t.Errorf("show --folder only-hidden ci:c1 = (%d, %q, %q)", c, o, e)
	}
	if _, _, c := runXS(home, "show", "--source", "attended", "ci:c1"); c != 1 {
		t.Errorf("show --source attended ci:c1 exit=%d, want 1", c)
	}
	if o, e, c := runXS(home, "show", "--source", "ci", "ci:c1"); c != 0 || !strings.Contains(o, "ci:c1") {
		t.Errorf("show --source ci ci:c1 = (%d, %q, %q)", c, o, e)
	}

	// Done when #7: unknown --source names settings sources in settings order (not "dropped").
	wantUnknownSearch := `xs: nothing found; the settings name no source "typo" (they name attended, auto, ci, quiet)`
	if o, e, c := runXS(home, "--source", "typo", "beacon"); c != 1 || !strings.Contains(o, wantUnknownSearch) {
		t.Errorf("search --source typo = (%d, %q, %q), want %q", c, o, e, wantUnknownSearch)
	}
	wantUnknownRecent := `xs: no sessions found; the settings name no source "typo" (they name attended, auto, ci, quiet)`
	if o, e, c := runXS(home, "recent", "--source", "typo"); c != 1 || !strings.Contains(o, wantUnknownRecent) {
		t.Errorf("recent --source typo = (%d, %q, %q), want %q", c, o, e, wantUnknownRecent)
	}
	// Empty --source is a usage error.
	for _, args := range [][]string{{"search", "--source=", "beacon"}, {"recent", "--source", " "}, {"show", "--source=", "ci:c1"}} {
		if _, _, c := runXS(home, args...); c != 2 {
			t.Errorf("%v exit=%d, want 2", args, c)
		}
	}

	// Empty sources list omits parenthetical.
	writeSettings([]map[string]any{})
	if o, e, c := runXS(home, "--source", "typo", "beacon"); c != 1 || !strings.Contains(o, `xs: nothing found; the settings name no source "typo"`+"\n") {
		t.Errorf("search --source typo (empty settings) = (%d, %q, %q)", c, o, e)
	}
	writeSettings(four)

	// Done when #8: --json has "unattended": true and "worker": true side by side in hits,
	// recent, show, and show candidates.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"search_hits", []string{"--source", "ci", "beacon", "--json"}},
		{"recent", []string{"recent", "--source", "ci", "--json"}},
		{"show", []string{"show", "ci:c1", "--json"}},
		{"show_candidates", []string{"show", "ci:c-dup", "--json"}},
	} {
		t.Run("json_unattended_"+tc.name, func(t *testing.T) {
			jOut, jErr, jCode := runXS(home, tc.args...)
			if tc.name == "show_candidates" {
				if jCode != 1 {
					t.Fatalf("%v exit=%d stderr=%q", tc.args, jCode, jErr)
				}
			} else if jCode != 0 {
				t.Fatalf("%v exit=%d stderr=%q", tc.args, jCode, jErr)
			}
			if !strings.Contains(jOut, `"worker": true`) || !strings.Contains(jOut, `"unattended": true`) {
				t.Errorf("%v missing worker/unattended:\n%s", tc.args, jOut)
			}
			// Ensure unattended sits immediately after worker.
			if !strings.Contains(jOut, "\"worker\": true,\n      \"unattended\": true") &&
				!strings.Contains(jOut, "\"worker\": true,\n        \"unattended\": true") &&
				!strings.Contains(jOut, "\"worker\": true,\n    \"unattended\": true") {
				t.Errorf("%v unattended not directly beside worker:\n%s", tc.args, jOut)
			}
		})
	}
}
