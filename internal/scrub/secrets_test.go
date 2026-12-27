package scrub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/testkit"
)

func TestSecretsEscapedForms(t *testing.T) {
	secret := `tok"en\café-1234`
	j1, err := json.Marshal(secret)
	if err != nil {
		t.Fatalf("marshal level 1: %v", err)
	}
	j1ASCII := asciiEscapeJSON(j1)
	j2, err := json.Marshal(string(j1))
	if err != nil {
		t.Fatalf("marshal level 2: %v", err)
	}
	j2ASCII := asciiEscapeJSON(j2)

	cases := []struct {
		name      string
		in        string
		want      string
		validJSON bool
	}{
		{"plain", "value=" + secret + "!", "value=[REDACTED:known-secret]!", false},
		{"json_utf8", `{"s":` + string(j1) + `}`, `{"s":"[REDACTED:known-secret]"}`, true},
		{"json_ascii", `{"s":` + string(j1ASCII) + `}`, `{"s":"[REDACTED:known-secret]"}`, true},
		{"json_in_json_utf8", `{"outer":` + string(j2) + `}`, `{"outer":"\"[REDACTED:known-secret]\""}`, true},
		{"json_in_json_ascii", `{"outer":` + string(j2ASCII) + `}`, `{"outer":"\"[REDACTED:known-secret]\""}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Secrets([]byte(tc.in), []string{secret})
			if err != nil {
				t.Fatalf("Secrets() error = %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("Secrets() output mismatch (len got=%d want=%d, hasPlaceholder=%v)",
					len(got), len(tc.want), bytes.Contains(got, knownSecretRepl))
			}
			if tc.validJSON && !json.Valid(got) {
				t.Fatalf("Secrets() broke valid JSON line")
			}
			got2, err := Secrets(got, []string{secret})
			if err != nil {
				t.Fatalf("second Secrets() error = %v", err)
			}
			if !bytes.Equal(got, got2) {
				t.Fatalf("Secrets() is not idempotent")
			}
		})
	}
}

func TestSecretsLongestFirstAndBoundaries(t *testing.T) {
	short := "secret123"
	long := "secret123-extended"
	got, err := Secrets([]byte("x="+long+" y="+short), []string{short, long})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if string(got) != "x=[REDACTED:known-secret] y=[REDACTED:known-secret]" {
		t.Fatalf("Secrets() did not apply longest-first matching")
	}

	// Secret starting with 'n' must not match the 'n' of JSON \n.
	inNL := []byte(`{"t":"line1\nsecret123"}`)
	gotNL, err := Secrets(inNL, []string{"nsecret123"})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if !bytes.Equal(gotNL, inNL) {
		t.Fatalf("Secrets() matched starting inside JSON escape")
	}
	// Secret right after JSON \n must match.
	gotAfterNL, err := Secrets(inNL, []string{"secret123"})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if string(gotAfterNL) != `{"t":"line1\n[REDACTED:known-secret]"}` || !json.Valid(gotAfterNL) {
		t.Fatalf("Secrets() failed to match right after JSON escape")
	}

	// Raw secret containing a quote must not corrupt a valid JSON line.
	inQuote := []byte(`{"k":"mysecret"}`)
	gotQuote, err := Secrets(inQuote, []string{`mysecret"`})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if !bytes.Equal(gotQuote, inQuote) {
		t.Fatalf("Secrets() corrupted valid JSON structural quote")
	}

	// Escaped quote inside a valid JSON line must match.
	inEscQuote := []byte(`{"k":"mysecret\""}`)
	gotEscQuote, err := Secrets(inEscQuote, []string{`mysecret"`})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if string(gotEscQuote) != `{"k":"[REDACTED:known-secret]"}` || !json.Valid(gotEscQuote) {
		t.Fatalf("Secrets() failed to match escaped quote in JSON")
	}

	// Must not start inside a \uXXXX escape.
	inUnicode := []byte(`{"s":"\uabcd1234"}`)
	for _, s := range []string{"abcd1234", "bcd1234", "cd1234", "d1234"} {
		gotU, err := Secrets(inUnicode, []string{s})
		if err != nil {
			t.Fatalf("Secrets() error = %v", err)
		}
		if !bytes.Equal(gotU, inUnicode) || !json.Valid(gotU) {
			t.Fatalf("Secrets() matched inside \\uXXXX escape for len=%d", len(s))
		}
	}

	// Must match immediately after a \uXXXX escape.
	inAfterU := []byte(`{"url":"https://example.test/?a=1\u0026secret12345"}`)
	gotAfterU, err := Secrets(inAfterU, []string{"secret12345"})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if string(gotAfterU) != `{"url":"https://example.test/?a=1\u0026[REDACTED:known-secret]"}` || !json.Valid(gotAfterU) {
		t.Fatalf("Secrets() failed to match right after \\uXXXX escape")
	}

	// Must not end mid-\uXXXX escape.
	inSplitU := []byte(`{"s":"secret12\u00e9"}`)
	gotSplitU, err := Secrets(inSplitU, []string{`secret12\u00`})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if !bytes.Equal(gotSplitU, inSplitU) || !json.Valid(gotSplitU) {
		t.Fatalf("Secrets() split a \\uXXXX escape")
	}

	// Non-JSON backslash before 'u' (e.g., Windows path) must still match.
	inWinPath := []byte(`C:\user12345`)
	gotWinPath, err := Secrets(inWinPath, []string{"user12345"})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if string(gotWinPath) != `C:\[REDACTED:known-secret]` {
		t.Fatalf("Secrets() failed on non-JSON backslash path")
	}

	// Secret that is a substring of [REDACTED:known-secret] must redact idempotently.
	inSub := []byte("token known-secret here")
	gotSub, err := Secrets(inSub, []string{"known-secret"})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if string(gotSub) != "token [REDACTED:known-secret] here" {
		t.Fatalf("Secrets() failed on placeholder substring secret")
	}
	gotSub2, err := Secrets(gotSub, []string{"known-secret"})
	if err != nil || !bytes.Equal(gotSub, gotSub2) {
		t.Fatalf("Secrets() is not idempotent for placeholder substring secret")
	}
}

func TestSecretsTranscriptJSONAndIdempotency(t *testing.T) {
	root := testkit.Transcripts(t)
	orig, err := os.ReadFile(filepath.Join(root, "-workspace-beta", "sess-beta-1.jsonl"))
	if err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	secret := `beta"secret\value-é9`
	extra, _ := json.Marshal(map[string]string{
		"type": "user",
		"text": "found\n" + secret,
	})
	input := append(bytes.Clone(orig), extra...)
	input = append(input, '\n')

	got, err := Secrets(input, []string{secret})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	inLines := bytes.Split(input, []byte{'\n'})
	gotLines := bytes.Split(got, []byte{'\n'})
	if len(inLines) != len(gotLines) {
		t.Fatalf("line count changed: got %d want %d", len(gotLines), len(inLines))
	}
	for i := range inLines {
		if json.Valid(inLines[i]) && !json.Valid(gotLines[i]) {
			t.Fatalf("line %d was valid JSON before Secrets() and invalid after", i)
		}
	}
	if !bytes.HasPrefix(got, orig) {
		t.Fatalf("clean transcript prefix was altered")
	}
	got2, err := Secrets(got, []string{secret})
	if err != nil {
		t.Fatalf("second Secrets() error = %v", err)
	}
	if !bytes.Equal(got, got2) {
		t.Fatalf("Secrets() is not idempotent")
	}
}

func TestSecretsBinaryNonUTF8(t *testing.T) {
	secret := "bin-secret-9988"
	prefix := []byte{0x00, 0xff, 0xfe, 0x80, 0x81}
	suffix := []byte{0x82, 0xc3, 0x28, 0xff, 0x00}
	var in, want []byte
	in = append(append(append(in, prefix...), secret...), suffix...)
	want = append(append(append(want, prefix...), knownSecretRepl...), suffix...)

	got, err := Secrets(in, []string{secret})
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Secrets() altered non-secret binary bytes")
	}
}

