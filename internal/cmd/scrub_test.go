package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/testkit"
)

type repeatByteReader byte

func (r repeatByteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r)
	}
	return len(p), nil
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

type errWriter struct{ err error }

func (e errWriter) Write([]byte) (int, error) { return 0, e.err }

func assertSingleLineErr(t *testing.T, errStr string, forbidden ...string) {
	t.Helper()
	if strings.Count(errStr, "\n") != 1 || !strings.HasSuffix(errStr, "\n") || strings.TrimSpace(errStr) == "" {
		t.Errorf("stderr = %q, want exactly one non-empty line ending in newline", errStr)
	}
	for _, s := range forbidden {
		if s != "" && strings.Contains(errStr, s) {
			t.Errorf("stderr leaked secret %q: %q", s, errStr)
		}
	}
}

func walkTree(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel != "." {
			entries = append(entries, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	sort.Strings(entries)
	return entries
}

func writeRawSettings(t *testing.T, home string, content string) string {
	t.Helper()
	p := config.SettingsFile(filepath.Join(home, ".config", "xs"))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScrubRedactsAndPreservesBytes(t *testing.T) {
	home := testkit.Env(t)
	knownKey := "sk-" + "ant-" + "api03-" + strings.Repeat("aB3_x", 5)
	fileSecret := "vault-demo-" + "value-" + "948271"
	randomToken := strings.Join([]string{"k9Xm2Qp7Wz", "4Rv8Tn1Yj5", "Hf3Lc6Bg0S", "d9Ke2Mw4Nq"}, "")
	if len(randomToken) != 40 {
		t.Fatalf("randomToken length = %d, want 40", len(randomToken))
	}

	secretFile := filepath.Join(home, "secrets.env")
	if err := os.WriteFile(secretFile, []byte("API_TOKEN="+fileSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, home, config.Config{
		DataDir:     filepath.Join(home, ".local", "share", "xs"),
		SecretFiles: []string{secretFile},
	})

	input := "header line \r\n" +
		"\tkey=" + knownKey + "   \r\n" +
		"café — file secret: " + fileSecret + "!\n" +
		"token " + randomToken + " tail"
	want := "header line \r\n" +
		"\tkey=[REDACTED:anthropic]   \r\n" +
		"café — file secret: [REDACTED:known-secret]!\n" +
		"token [REDACTED:high_entropy] tail"

	var out, errBuf bytes.Buffer
	code := Scrub(context.Background(), IO{
		In:  strings.NewReader(input),
		Out: &out,
		Err: &errBuf,
	}, nil)
	if code != ExitOK {
		t.Fatalf("Scrub() code = %d, want %d (stderr=%q)", code, ExitOK, errBuf.String())
	}
	if errBuf.Len() != 0 {
		t.Errorf("stderr = %q, want empty", errBuf.String())
	}
	if !bytes.Equal(out.Bytes(), []byte(want)) {
		t.Errorf("stdout mismatch:\ngot:  %q\nwant: %q", out.String(), want)
	}
	if strings.Contains(out.String(), core.Notice) {
		t.Errorf("stdout unexpectedly contained notice: %q", out.String())
	}
	for _, secret := range []string{knownKey, fileSecret, randomToken} {
		if strings.Contains(out.String(), secret) || strings.Contains(errBuf.String(), secret) {
			t.Errorf("secret %q leaked in output", secret)
		}
	}
}

func TestScrubCleanAndEmpty(t *testing.T) {
	home := testkit.Env(t)
	writeRawSettings(t, home, "{}")

	cases := []struct {
		name  string
		input string
	}{
		{"plain_text", "first line\r\n\tsecond line  \nthird café line"},
		{"empty_input", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := Scrub(context.Background(), IO{
				In:  strings.NewReader(tc.input),
				Out: &out,
				Err: &errBuf,
			}, nil)
			if code != ExitOK {
				t.Fatalf("Scrub() code = %d, want %d (stderr=%q)", code, ExitOK, errBuf.String())
			}
			if errBuf.Len() != 0 {
				t.Errorf("stderr = %q, want empty", errBuf.String())
			}
			if !bytes.Equal(out.Bytes(), []byte(tc.input)) {
				t.Errorf("stdout = %q, want %q", out.String(), tc.input)
			}
		})
	}
}

func TestScrubFailures(t *testing.T) {
	ctx := context.Background()
	knownKey := "sk-" + "ant-" + "api03-" + strings.Repeat("aB3_x", 5)
	fileSecret := "demo-file-" + "value-" + "883311"

	t.Run("missing_settings_file", func(t *testing.T) {
		testkit.Env(t)
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("text " + knownKey), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String(), knownKey)
	})

	t.Run("unreadable_settings_file", func(t *testing.T) {
		home := testkit.Env(t)
		p := writeRawSettings(t, home, "{}")
		if err := os.Chmod(p, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o600) })

		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("hello " + knownKey), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String(), knownKey)
	})

	t.Run("directory_as_settings_file", func(t *testing.T) {
		home := testkit.Env(t)
		p := config.SettingsFile(filepath.Join(home, ".config", "xs"))
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("hello"), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String())
	})

	t.Run("broken_symlink_settings_file", func(t *testing.T) {
		home := testkit.Env(t)
		p := config.SettingsFile(filepath.Join(home, ".config", "xs"))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "does-not-exist.json"), p); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("hello " + knownKey), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String(), knownKey)
	})

	t.Run("invalid_json_settings_file", func(t *testing.T) {
		home := testkit.Env(t)
		writeRawSettings(t, home, "{bad")
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("hello"), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String())
	})

	t.Run("missing_secret_file", func(t *testing.T) {
		home := testkit.Env(t)
		missing := filepath.Join(home, "missing.env")
		writeSettings(t, home, config.Config{
			DataDir:     filepath.Join(home, ".local", "share", "xs"),
			SecretFiles: []string{missing},
		})
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("data " + knownKey + " " + fileSecret), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String(), knownKey, fileSecret)
	})

	t.Run("unreadable_secret_file", func(t *testing.T) {
		home := testkit.Env(t)
		sf := filepath.Join(home, "locked.env")
		if err := os.WriteFile(sf, []byte("TOKEN="+fileSecret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sf, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sf, 0o600) })

		writeSettings(t, home, config.Config{
			DataDir:     filepath.Join(home, ".local", "share", "xs"),
			SecretFiles: []string{sf},
		})
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("data " + fileSecret), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String(), fileSecret)
	})

	t.Run("directory_secret_file", func(t *testing.T) {
		home := testkit.Env(t)
		sfDir := filepath.Join(home, "secret-dir")
		if err := os.MkdirAll(sfDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir:     filepath.Join(home, ".local", "share", "xs"),
			SecretFiles: []string{sfDir},
		})
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("data " + fileSecret), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String(), fileSecret)
	})

	t.Run("malformed_secret_file_no_leak", func(t *testing.T) {
		home := testkit.Env(t)
		sf := filepath.Join(home, "bad.env")
		if err := os.WriteFile(sf, []byte("TOKEN="+fileSecret+"\n"+fileSecret+" bad line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir:     filepath.Join(home, ".local", "share", "xs"),
			SecretFiles: []string{sf},
		})
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("hello"), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String(), fileSecret)
	})

	t.Run("empty_secret_file", func(t *testing.T) {
		home := testkit.Env(t)
		sf := filepath.Join(home, "empty.env")
		if err := os.WriteFile(sf, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		writeSettings(t, home, config.Config{
			DataDir:     filepath.Join(home, ".local", "share", "xs"),
			SecretFiles: []string{sf},
		})
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("hello"), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String())
	})

	t.Run("input_over_limit", func(t *testing.T) {
		home := testkit.Env(t)
		writeRawSettings(t, home, "{}")
		big := io.MultiReader(
			strings.NewReader("lead "+knownKey+" "+fileSecret+" "),
			io.LimitReader(repeatByteReader('a'), maxScrubInput),
		)
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: big, Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout len = %d, want 0", out.Len())
		}
		assertSingleLineErr(t, errBuf.String(), knownKey, fileSecret)
	})

	t.Run("stdin_read_error", func(t *testing.T) {
		home := testkit.Env(t)
		writeRawSettings(t, home, "{}")
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: errReader{err: errors.New("boom\nsecond")}, Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		assertSingleLineErr(t, errBuf.String())
	})

	t.Run("stdout_write_error", func(t *testing.T) {
		home := testkit.Env(t)
		writeRawSettings(t, home, "{}")
		var errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("ok"), Out: errWriter{err: errors.New("broken pipe")}, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("code = %d, want %d", code, ExitFail)
		}
		assertSingleLineErr(t, errBuf.String())
	})

	t.Run("nil_streams", func(t *testing.T) {
		home := testkit.Env(t)
		writeRawSettings(t, home, "{}")
		var out, errBuf bytes.Buffer
		if code := Scrub(ctx, IO{In: nil, Out: &out, Err: &errBuf}, nil); code != ExitFail {
			t.Errorf("nil In code = %d, want %d", code, ExitFail)
		}
		assertSingleLineErr(t, errBuf.String())

		errBuf.Reset()
		if code := Scrub(ctx, IO{In: strings.NewReader("x"), Out: nil, Err: &errBuf}, nil); code != ExitFail {
			t.Errorf("nil Out code = %d, want %d", code, ExitFail)
		}
		assertSingleLineErr(t, errBuf.String())
	})
}

