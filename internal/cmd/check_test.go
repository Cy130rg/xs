package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"xs/internal/core"
)

func TestCheckGoodAndLegacy(t *testing.T) {
	dir := t.TempDir()
	// Point all XDG/HOME dirs at nonexistent paths to prove no settings/index/lock/writes are needed.
	t.Setenv("HOME", filepath.Join(dir, "no-home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "no-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "no-data"))

	good := filepath.Join(dir, "good.jsonl")
	body := strings.Join([]string{
		`{"type":"session","version":1,"engine":"example-engine","folder":"acme/app","cwd":"/workspace/app","started":"2026-04-01T10:00:00Z"}`,
		`{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"hello"}`,
		`{"type":"turn","time":"2026-04-01T10:00:02Z","role":"harness","text":"old role"}`,
		`{"type":"turn","time":"2026-04-01T10:00:03Z","role":"assistant","text":"reply"}`,
		`{"type":"end","time":"2026-04-01T10:00:04Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(good, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := Check(context.Background(), IO{Out: &out, Err: &errBuf}, []string{good})
	if code != ExitOK {
		t.Fatalf("code = %d, want 0 (out=%q err=%q)", code, out.String(), errBuf.String())
	}
	if out.String() != "Nothing wrong. Lines: 5, turns: 3.\n" {
		t.Errorf("stdout = %q, want exact summary", out.String())
	}
	if errBuf.Len() != 0 {
		t.Errorf("stderr = %q, want empty", errBuf.String())
	}
	if strings.Contains(out.String(), core.Notice) {
		t.Errorf("output unexpectedly contains notice: %q", out.String())
	}
	for _, absent := range []string{"no-home", "no-config", "no-data"} {
		if _, err := os.Stat(filepath.Join(dir, absent)); !os.IsNotExist(err) {
			t.Errorf("xs check created %s (err=%v)", absent, err)
		}
	}
}

func TestCheckCapAndOverflow(t *testing.T) {
	hdr := `{"type":"session","version":1,"engine":"e","cwd":"/w"}` + "\n"
	turn := `{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"ok"}` + "\n"

	cases := []struct {
		name     string
		broken   int
		wantMore string
	}{
		{"twenty_no_more", 20, ""},
		{"twenty_one_one_more", 21, "and 1 more.\n"},
		{"fifty_thirty_more", 50, "and 30 more.\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "many.jsonl")
			var b strings.Builder
			b.WriteString(hdr)
			b.WriteString(turn)
			for i := 0; i < tc.broken; i++ {
				b.WriteString(`{"type":"turn","role":"quuxflorb","text":"847291"}` + "\n")
			}
			if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errBuf bytes.Buffer
			code := Check(context.Background(), IO{Out: &out, Err: &errBuf}, []string{p})
			if code != ExitFail {
				t.Fatalf("code = %d, want 1", code)
			}
			if errBuf.Len() != 0 {
				t.Errorf("stderr = %q, want empty", errBuf.String())
			}
			if strings.Contains(out.String(), "quuxflorb") || strings.Contains(out.String(), "847291") {
				t.Errorf("output leaked canary values:\n%s", out.String())
			}
			if strings.Contains(out.String(), core.Notice) {
				t.Errorf("output unexpectedly contains notice:\n%s", out.String())
			}
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if tc.wantMore == "" {
				if len(lines) != 20 || strings.Contains(out.String(), "more.") {
					t.Errorf("got %d lines, want 20 without overflow:\n%s", len(lines), out.String())
				}
			} else {
				if len(lines) != 21 || lines[20]+"\n" != tc.wantMore {
					t.Errorf("got %d lines (last=%q), want 21 ending with %q:\n%s", len(lines), lines[len(lines)-1], tc.wantMore, out.String())
				}
			}
		})
	}
}

func TestCheckUsageAndErrors(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.jsonl")
	if err := os.WriteFile(good, []byte(`{"type":"session","version":1,"engine":"e","cwd":"/w"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "pipe.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	const wantHint = `To search for the word "check": xs search check ...`

	usageCases := []struct {
		name      string
		args      []string
		wantLines int
	}{
		{"no_args", nil, 2},
		{"two_words", []string{"login", "cookie"}, 2},
		{"json_flag", []string{"--json", good}, 4},
		{"unknown_flag_ctrl", []string{"--\x1b[31mflag"}, 4},
	}
	for _, tc := range usageCases {
		t.Run("usage_"+tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := Check(context.Background(), IO{Out: &out, Err: &errBuf}, tc.args)
			if code != ExitUsage {
				t.Errorf("code = %d, want 2 (err=%q)", code, errBuf.String())
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want empty", out.String())
			}
			lines := strings.Split(strings.TrimSuffix(errBuf.String(), "\n"), "\n")
			if len(lines) != tc.wantLines || lines[len(lines)-1] != wantHint {
				t.Errorf("stderr lines = %q, want %d lines ending with %q", lines, tc.wantLines, wantHint)
			}
			if strings.ContainsRune(errBuf.String(), 0x1b) {
				t.Errorf("stderr leaked raw ESC: %q", errBuf.String())
			}
		})
	}

	t.Run("help", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if code := Check(context.Background(), IO{Out: &out, Err: &errBuf}, []string{"-h"}); code != ExitOK {
			t.Errorf("code = %d, want 0", code)
		}
		if out.Len() == 0 || errBuf.Len() != 0 {
			t.Errorf("help out=%q err=%q, want non-empty stdout and empty stderr", out.String(), errBuf.String())
		}
	})

	errCases := []struct {
		name string
		path string
	}{
		{"missing", filepath.Join(dir, "login")},
		{"symlink", link},
		{"dir", sub},
		{"fifo", fifo},
		{"control_chars", filepath.Join(dir, "bad\x1b[31m\r\u202e.jsonl")},
	}
	for _, tc := range errCases {
		t.Run("err_"+tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := Check(context.Background(), IO{Out: &out, Err: &errBuf}, []string{tc.path})
			if code != ExitFail {
				t.Errorf("code = %d, want 1", code)
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want empty", out.String())
			}
			lines := strings.Split(strings.TrimSuffix(errBuf.String(), "\n"), "\n")
			if len(lines) != 2 || lines[1] != wantHint {
				t.Errorf("stderr lines = %q, want 2 lines ending with %q", lines, wantHint)
			}
			if strings.ContainsRune(errBuf.String(), 0x1b) || strings.ContainsRune(errBuf.String(), '\r') || strings.ContainsRune(errBuf.String(), '\u202e') {
				t.Errorf("stderr leaked raw control char: %q", errBuf.String())
			}
		})
	}
}