func TestSecretsEmptyAndNil(t *testing.T) {
	if got, err := Secrets(nil, []string{"secret123"}); err != nil || got != nil {
		t.Fatalf("Secrets(nil) = (%v, %v), want (nil, nil)", got, err)
	}
	in := []byte("hello")
	got, err := Secrets(in, nil)
	if err != nil || !bytes.Equal(got, in) {
		t.Fatalf("Secrets(in, nil) failed")
	}
}

func TestLoadSecretsFormats(t *testing.T) {
	dir := t.TempDir()

	envPath := filepath.Join(dir, "app.env")
	envContent := strings.Join([]string{
		"# comment line",
		"EMPTY_VAR= # set this in production",
		"HASH_VAL=#secret12345",
		"PLAIN_VAL=unquoted-value-1 # inline comment",
		"export EXPORTED_VAL='single-quoted-value-2'",
		`DOUBLE_VAL="double-\"quoted\"-value-3"`,
		"SKIP_DOLLAR=prefix-$OTHER-12345",
		"SKIP_TICK=prefix-`cmd`-12345",
		"SKIP_SHORT=short7",
		"",
	}, "\n")
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	envNoExt := filepath.Join(dir, "vars")
	if err := os.WriteFile(envNoExt, []byte("TOKEN_ONE=alpha-beta-gamma-1\n"), 0o600); err != nil {
		t.Fatalf("write envNoExt: %v", err)
	}

	jsonPath := filepath.Join(dir, "creds.json")
	jsonContent := `{
		"this-key-is-very-long-and-ignored": "short-val-12",
		"nested": {
			"long": "twenty-plus-char-json-secret-1",
			"num": 12345678901234567890,
			"ok": true,
			"empty": null,
			"list": ["exact-20-char-value!", "too-short-19-chars!"]
		}
	}`
	if err := os.WriteFile(jsonPath, []byte(jsonContent), 0o600); err != nil {
		t.Fatalf("write json: %v", err)
	}

	plainPath := filepath.Join(dir, "plain.txt")
	plainSecret := "YWJjZGVmZ2hpamtsbW5vcA=="
	if err := os.WriteFile(plainPath, []byte("  "+plainSecret+"\n"), 0o600); err != nil {
		t.Fatalf("write plain: %v", err)
	}

	if got, err := LoadSecrets(context.Background(), nil); err != nil || got != nil {
		t.Fatalf("LoadSecrets(nil) = (%v, %v), want (nil, nil)", got, err)
	}

	got, err := LoadSecrets(context.Background(), []string{envPath, envNoExt, jsonPath, plainPath})
	if err != nil {
		t.Fatalf("LoadSecrets() error = %v", err)
	}
	want := []string{
		"#secret12345",
		"unquoted-value-1",
		"single-quoted-value-2",
		`double-"quoted"-value-3`,
		"alpha-beta-gamma-1",
		"exact-20-char-value!",
		"twenty-plus-char-json-secret-1",
		plainSecret,
	}
	if len(got) != len(want) {
		t.Fatalf("LoadSecrets() returned %d values, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("LoadSecrets()[%d] did not match expected value", i)
		}
	}
}