func TestScrubUsageErrors(t *testing.T) {
	home := testkit.Env(t)
	writeRawSettings(t, home, "{}")
	for _, args := range [][]string{{"extra"}, {"--json"}, {"--"}} {
		var out, errBuf bytes.Buffer
		code := Scrub(context.Background(), IO{In: strings.NewReader("x"), Out: &out, Err: &errBuf}, args)
		if code != ExitUsage {
			t.Errorf("Scrub(%v) code = %d, want %d", args, code, ExitUsage)
		}
		if out.Len() != 0 {
			t.Errorf("Scrub(%v) stdout = %q, want empty", args, out.String())
		}
		if errBuf.String() != "Usage: xs scrub\n" {
			t.Errorf("Scrub(%v) stderr = %q, want %q", args, errBuf.String(), "Usage: xs scrub\n")
		}
		assertSingleLineErr(t, errBuf.String())
	}
	var out, errBuf bytes.Buffer
	if code := Scrub(context.Background(), IO{In: strings.NewReader("x"), Out: &out, Err: &errBuf}, []string{"-h"}); code != ExitOK {
		t.Errorf("Scrub([-h]) code = %d, want %d", code, ExitOK)
	}
	if out.Len() == 0 || errBuf.Len() != 0 {
		t.Errorf("Scrub([-h]) out=%q err=%q, want non-empty stdout and empty stderr", out.String(), errBuf.String())
	}
}

func TestScrubCreatesNoFiles(t *testing.T) {
	ctx := context.Background()

	t.Run("home_with_only_settings", func(t *testing.T) {
		home := testkit.Env(t)
		writeRawSettings(t, home, "{}")
		before := walkTree(t, home)

		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("plain text\n"), Out: &out, Err: &errBuf}, nil)
		if code != ExitOK {
			t.Fatalf("Scrub() code = %d, want %d (stderr=%q)", code, ExitOK, errBuf.String())
		}
		after := walkTree(t, home)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("home tree changed:\nbefore: %v\nafter:  %v", before, after)
		}
	})

	t.Run("empty_home", func(t *testing.T) {
		home := testkit.Env(t)
		var out, errBuf bytes.Buffer
		code := Scrub(ctx, IO{In: strings.NewReader("plain text\n"), Out: &out, Err: &errBuf}, nil)
		if code != ExitFail {
			t.Fatalf("Scrub() code = %d, want %d", code, ExitFail)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		after := walkTree(t, home)
		if len(after) != 0 {
			t.Errorf("expected empty home, got entries: %v", after)
		}
	})
}