func TestLoadSecretsErrors(t *testing.T) {
	dir := t.TempDir()
	canary := "CANARY_SECRET_VALUE_998877"

	missingPath := filepath.Join(dir, "missing.env")

	unreadablePath := filepath.Join(dir, "unreadable.txt")
	if err := os.WriteFile(unreadablePath, []byte(canary), 0o000); err != nil {
		t.Fatalf("write unreadable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadablePath, 0o600) })

	bigPath := filepath.Join(dir, "big.txt")
	bigData := append([]byte(canary), bytes.Repeat([]byte{'a'}, (1<<20)+1-len(canary))...)
	if err := os.WriteFile(bigPath, bigData, 0o600); err != nil {
		t.Fatalf("write big: %v", err)
	}

	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}

	emptyPath := filepath.Join(dir, "empty.txt")
	if err := os.WriteFile(emptyPath, []byte("   \n\t\n"), 0o600); err != nil {
		t.Fatalf("write empty: %v", err)
	}

	shortPlainPath := filepath.Join(dir, "short.txt")
	if err := os.WriteFile(shortPlainPath, []byte("1234567\n"), 0o600); err != nil {
		t.Fatalf("write short: %v", err)
	}

	emptyEnvPath := filepath.Join(dir, "only-skipped.env")
	emptyEnv := "# comment\nEMPTY_VAR= # " + canary + "\nA=short7\nB=$" + canary + "\nC=`" + canary + "`\n"
	if err := os.WriteFile(emptyEnvPath, []byte(emptyEnv), 0o600); err != nil {
		t.Fatalf("write emptyEnv: %v", err)
	}

	emptyCommentEnvPath := filepath.Join(dir, "empty-comment.env")
	if err := os.WriteFile(emptyCommentEnvPath, []byte("EMPTY_VAR= # set this in production\n"), 0o600); err != nil {
		t.Fatalf("write emptyCommentEnv: %v", err)
	}

	shortJSONPath := filepath.Join(dir, "short.json")
	if err := os.WriteFile(shortJSONPath, []byte(`{"k":"under-twenty-chars!"}`), 0o600); err != nil {
		t.Fatalf("write shortJSON: %v", err)
	}

	invalidJSONPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(invalidJSONPath, []byte(`{`+canary+`}`), 0o600); err != nil {
		t.Fatalf("write invalidJSON: %v", err)
	}

	cases := []struct {
		name string
		path string
	}{
		{"missing", missingPath},
		{"unreadable", unreadablePath},
		{"over_1mb", bigPath},
		{"directory", subDir},
		{"empty_file", emptyPath},
		{"short_plain", shortPlainPath},
		{"env_no_usable", emptyEnvPath},
		{"env_empty_inline_comment", emptyCommentEnvPath},
		{"json_no_usable", shortJSONPath},
		{"invalid_json", invalidJSONPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "unreadable" && os.Geteuid() == 0 {
				return
			}
			got, err := LoadSecrets(context.Background(), []string{tc.path})
			if err == nil {
				t.Fatalf("LoadSecrets() succeeded, want error for %s", tc.name)
			}
			if got != nil {
				t.Fatalf("LoadSecrets() returned data on error for %s", tc.name)
			}
			msg := err.Error()
			if strings.Contains(msg, canary) {
				t.Fatalf("%s: error leaked secret canary value", tc.name)
			}
			if !strings.Contains(msg, tc.path) {
				t.Fatalf("%s: error does not name path %q", tc.name, tc.path)
			}
		})
	}

	// Cancelled context returns no data and an error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := LoadSecrets(ctx, []string{emptyPath}); err == nil || got != nil {
		t.Fatalf("LoadSecrets(cancelled) = (%v, %v), want (nil, error)", got, err)
	}
}

func TestLoadSecretsExtraValidFormats(t *testing.T) {
	dir := t.TempDir()
	bom := "\xEF\xBB\xBF"
	v1 := "space-around-eq-val-1"
	v2 := "space-around-eq-val-2"
	v3 := "bom-plain-secret-val-3"
	v4 := "bom-json-secret-value-4"
	multiDQ := "line-one-\"q\"\nline-two-end"
	multiSQ := "single-one\nsingle-two"
	afterMulti := "after-multiline-val-5"
	pemBlock := "-----BEG" + "IN RSA PRIVATE KEY-----\n" +
		strings.Repeat("MIIEowIBAAKCAQEA", 4) + "\n" +
		strings.Repeat("abcd1234EFGH5678", 4) + "\n" +
		"-----EN" + "D RSA PRIVATE KEY-----"

	cases := []struct {
		name    string
		file    string
		content string
		want    []string
	}{
		{"spaces_single_non_env", "one.txt", "A = " + v1 + "\n", []string{v1}},
		{"spaces_multi_non_env", "multi.txt", "A = " + v1 + "\nB\t=\t" + v2 + "\n", []string{v1, v2}},
		{"spaces_env", "app.env", "A = " + v1 + "\nB = " + v2 + "\n", []string{v1, v2}},
		{"bom_env", "bom.env", bom + "A=" + v1 + "\n", []string{v1}},
		{"bom_plain", "bom.txt", bom + "  " + v3 + "\n", []string{v3}},
		{"bom_json", "bom.json", bom + `{"k":"` + v4 + `"}`, []string{v4}},
		{
			"multiline_double_quoted",
			"dq.txt",
			"A=" + v1 + "\nB=\"line-one-\\\"q\\\"\nline-two-end\"\nC=" + afterMulti + "\n",
			[]string{v1, multiDQ, afterMulti},
		},
		{
			"multiline_single_quoted",
			"sq.env",
			"A=" + v1 + "\nB='single-one\nsingle-two'\nC=" + afterMulti + "\n",
			[]string{v1, multiSQ, afterMulti},
		},
		{
			"multiline_quoted_skip_dollar_and_tick",
			"skip.env",
			"A=" + v1 + "\nB=\"line1\n$OTHER\"\nC='line1\n`cmd`'\n",
			[]string{v1, "line1\n`cmd`"},
		},
		{
			"single_pem_block",
			"id_rsa.pem",
			"\n" + pemBlock + "\n\n",
			[]string{pemBlock},
		},
		{
			"skip_directives_non_env",
			"dirs.txt",
			"source ~/.other\nsource \"~/.other file\" # local\n. ./extra.env\nexport C\nexport A B C # names\nA=" + v1 + "\n",
			[]string{v1},
		},
		{
			"skip_directives_env",
			"dirs.env",
			"source ~/.other\nsource \"~/.other file\" # local\n. ./extra.env\nexport C\nexport A B C # names\nA=" + v1 + "\n",
			[]string{v1},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.file)
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write %s: %v", tc.file, err)
			}
			got, err := LoadSecrets(context.Background(), []string{p})
			if err != nil {
				t.Fatalf("LoadSecrets(%s) unexpected error: %v", tc.name, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("LoadSecrets(%s) got %d values, want %d", tc.name, len(got), len(tc.want))
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("LoadSecrets(%s)[%d] mismatch", tc.name, i)
				}
			}
		})
	}
}

func TestLoadSecretsStrictErrors(t *testing.T) {
	dir := t.TempDir()
	c1 := "CANARY_STRICT_ONE_1122"
	c2 := "CANARY_STRICT_TWO_3344"

	cases := []struct {
		name    string
		file    string
		content string
		line    int
	}{
		{"non_env_dot_name", "s3.txt", "A=" + c1 + "\napi.key=" + c2 + "\n", 2},
		{"env_dot_name", "s3.env", "A=" + c1 + "\napi.key=" + c2 + "\n", 2},
		{"source_no_path", "sd1.env", "A=" + c1 + "\nsource\n", 2},
		{"dot_no_path", "sd2.env", "A=" + c1 + "\n.\n", 2},
		{"export_no_name", "sd3.env", "A=" + c1 + "\nexport\n", 2},
		{"export_mixed_assign", "sd4.env", "export A B=" + c2 + "\n", 1},
		{"source_semicolon_assign", "sd5.env", "source ~/.other; B=" + c2 + "\n", 1},
		{"non_env_colon_pairs", "s4.txt", "A: " + c1 + "\nB: " + c2 + "\n", 1},
		{"env_colon_pair", "s4.env", "A: " + c1 + "\n", 1},
		{"non_env_two_bare_lines", "s5.txt", c1 + "\n" + c2 + "\n", 1},
		{"non_env_semicolon_assign", "s6.txt", "A=" + c1 + "; B=" + c2 + "\n", 1},
		{"env_semicolon_assign", "s6.env", "A=" + c1 + "; B=" + c2 + "\n", 1},
		{"non_env_export_two", "s7.txt", "export A=" + c1 + " B=" + c2 + "\n", 1},
		{"env_export_two", "s7.env", "export A=" + c1 + " B=" + c2 + "\n", 1},
		{"non_env_two_single_quoted", "s8.txt", "A='" + c1 + "' B='" + c2 + "'\n", 1},
		{"env_two_single_quoted", "s8.env", "A='" + c1 + "' B='" + c2 + "'\n", 1},
		{"non_env_two_double_quoted", "s9.txt", `A="` + c1 + `"; B="` + c2 + `"` + "\n", 1},
		{"env_two_double_quoted", "s9.env", `A="` + c1 + `"; B="` + c2 + `"` + "\n", 1},
		{"unclosed_double_quote", "s10.env", "A=" + c1 + "\nB=\"open\nstill open\n", 2},
		{"unclosed_single_quote", "s11.env", "A=" + c1 + "\nB='open\nstill open\n", 2},
		{"invalid_after_multiline", "s12.txt", "A=\"l1\nl2\nl3\"\nbad line\n", 4},
		{
			"two_pem_blocks",
			"two.pem",
			"-----BEG" + "IN RSA PRIVATE KEY-----\n" + c1 + "\n-----EN" + "D RSA PRIVATE KEY-----\n" +
				"-----BEG" + "IN RSA PRIVATE KEY-----\n" + c2 + "\n-----EN" + "D RSA PRIVATE KEY-----\n",
			1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.file)
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write %s: %v", tc.file, err)
			}
			got, err := LoadSecrets(context.Background(), []string{p})
			if err == nil {
				t.Fatalf("LoadSecrets(%s) succeeded, want error", tc.name)
			}
			if got != nil {
				t.Fatalf("LoadSecrets(%s) returned data on error", tc.name)
			}
			msg := err.Error()
			if strings.Contains(msg, c1) || strings.Contains(msg, c2) {
				t.Fatalf("LoadSecrets(%s) error leaked canary value", tc.name)
			}
			if !strings.Contains(msg, p) {
				t.Fatalf("LoadSecrets(%s) error does not name path %q", tc.name, p)
			}
			wantLine := fmt.Sprintf("line %d", tc.line)
			if !strings.Contains(msg, wantLine) {
				t.Fatalf("LoadSecrets(%s) error %q does not mention %q", tc.name, msg, wantLine)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		file    string
		content string
	}{
		{"single_line_source", "only-source.txt", "source ~/.other\n"},
		{"single_line_dot", "only-dot.txt", ". ~/.other\n"},
		{"single_line_export", "only-export.txt", "export FOO BAR\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.file)
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write %s: %v", tc.file, err)
			}
			got, err := LoadSecrets(context.Background(), []string{p})
			if err == nil {
				t.Fatalf("LoadSecrets(%s) succeeded, want error", tc.name)
			}
			if got != nil {
				t.Fatalf("LoadSecrets(%s) returned data on error", tc.name)
			}
			if !strings.Contains(err.Error(), p) {
				t.Fatalf("LoadSecrets(%s) error does not name path %q", tc.name, p)
			}
		})
	}
}

func TestLoadSecretsDollarAndBacktick(t *testing.T) {
	dir := t.TempDir()
	sentinel := "sentinel-val-1"

	for _, sc := range []struct {
		name string
		sym  string
	}{
		{"dollar", "$"},
		{"backtick", "`"},
	} {
		t.Run(sc.name, func(t *testing.T) {
			s := sc.sym
			kept := []struct {
				name    string
				content string
				want    string
			}{
				{"single_quoted", "A='ab" + s + "cdefgh'\n", "ab" + s + "cdefgh"},
				{"single_quoted_comment", "A='ab" + s + "cdefgh' # trailing comment\n", "ab" + s + "cdefgh"},
				{"single_quoted_export", "export A='ab" + s + "cdefgh'\n", "ab" + s + "cdefgh"},
				{"single_quoted_two_lines", "A='ab" + s + "cd\nefgh'\n", "ab" + s + "cd\nefgh"},
				{"double_quoted_escaped", "A=\"ab\\" + s + "cdefgh\"\n", "ab" + s + "cdefgh"},
				{"double_quoted_escaped_backslash_and_sym", "A=\"ab\\\\\\" + s + "cdefgh\"\n", "ab\\" + s + "cdefgh"},
				{"double_quoted_two_lines_escaped", "A=\"ab\\" + s + "cd\nefgh\"\n", "ab" + s + "cd\nefgh"},
			}

			for _, tc := range kept {
				t.Run("keep_"+tc.name, func(t *testing.T) {
					p := filepath.Join(dir, sc.name+"-keep-"+tc.name+".env")
					if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
						t.Fatalf("write %s: %v", p, err)
					}
					got, err := LoadSecrets(context.Background(), []string{p})
					if err != nil {
						t.Fatalf("LoadSecrets() error = %v", err)
					}
					if len(got) != 1 || got[0] != tc.want {
						t.Fatalf("LoadSecrets() = %q, want [%q]", got, tc.want)
					}
				})
			}

			skipped := []struct {
				name    string
				content string
			}{
				{"double_quoted_unescaped", "S=\"ab" + s + "cdefgh\"\n"},
				{"unquoted", "S=ab" + s + "cdefgh\n"},
				{"unquoted_backslash", "S=ab\\" + s + "cdefgh\n"},
				{"double_quoted_mixed_escaped_and_unescaped", "S=\"ab\\" + s + "cd" + s + "efgh\"\n"},
				{"double_quoted_two_backslashes", "S=\"ab\\\\" + s + "cdefgh\"\n"},
				{"double_quoted_unescaped_second_line", "S=\"ab\n" + s + "cdefgh\"\n"},
				{"short_single_quoted", "S='ab" + s + "cdef'\n"},
				{"short_double_quoted_escaped", "S=\"ab\\" + s + "cdef\"\n"},
			}
			for _, tc := range skipped {
				t.Run("skip_"+tc.name, func(t *testing.T) {
					p := filepath.Join(dir, sc.name+"-skip-"+tc.name+".env")
					content := "KEEP=" + sentinel + "\n" + tc.content
					if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
						t.Fatalf("write %s: %v", p, err)
					}
					got, err := LoadSecrets(context.Background(), []string{p})
					if err != nil {
						t.Fatalf("LoadSecrets() error = %v", err)
					}
					if len(got) != 1 || got[0] != sentinel {
						t.Fatalf("LoadSecrets() = %q, want [%q]", got, sentinel)
					}
				})
			}
		})
	}

	// Unescaped $ inside double quotes must still enforce trailing-content and unclosed-quote errors.
	canary := "ab$CANARY_SKIP_ERR"
	for _, tc := range []struct {
		name    string
		content string
		line    int
	}{
		{"trailing_garbage", "KEEP=" + sentinel + "\nS=\"" + canary + "\" extra\n", 2},
		{"unclosed_quote", "KEEP=" + sentinel + "\nS=\"" + canary + "\nstill open\n", 2},
	} {
		t.Run("err_"+tc.name, func(t *testing.T) {
			p := filepath.Join(dir, "err-"+tc.name+".env")
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write %s: %v", p, err)
			}
			got, err := LoadSecrets(context.Background(), []string{p})
			if err == nil {
				t.Fatalf("LoadSecrets() succeeded, want error for %s", tc.name)
			}
			if got != nil {
				t.Fatalf("LoadSecrets() returned data on error for %s", tc.name)
			}
			msg := err.Error()
			if strings.Contains(msg, canary) {
				t.Fatalf("%s: error leaked canary value", tc.name)
			}
			if !strings.Contains(msg, p) || !strings.Contains(msg, fmt.Sprintf("line %d", tc.line)) {
				t.Fatalf("%s: error %q missing path or line %d", tc.name, msg, tc.line)
			}
		})
	}
}

func TestSecretsDollarAndBacktickInJSON(t *testing.T) {
	dir := t.TempDir()
	secDollar := "ab$cdefgh"
	secTick := "ab`cdefgh"
	secMulti := "ab$cd\nefgh"

	envPath := filepath.Join(dir, "special.env")
	envContent := strings.Join([]string{
		"DOLLAR='" + secDollar + "'",
		"TICK=\"ab\\`cdefgh\"",
		"MULTI='ab$cd",
		"efgh'",
		"",
	}, "\n")
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	secrets, err := LoadSecrets(context.Background(), []string{envPath})
	if err != nil {
		t.Fatalf("LoadSecrets() error = %v", err)
	}

	line, err := json.Marshal(map[string]string{
		"dollar": secDollar,
		"tick":   secTick,
		"multi":  secMulti,
		"keep":   "visible-text",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got, err := Secrets(line, secrets)
	if err != nil {
		t.Fatalf("Secrets() error = %v", err)
	}
	if !json.Valid(got) {
		t.Fatalf("Secrets() broke valid JSON line: %s", got)
	}
	for _, s := range []string{secDollar, secTick, `ab$cd\nefgh`} {
		if bytes.Contains(got, []byte(s)) {
			t.Fatalf("Secrets() left secret %q in output", s)
		}
	}
	var decoded map[string]string
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	for _, k := range []string{"dollar", "tick", "multi"} {
		if decoded[k] != string(knownSecretRepl) {
			t.Fatalf("decoded[%q] = %q, want %q", k, decoded[k], knownSecretRepl)
		}
	}
	if decoded["keep"] != "visible-text" {
		t.Fatalf("decoded[keep] = %q, want visible-text", decoded["keep"])
	}
	got2, err := Secrets(got, secrets)
	if err != nil || !bytes.Equal(got, got2) {
		t.Fatalf("Secrets() is not idempotent")
	}
}
