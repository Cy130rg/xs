package scrub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/testkit"
)

func rep(s string, n int) string {
	return strings.Repeat(s, n)
}

func makeKnownCases() []struct {
	name string
	key  string
	want string
} {
	return []struct {
		name string
		key  string
		want string
	}{
		{"anthropic", "sk-" + "ant-" + "api03-" + rep("aB3_x", 5), "[REDACTED:anthropic]"},
		{"anthropic_plus1", "sk-" + "ant-" + rep("z9-Q", 6) + "x", "[REDACTED:anthropic]"},
		{"openai_proj", "sk-" + "proj-" + rep("Ab12_", 5), "[REDACTED:openai]"},
		{"openai_proj_plus1", "sk-" + "proj-" + rep("Ab12-", 5) + "Q", "[REDACTED:openai]"},
		{"openai_svcacct", "sk-" + "svcacct-" + rep("Cd34_", 5), "[REDACTED:openai]"},
		{"openai_admin", "sk-" + "admin-" + rep("Ef56-", 5), "[REDACTED:openai]"},
		{"openai_legacy_48", "sk-" + rep("a1B2c3D4", 6), "[REDACTED:openai]"},
		{"openai_legacy_49", "sk-" + rep("a1B2c3D4", 6) + "Z", "[REDACTED:openai]"},
		{"github_ghp", "gh" + "p_" + rep("aB34", 9), "[REDACTED:github]"},
		{"github_ghp_plus1", "gh" + "p_" + rep("aB34", 9) + "9", "[REDACTED:github]"},
		{"github_gho", "gh" + "o_" + rep("cD56", 9), "[REDACTED:github]"},
		{"github_ghu", "gh" + "u_" + rep("eF78", 9), "[REDACTED:github]"},
		{"github_ghs", "gh" + "s_" + rep("gH90", 9), "[REDACTED:github]"},
		{"github_ghr", "gh" + "r_" + rep("iJ12", 9), "[REDACTED:github]"},
		{"github_pat", "github" + "_pat_" + "11A" + rep("bC2_", 6), "[REDACTED:github]"},
		{"github_pat_plus1", "github" + "_pat_" + "11A" + rep("bC2_", 6) + "Z", "[REDACTED:github]"},
		{"aws_akia", "AK" + "IA" + rep("ABCD1234", 2), "[REDACTED:aws]"},
		{"aws_akia_plus1", "AK" + "IA" + rep("ABCD1234", 2) + "9", "[REDACTED:aws]"},
		{"aws_asia", "AS" + "IA" + rep("EFGH5678", 2), "[REDACTED:aws]"},
		{"aws_abia", "AB" + "IA" + rep("IJKL9012", 2), "[REDACTED:aws]"},
		{"aws_acca", "AC" + "CA" + rep("MNOP3456", 2), "[REDACTED:aws]"},
		{"google", "AI" + "za" + rep("aB3_-", 7), "[REDACTED:google]"},
		{"google_plus1", "AI" + "za" + rep("aB3_-", 7) + "K", "[REDACTED:google]"},
		{"slack_xoxb", "xo" + "xb-" + "123456-789012-" + rep("aB3d", 5), "[REDACTED:slack]"},
		{"slack_xoxp", "xo" + "xp-" + "111111-222222-" + rep("cD4e", 5), "[REDACTED:slack]"},
		{"slack_xoxa", "xo" + "xa-" + "333333-444444-" + rep("eF5g", 5), "[REDACTED:slack]"},
		{"slack_xoxr", "xo" + "xr-" + "555555-666666-" + rep("gH6i", 5), "[REDACTED:slack]"},
		{"slack_webhook", "https://" + "hooks.slack.com" + "/services/" + "T000TEST1" + "/B000TEST2" + "/" + rep("xY9z", 6), "[REDACTED:slack-webhook]"},
		{"stripe_sk_live", "sk_" + "live_" + rep("aB3c", 6), "[REDACTED:stripe]"},
		{"stripe_sk_test", "sk_" + "test_" + rep("dE4f", 6), "[REDACTED:stripe]"},
		{"stripe_rk_live", "rk_" + "live_" + rep("gH5i", 6), "[REDACTED:stripe]"},
		{"stripe_rk_test", "rk_" + "test_" + rep("jK6l", 6), "[REDACTED:stripe]"},
		{"xai", "xa" + "i-" + rep("mN7oP8qR", 3), "[REDACTED:xai]"},
		{"xai_plus1", "xa" + "i-" + rep("mN7oP8qR", 3) + "S", "[REDACTED:xai]"},
	}
}

func makePEM(label, headers, body string, withEnd bool) string {
	b := "-----BEG" + "IN " + label + "PRIVATE KEY-----\n" + headers + body
	if withEnd {
		b += "\n-----EN" + "D " + label + "PRIVATE KEY-----"
	}
	return b
}

func TestKnownFormats(t *testing.T) {
	for _, tc := range makeKnownCases() {
		jsonKey, err := json.Marshal(map[string]string{"text": "val=" + tc.key + ";"})
		if err != nil {
			t.Fatalf("%s: marshal json: %v", tc.name, err)
		}
		jsonAfterNL, err := json.Marshal(map[string]string{"text": "line1\n" + tc.key + " end"})
		if err != nil {
			t.Fatalf("%s: marshal json nl: %v", tc.name, err)
		}
		wantJSONKey, _ := json.Marshal(map[string]string{"text": "val=" + tc.want + ";"})
		wantJSONAfterNL, _ := json.Marshal(map[string]string{"text": "line1\n" + tc.want + " end"})

		contexts := []struct {
			ctx   string
			in    string
			want  string
			check bool // verify json.Valid
		}{
			{"alone", tc.key, tc.want, false},
			{"sentence", "use token " + tc.key + " please", "use token " + tc.want + " please", false},
			{"json_string", string(jsonKey), string(wantJSONKey), true},
			{"json_after_nl", string(jsonAfterNL), string(wantJSONAfterNL), true},
			{"start", tc.key + " trailing", tc.want + " trailing", false},
			{"end", "leading " + tc.key, "leading " + tc.want, false},
		}
		for _, c := range contexts {
			t.Run(tc.name+"/"+c.ctx, func(t *testing.T) {
				got, err := Known([]byte(c.in))
				if err != nil {
					t.Fatalf("Known() error = %v", err)
				}
				if string(got) != c.want {
					t.Fatalf("Known() did not match expected redaction output (len got=%d want=%d, hasPlaceholder=%v)",
						len(got), len(c.want), bytes.Contains(got, []byte(tc.want)))
				}
				if bytes.Contains(got, []byte(tc.key)) {
					t.Fatalf("Known() left credential bytes in output")
				}
				if c.check && !json.Valid(got) {
					t.Fatalf("Known() broke valid JSON line")
				}
				got2, err := Known(got)
				if err != nil {
					t.Fatalf("second Known() error = %v", err)
				}
				if !bytes.Equal(got, got2) {
					t.Fatalf("Known() is not idempotent")
				}
			})
		}
	}

	pemBody := rep("MIIEowIBAAKCAQEA", 4) + "\n" + rep("abcd1234EFGH5678", 4)
	pemCases := []struct {
		name string
		pem  string
	}{
		{"rsa", makePEM("RSA ", "", pemBody, true)},
		{"openssh", makePEM("OPENSSH ", "", pemBody, true)},
		{"encrypted", makePEM("RSA ", "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0011223344556677\n\n", pemBody, true)},
		{"cutoff", makePEM("EC ", "", pemBody, false)},
	}
	for _, tc := range pemCases {
		jsonLine, err := json.Marshal(map[string]string{"k": "hdr\n" + tc.pem})
		if err != nil {
			t.Fatalf("pem %s marshal: %v", tc.name, err)
		}
		wantLine, _ := json.Marshal(map[string]string{"k": "hdr\n[REDACTED:private-key]"})
		for _, sub := range []struct {
			ctx   string
			in    string
			want  string
			check bool
		}{
			{"raw", "before\n" + tc.pem + "\nafter", "before\n[REDACTED:private-key]\nafter", false},
			{"start", tc.pem, "[REDACTED:private-key]", false},
			{"json_nl", string(jsonLine), string(wantLine), true},
		} {
			t.Run("pem_"+tc.name+"/"+sub.ctx, func(t *testing.T) {
				got, err := Known([]byte(sub.in))
				if err != nil {
					t.Fatalf("Known() error = %v", err)
				}
				if string(got) != sub.want {
					t.Fatalf("Known() did not match expected PEM redaction (len got=%d want=%d)", len(got), len(sub.want))
				}
				if sub.check && !json.Valid(got) {
					t.Fatalf("Known() broke valid JSON line for PEM")
				}
			})
		}
	}

	// JSON-escaped Slack webhook with \/ separators, workflows (3- and 4-seg), and triggers.
	hookBase := "https:" + `\/\/` + "hooks.slack.com" + `\/`
	hookTok := rep("xY9z", 6)
	hookCases := []struct {
		name string
		in   string
		want string
	}{
		{"escaped_services", `{"url":"` + hookBase + `services\/T000TEST1\/B000TEST2\/` + hookTok + `"}`, `{"url":"[REDACTED:slack-webhook]"}`},
		{"workflows_3seg", "https://" + "hooks.slack.com" + "/workflows/T000TEST1/A000TEST2/" + hookTok, "[REDACTED:slack-webhook]"},
		{"workflows_4seg", "https://" + "hooks.slack.com" + "/workflows/T000TEST1/A000TEST2/123456789/" + hookTok, "[REDACTED:slack-webhook]"},
		{"escaped_workflows_4seg", `{"url":"` + hookBase + `workflows\/T000TEST1\/A000TEST2\/123456789\/` + hookTok + `"}`, `{"url":"[REDACTED:slack-webhook]"}`},
		{"triggers", "https://" + "hooks.slack.com" + "/triggers/T000TEST1/123456789/" + hookTok, "[REDACTED:slack-webhook]"},
		{"escaped_triggers", `{"url":"` + hookBase + `triggers\/T000TEST1\/123456789\/` + hookTok + `"}`, `{"url":"[REDACTED:slack-webhook]"}`},
	}
	for _, tc := range hookCases {
		t.Run("slack_hook/"+tc.name, func(t *testing.T) {
			got, err := Known([]byte(tc.in))
			if err != nil {
				t.Fatalf("Known() error = %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("%s: Known() mismatch (len got=%d want=%d)", tc.name, len(got), len(tc.want))
			}
			if strings.HasPrefix(tc.in, "{") && !json.Valid(got) {
				t.Fatalf("Known() broke valid JSON line for %s", tc.name)
			}
		})
	}

	// Keys and PEM blocks immediately after \uXXXX JSON escapes (including double-escaped \\uXXXX).
	awsKey := "AK" + "IA" + rep("ABCD1234", 2)
	ghKey := "gh" + "p_" + rep("aB34", 9)
	pemNoEnd := makePEM("EC ", "", pemBody, false)
	pemJSONBody := strings.ReplaceAll(pemNoEnd, "\n", `\n`)
	pemJSON2Body := strings.ReplaceAll(pemNoEnd, "\n", `\\n`)
	uCases := []struct {
		name string
		in   string
		want string
	}{
		{"aws_after_u003c", `{"text":"\u003c` + awsKey + `\u003e"}`, `{"text":"\u003c[REDACTED:aws]\u003e"}`},
		{"gh_after_u0026", `{"text":"\u0026` + ghKey + `"}`, `{"text":"\u0026[REDACTED:github]"}`},
		{"aws_after_double_u003c", `{"text":"\\u003c` + awsKey + `\\u003e"}`, `{"text":"\\u003c[REDACTED:aws]\\u003e"}`},
		{"pem_after_u000a", `{"text":"hdr\u000a` + pemJSONBody + `"}`, `{"text":"hdr\u000a[REDACTED:private-key]"}`},
		{"cutoff_pem_tail_raw", pemNoEnd + "\naB3+9=", "[REDACTED:private-key]"},
		{"cutoff_pem_tail_raw_alnum", pemNoEnd + "\nMIIE9", "[REDACTED:private-key]"},
		{"cutoff_pem_tail_json", `{"k":"` + pemJSONBody + `\naB3+9="}`, `{"k":"[REDACTED:private-key]"}`},
		{"cutoff_pem_tail_json2", `{"k":"\"` + pemJSON2Body + `\\naB3+9=\""}`, `{"k":"\"[REDACTED:private-key]\""}`},
	}
	for _, tc := range uCases {
		t.Run("escape_and_tail/"+tc.name, func(t *testing.T) {
			got, err := Known([]byte(tc.in))
			if err != nil {
				t.Fatalf("Known() error = %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("Known() output mismatch (len got=%d want=%d)", len(got), len(tc.want))
			}
			if strings.HasPrefix(tc.in, "{") && !json.Valid(got) {
				t.Fatalf("Known() broke valid JSON line for %s", tc.name)
			}
		})
	}
}

func TestKnownPreservesNonSecrets(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"bare_sk_ant", "prefix sk-" + "ant- alone"},
		{"short_sk_ant", "sk-" + "ant-short123"},
		{"bare_sk_proj", "sk-" + "proj- short"},
		{"bare_sk_svcacct", "sk-" + "svcacct-12345"},
		{"bare_sk_admin", "sk-" + "admin-12345"},
		{"short_sk_legacy", "sk-" + rep("a1", 10)},
		{"bare_github", "gh" + "p_ gh" + "o_ gh" + "u_ gh" + "s_ gh" + "r_ github" + "_pat_"},
		{"short_github", "gh" + "p_abc12345 github" + "_pat_12345"},
		{"bare_aws", "AK" + "IA AS" + "IA AB" + "IA AC" + "CA"},
		{"short_aws", "AK" + "IA12345678"},
		{"bare_google", "AI" + "za short AI" + "za" + rep("a", 34)},
		{"bare_slack", "xo" + "xb- xo" + "xp-12345"},
		{"bare_stripe", "sk_" + "live_ rk_" + "test_12345"},
		{"bare_xai", "xa" + "i-model"},
		{"pem_code_constants", `const b = "-----BEG` + `IN PRIVATE KEY-----"; const e = "-----EN` + `D PRIVATE KEY-----"`},
		{"pem_json_code", `{"code":"strings.HasPrefix(s, \"-----BEG` + `IN RSA PRIVATE KEY-----\")"}`},
		{"pem_empty_pair", "-----BEG" + "IN PRIVATE KEY-----\n-----EN" + "D PRIVATE KEY-----"},
		{"pem_json_string_literal", `{"s":"-----BEG` + `IN PRIVATE KEY-----\n" + "not a key"}`},
		{"git_hash", "commit 0123456789abcdef0123456789abcdef01234567"},
		{"uuid", "id 550e8400-e29b-41d4-a716-446655440000"},
		{"task_runner", "use task-runner for jobs"},
		{"disk_prefixed_sk", "disk-" + rep("a1B2c3D4", 6)},
		{"base64_aiza", "YWJjAI" + "za" + rep("aB3_-", 7)},
		{"xai_model_name", "xai-grok-model-2026-01-preview"},
		{"json_escape_n", `{"t":"line1\nnot-a-key"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Known([]byte(tc.in))
			if err != nil {
				t.Fatalf("Known() error = %v", err)
			}
			if string(got) != tc.in {
				t.Fatalf("Known() unexpectedly modified non-secret input %q", tc.name)
			}
		})
	}
}

func TestKnownTranscriptJSONAndIdempotency(t *testing.T) {
	root := testkit.Transcripts(t)
	orig, err := os.ReadFile(filepath.Join(root, "-workspace-alpha", "sess-alpha-1.jsonl"))
	if err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	k1 := "AK" + "IA" + rep("WXYZ1234", 2)
	k2 := "gh" + "p_" + rep("pQ9r", 9)
	extra, _ := json.Marshal(map[string]string{
		"type": "user",
		"text": "first line\n" + k1 + " and " + k2,
	})
	input := append(bytes.Clone(orig), '\n')
	input = append(input, extra...)
	input = append(input, '\n')

	got, err := Known(input)
	if err != nil {
		t.Fatalf("Known() error = %v", err)
	}
	if bytes.Contains(got, []byte(k1)) || bytes.Contains(got, []byte(k2)) {
		t.Fatalf("Known() left key in transcript")
	}
	inLines := bytes.Split(input, []byte{'\n'})
	gotLines := bytes.Split(got, []byte{'\n'})
	if len(inLines) != len(gotLines) {
		t.Fatalf("line count changed: got %d want %d", len(gotLines), len(inLines))
	}
	for i := range inLines {
		if json.Valid(inLines[i]) && !json.Valid(gotLines[i]) {
			t.Fatalf("line %d was valid JSON before Known() and invalid after", i)
		}
	}
	// Existing synthetic lines without keys must stay byte-for-byte identical.
	if !bytes.HasPrefix(got, orig) {
		t.Fatalf("clean transcript prefix was altered")
	}
	got2, err := Known(got)
	if err != nil {
		t.Fatalf("second Known() error = %v", err)
	}
	if !bytes.Equal(got, got2) {
		t.Fatalf("Known() is not idempotent on transcript")
	}
}

func TestKnownPEMLayouts(t *testing.T) {
	line1 := rep("MIIEowIBAAKCAQEA", 4)
	line2 := rep("abcd1234EFGH5678", 4)
	shortTail := "aB3+9="
	hdr := "-----BEG" + "IN RSA PRIVATE KEY-----"
	ftr := "-----EN" + "D RSA PRIVATE KEY-----"
	layouts := []struct {
		name   string
		prefix func(i int) string
	}{
		{"plain", func(int) string { return "" }},
		{"tab_nums", func(i int) string { return "     " + string(rune('1'+i)) + "\t" }},
		{"arrow_nums", func(i int) string { return "     " + string(rune('1'+i)) + "→" }},
		{"mail_quote", func(int) string { return "> " }},
		{"diff_plus", func(int) string { return "+" }},
		{"grep_n", func(i int) string { return "a.key:1" + string(rune('1'+i)) + ":" }},
	}
	for _, l := range layouts {
		for _, mode := range []struct {
			name    string
			withEnd bool
			tail    bool
		}{
			{"with_end", true, false},
			{"cutoff", false, false},
			{"cutoff_short_tail", false, true},
		} {
			lines := []string{l.prefix(0) + hdr, l.prefix(1) + line1, l.prefix(2) + line2}
			if mode.tail {
				lines = append(lines, l.prefix(3)+shortTail)
			}
			if mode.withEnd {
				lines = append(lines, l.prefix(3)+ftr)
			}
			raw := strings.Join(lines, "\n")
			jsonBytes, _ := json.Marshal(map[string]string{"text": raw})
			for _, wrap := range []struct {
				name   string
				in     string
				isJSON bool
			}{
				{"text", raw, false},
				{"json", string(jsonBytes), true},
			} {
				t.Run(l.name+"/"+mode.name+"/"+wrap.name, func(t *testing.T) {
					got, err := Known([]byte(wrap.in))
					if err != nil {
						t.Fatalf("Known() error = %v", err)
					}
					if !bytes.Contains(got, []byte("[REDACTED:private-key]")) {
						t.Fatalf("Known() missing private-key placeholder")
					}
					if bytes.Contains(got, []byte(line1)) || bytes.Contains(got, []byte(line2)) {
						t.Fatalf("Known() left private key line in output")
					}
					if mode.tail && bytes.Contains(got, []byte(shortTail)) {
						t.Fatalf("Known() left truncated final base64 line in output")
					}
					if wrap.isJSON && !json.Valid(got) {
						t.Fatalf("Known() broke valid JSON line")
					}
					got2, err := Known(got)
					if err != nil || !bytes.Equal(got, got2) {
						t.Fatalf("Known() is not idempotent")
					}
				})
			}
		}
	}
}

func TestKnownCutoffPEMSeparators(t *testing.T) {
	hdr := "-----BEG" + "IN RSA PRIVATE KEY-----"
	line1 := rep("MIIEowIBAAKCAQEA", 4)
	line2 := rep("abcd1234EFGH5678", 4)
	tail := "aB3+9="
	seps := []struct {
		name string
		sep  string
	}{
		{"space", " "},
		{"tab", "\t"},
		{"blank_line", "\n\n"},
		{"none", ""},
	}
	for _, s := range seps {
		for _, withTail := range []bool{false, true} {
			raw := hdr + s.sep + line1 + s.sep + line2
			if withTail {
				raw += s.sep + tail
			}
			jsonBytes, _ := json.Marshal(map[string]string{"text": raw})
			sub := s.name
			if withTail {
				sub += "_tail"
			}
			for _, wrap := range []struct {
				name   string
				in     string
				isJSON bool
			}{
				{"text", raw, false},
				{"json", string(jsonBytes), true},
			} {
				t.Run(sub+"/"+wrap.name, func(t *testing.T) {
					got, err := Known([]byte(wrap.in))
					if err != nil {
						t.Fatalf("Known() error = %v", err)
					}
					if !bytes.Contains(got, []byte("[REDACTED:private-key]")) {
						t.Fatalf("Known() missing private-key placeholder")
					}
					if bytes.Contains(got, []byte(line1)) || bytes.Contains(got, []byte(line2)) {
						t.Fatalf("Known() left key line in output")
					}
					if withTail && bytes.Contains(got, []byte(tail)) {
						t.Fatalf("Known() left short tail in output")
					}
					if wrap.isJSON && !json.Valid(got) {
						t.Fatalf("Known() broke valid JSON line")
					}
					got2, err := Known(got)
					if err != nil || !bytes.Equal(got, got2) {
						t.Fatalf("Known() is not idempotent")
					}
				})
			}
		}
	}

	// Space-separated cut-off key preserves trailing prose.
	inProse := hdr + " " + line1 + " " + line2 + " trailing prose"
	gotProse, err := Known([]byte(inProse))
	if err != nil {
		t.Fatalf("Known() error = %v", err)
	}
	if string(gotProse) != "[REDACTED:private-key] trailing prose" {
		t.Fatalf("Known() did not preserve trailing prose after space-separated cut-off PEM")
	}
}

func TestKnownSplitJSONLinesPEM(t *testing.T) {
	line1Body := rep("MIIEowIBAAKCAQEA", 4)
	line2Body := rep("abcd1234EFGH5678", 4)
	begin := "-----BEG" + "IN RSA PRIVATE KEY-----\n" + line1Body + "\n" + line2Body
	endOnly := "-----EN" + "D RSA PRIVATE KEY-----"
	j1, _ := json.Marshal(map[string]string{"text": begin})
	j2, _ := json.Marshal(map[string]string{"text": endOnly})
	input := append(append(bytes.Clone(j1), '\n'), j2...)

	got, err := Known(input)
	if err != nil {
		t.Fatalf("Known() error = %v", err)
	}
	parts := bytes.Split(got, []byte{'\n'})
	if len(parts) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(parts))
	}
	if !json.Valid(parts[0]) || !json.Valid(parts[1]) {
		t.Fatalf("Known() broke JSON validity on split PEM lines")
	}
	if !bytes.Contains(parts[0], []byte("[REDACTED:private-key]")) || bytes.Contains(parts[0], []byte(line1Body)) || bytes.Contains(parts[0], []byte(line2Body)) {
		t.Fatalf("Known() did not redact first line key body cleanly")
	}
	if !bytes.Equal(parts[1], j2) {
		t.Fatalf("Known() modified second JSON line holding only END marker")
	}
}

func TestKnownAfterANSIAndPercent3D(t *testing.T) {
	tokens := []struct {
		name string
		key  string
		want string
	}{
		{"github", "gh" + "p_" + rep("aB34", 9), "[REDACTED:github]"},
		{"aws", "AK" + "IA" + rep("ABCD1234", 2), "[REDACTED:aws]"},
		{"stripe", "sk_" + "live_" + rep("aB3c", 6), "[REDACTED:stripe]"},
		{"anthropic", "sk-" + "ant-" + "api03-" + rep("aB3_x", 5), "[REDACTED:anthropic]"},
		{"openai_proj", "sk-" + "proj-" + rep("Ab12_", 5), "[REDACTED:openai]"},
	}
	for _, tk := range tokens {
		cases := []struct {
			name   string
			in     string
			want   string
			isJSON bool
		}{
			{"ansi_raw", "\x1b[32m" + tk.key + "\x1b[0m", "\x1b[32m" + tk.want + "\x1b[0m", false},
			{"ansi_json_u001b", `{"out":"\u001b[32m` + tk.key + `\u001b[0m"}`, `{"out":"\u001b[32m` + tk.want + `\u001b[0m"}`, true},
			{"percent3d", "token%3D" + tk.key + "&x=1", "token%3D" + tk.want + "&x=1", false},
		}
		for _, tc := range cases {
			t.Run(tk.name+"/"+tc.name, func(t *testing.T) {
				got, err := Known([]byte(tc.in))
				if err != nil {
					t.Fatalf("Known() error = %v", err)
				}
				if string(got) != tc.want {
					t.Fatalf("Known() did not redact token cleanly (len got=%d want=%d)", len(got), len(tc.want))
				}
				if bytes.Contains(got, []byte(tk.key)) {
					t.Fatalf("Known() left key bytes in output")
				}
				if tc.isJSON && !json.Valid(got) {
					t.Fatalf("Known() broke valid JSON line")
				}
			})
		}
	}
}

func TestKnownCheckedPrefixesAfterANSIAndPercent3D(t *testing.T) {
	tokens := []struct {
		name string
		key  string
		want string
	}{
		{"openai_legacy_48", "sk-" + rep("a1B2c3D4", 6), "[REDACTED:openai]"},
		{"google", "AI" + "za" + rep("aB3_-", 7), "[REDACTED:google]"},
	}
	for _, tk := range tokens {
		cases := []struct {
			name   string
			in     string
			want   string
			isJSON bool
		}{
			{"ansi_32m", "\x1b[32m" + tk.key + "\x1b[0m", "\x1b[32m" + tk.want + "\x1b[0m", false},
			{"ansi_K", "\x1b[K" + tk.key + "\x1b[K", "\x1b[K" + tk.want + "\x1b[K", false},
			{"ansi_0_31m", "\x1b[0;31m" + tk.key, "\x1b[0;31m" + tk.want, false},
			{"json_u001b_32m", `{"out":"\u001b[32m` + tk.key + `\u001b[0m"}`, `{"out":"\u001b[32m` + tk.want + `\u001b[0m"}`, true},
			{"json_u001b_K", `{"out":"\u001b[K` + tk.key + `"}`, `{"out":"\u001b[K` + tk.want + `"}`, true},
			{"json_u001B_K", `{"out":"\u001B[K` + tk.key + `"}`, `{"out":"\u001B[K` + tk.want + `"}`, true},
			{"json_double_u001b_32m", `{"out":"\\u001b[32m` + tk.key + `"}`, `{"out":"\\u001b[32m` + tk.want + `"}`, true},
			{"percent3D", "token%3D" + tk.key + "&x=1", "token%3D" + tk.want + "&x=1", false},
			{"percent3d", "token%3d" + tk.key + "&x=1", "token%3d" + tk.want + "&x=1", false},
		}
		for _, tc := range cases {
			t.Run(tk.name+"/"+tc.name, func(t *testing.T) {
				got, err := Known([]byte(tc.in))
				if err != nil {
					t.Fatalf("Known() error = %v", err)
				}
				if string(got) != tc.want {
					t.Fatalf("Known() output mismatch (len got=%d want=%d, hasPlaceholder=%v)",
						len(got), len(tc.want), bytes.Contains(got, []byte(tk.want)))
				}
				if bytes.Contains(got, []byte(tk.key)) {
					t.Fatalf("Known() left key bytes in output")
				}
				if tc.isJSON && !json.Valid(got) {
					t.Fatalf("Known() broke valid JSON line")
				}
			})
		}

		// Non-ANSI / non-percent prefixes ending in a letter/digit stay untouched.
		keepCases := []struct {
			name string
			in   string
		}{
			{"plain_bracket_32m", "foo[32m" + tk.key},
			{"plain_bracket_K", "foo[K" + tk.key},
		}
		for _, kc := range keepCases {
			t.Run(tk.name+"/keep_"+kc.name, func(t *testing.T) {
				got, err := Known([]byte(kc.in))
				if err != nil {
					t.Fatalf("Known() error = %v", err)
				}
				if string(got) != kc.in {
					t.Fatalf("Known() modified non-secret input (len got=%d want=%d)", len(got), len(kc.in))
				}
			})
		}
	}

	// Verify earlier non-secret checks remain intact.
	for _, tc := range []struct {
		name string
		in   string
	}{
		{"disk_sk", "disk-" + rep("a1B2c3D4", 6)},
		{"base64_aiza", "YWJjAI" + "za" + rep("aB3_-", 7)},
	} {
		t.Run("keep_"+tc.name, func(t *testing.T) {
			got, err := Known([]byte(tc.in))
			if err != nil {
				t.Fatalf("Known() error = %v", err)
			}
			if string(got) != tc.in {
				t.Fatalf("Known() modified non-secret input (len got=%d want=%d)", len(got), len(tc.in))
			}
		})
	}
}

func TestKnownPEMBoundariesAndCodeMentions(t *testing.T) {
	beginHdr := "-----BEG" + "IN RSA PRIVATE KEY-----"
	endFtr := "-----EN" + "D RSA PRIVATE KEY-----"
	line1 := rep("MIIEowIBAAKCAQEA", 4)
	line2 := rep("abcd1234EFGH5678", 4)
	realPEM := beginHdr + "\n" + line1 + "\n" + line2 + "\n" + endFtr
	cutoffPEM := beginHdr + "\n" + line1 + "\n" + line2
	prose := strings.Repeat("Ordinary sentence kept intact for history. ", 200)

	t.Run("mention_then_real_key", func(t *testing.T) {
		in := "Check for " + beginHdr + " in logs. " + prose + "\n" + realPEM
		want := "Check for " + beginHdr + " in logs. " + prose + "\n[REDACTED:private-key]"
		got, err := Known([]byte(in))
		if err != nil {
			t.Fatalf("Known() error = %v", err)
		}
		if string(got) != want {
			t.Fatalf("Known() mismatch (len got=%d want=%d, hasProse=%v)", len(got), len(want), bytes.Contains(got, []byte(prose)))
		}
		if bytes.Contains(got, []byte(line1)) || bytes.Contains(got, []byte(line2)) {
			t.Fatalf("Known() left private key line in output")
		}
	})

	t.Run("cutoff_then_real_key", func(t *testing.T) {
		in := cutoffPEM + "\n" + prose + "\n" + realPEM
		want := "[REDACTED:private-key]\n" + prose + "\n[REDACTED:private-key]"
		got, err := Known([]byte(in))
		if err != nil {
			t.Fatalf("Known() error = %v", err)
		}
		if string(got) != want {
			t.Fatalf("Known() mismatch (len got=%d want=%d, hasProse=%v)", len(got), len(want), bytes.Contains(got, []byte(prose)))
		}
		if bytes.Contains(got, []byte(line1)) || bytes.Contains(got, []byte(line2)) {
			t.Fatalf("Known() left private key line in output")
		}
	})

	t.Run("cutoff_followed_by_parenthesized_end", func(t *testing.T) {
		tail := "\n(see " + endFtr + ")"
		in := cutoffPEM + tail
		want := "[REDACTED:private-key]" + tail
		got, err := Known([]byte(in))
		if err != nil {
			t.Fatalf("Known() error = %v", err)
		}
		if string(got) != want {
			t.Fatalf("Known() mismatch (len got=%d want=%d)", len(got), len(want))
		}
		if bytes.Contains(got, []byte(line1)) || bytes.Contains(got, []byte(line2)) {
			t.Fatalf("Known() left private key line in output")
		}
	})

	longPath := "/abcdefghijklmnopqrstuvwxyz/abcdefghijklmnopqrstuvwx/path"
	jsonCodeCases := []struct {
		name string
		code string
	}{
		{"escaped_quotes", `b := "` + beginHdr + `"; p := "` + longPath + `"; e := "` + endFtr + `"`},
		{"single_quotes", `b := '` + beginHdr + `'; p := '` + longPath + `'; e := '` + endFtr + `'`},
		{"backticks", "b := `" + beginHdr + "`; p := `" + longPath + "`; e := `" + endFtr + "`"},
		{"parens", `re := (` + beginHdr + `(` + longPath + `)` + endFtr + `)`},
	}
	for _, tc := range jsonCodeCases {
		j, err := json.Marshal(map[string]string{"code": tc.code})
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.name, err)
		}
		t.Run("json_code/"+tc.name, func(t *testing.T) {
			got, err := Known(j)
			if err != nil {
				t.Fatalf("Known() error = %v", err)
			}
			if !bytes.Equal(got, j) {
				t.Fatalf("Known() modified code mention in JSON (len got=%d want=%d)", len(got), len(j))
			}
			if !json.Valid(got) {
				t.Fatalf("Known() broke valid JSON line")
			}
		})
	}

	plainCodeCases := []struct {
		name string
		code string
	}{
		{"single_quotes", `b := '` + beginHdr + `'; p := '` + rep("abcdEFGH", 6) + `'; e := '` + endFtr + `'`},
		{"backticks", "b := `" + beginHdr + "`; p := `" + rep("abcdEFGH", 6) + "`; e := `" + endFtr + "`"},
		{"parens", `check(` + beginHdr + `(` + rep("abcdEFGH", 6) + `)` + endFtr + `)`},
	}
	for _, tc := range plainCodeCases {
		t.Run("plain_code/"+tc.name, func(t *testing.T) {
			got, err := Known([]byte(tc.code))
			if err != nil {
				t.Fatalf("Known() error = %v", err)
			}
			if string(got) != tc.code {
				t.Fatalf("Known() modified plain code mention (len got=%d want=%d)", len(got), len(tc.code))
			}
		})
	}
}

func TestKnownBinaryNonUTF8(t *testing.T) {
	key := "AK" + "IA" + rep("QWER5678", 2)
	prefix := []byte{0x00, 0xff, 0xfe, 0x80, 0x81, ' '}
	suffix := []byte{' ', 0x82, 0xc3, 0x28, 0xff, 0x00}
	var in []byte
	in = append(in, prefix...)
	in = append(in, key...)
	in = append(in, suffix...)

	var want []byte
	want = append(want, prefix...)
	want = append(want, "[REDACTED:aws]"...)
	want = append(want, suffix...)

	got, err := Known(in)
	if err != nil {
		t.Fatalf("Known() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Known() altered non-secret binary bytes")
	}
}

func TestKnownEmptyAndNil(t *testing.T) {
	if got, err := Known(nil); err != nil || got != nil {
		t.Fatalf("Known(nil) = (%v, %v), want (nil, nil)", got, err)
	}
	if got, err := Known([]byte{}); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("Known([]) = (%v, %v), want ([], nil)", got, err)
	}
}

func TestKnownCutoffPEMMatrix(t *testing.T) {
	hdr := "-----BEG" + "IN RSA PRIVATE KEY-----"
	line1 := rep("MIIEowIBAAKCAQEA", 4)
	line2 := rep("abcd1234EFGH5678", 4)
	shortTail := "aB3cd9"

	prefixes := []struct {
		name string
		fn   func(int) string
	}{
		{"none", func(int) string { return "" }},
		{"tab_num", func(i int) string { return fmt.Sprintf("     %d\t", i+1) }},
		{"arrow_num", func(i int) string { return fmt.Sprintf("     %d→", i+1) }},
		{"mail_quote", func(int) string { return "> " }},
		{"diff_plus", func(int) string { return "+" }},
		{"grep_n", func(i int) string { return fmt.Sprintf("a.key:%d:", 12+i) }},
		{"four_spaces", func(int) string { return "    " }},
	}

	for _, withHeaders := range []bool{false, true} {
		hdrMode := "no_headers"
		if withHeaders {
			hdrMode = "with_headers"
		}
		for _, p := range prefixes {
			lines := []string{p.fn(0) + hdr}
			idx := 1
			if withHeaders {
				lines = append(lines,
					p.fn(idx)+"Proc-Type: 4,ENCRYPTED",
					p.fn(idx+1)+"DEK-Info: AES-128-CBC,0011223344556677",
					p.fn(idx+2)+"",
				)
				idx += 3
			}
			lines = append(lines,
				p.fn(idx)+line1,
				p.fn(idx+1)+line2,
				p.fn(idx+2)+shortTail,
			)
			raw := strings.Join(lines, "\n")
			innerJSON, err := json.Marshal(map[string]string{"text": raw})
			if err != nil {
				t.Fatalf("marshal inner json: %v", err)
			}
			outerJSON, err := json.Marshal(map[string]string{"outer": string(innerJSON)})
			if err != nil {
				t.Fatalf("marshal outer json: %v", err)
			}

			wraps := []struct {
				name string
				in   []byte
				mode int // 0=text, 1=json, 2=json-in-json
			}{
				{"text", []byte(raw), 0},
				{"json", innerJSON, 1},
				{"json_in_json", outerJSON, 2},
			}
			for _, w := range wraps {
				t.Run(hdrMode+"/"+p.name+"/"+w.name, func(t *testing.T) {
					got, err := Known(w.in)
					if err != nil {
						t.Fatalf("Known() error = %v", err)
					}
					if !bytes.Contains(got, []byte("[REDACTED:private-key]")) {
						t.Fatalf("Known() missing private-key placeholder")
					}
					if bytes.Contains(got, []byte(line1)) || bytes.Contains(got, []byte(line2)) || bytes.Contains(got, []byte(shortTail)) {
						t.Fatalf("Known() left private key content in output")
					}
					switch w.mode {
					case 1:
						if !json.Valid(got) {
							t.Fatalf("Known() broke valid JSON")
						}
						var obj struct {
							Text string `json:"text"`
						}
						if err := json.Unmarshal(got, &obj); err != nil {
							t.Fatalf("unmarshal JSON: %v", err)
						}
						if strings.Contains(obj.Text, line1) || strings.Contains(obj.Text, line2) || strings.Contains(obj.Text, shortTail) {
							t.Fatalf("Known() left private key content in unmarshaled JSON text")
						}
					case 2:
						if !json.Valid(got) {
							t.Fatalf("Known() broke outer valid JSON")
						}
						var outer struct {
							Outer string `json:"outer"`
						}
						if err := json.Unmarshal(got, &outer); err != nil {
							t.Fatalf("unmarshal outer JSON: %v", err)
						}
						if !json.Valid([]byte(outer.Outer)) {
							t.Fatalf("Known() broke inner valid JSON")
						}
						var inner struct {
							Text string `json:"text"`
						}
						if err := json.Unmarshal([]byte(outer.Outer), &inner); err != nil {
							t.Fatalf("unmarshal inner JSON: %v", err)
						}
						if strings.Contains(inner.Text, line1) || strings.Contains(inner.Text, line2) || strings.Contains(inner.Text, shortTail) {
							t.Fatalf("Known() left private key content in double-unmarshaled JSON text")
						}
					}
					got2, err := Known(got)
					if err != nil || !bytes.Equal(got, got2) {
						t.Fatalf("Known() is not idempotent")
					}
				})
			}
		}
	}
}

func TestKnownCutoffPEMTrailingText(t *testing.T) {
	hdr := "-----BEG" + "IN RSA PRIVATE KEY-----"
	line1 := rep("MIIEowIBAAKCAQEA", 4)
	line2 := rep("abcd1234EFGH5678", 4)
	trailing := "\nThe command failed with ErrConnectionRefusedByPeer again"

	raw := hdr + "\n" + line1 + "\n" + line2 + trailing
	wantRaw := "[REDACTED:private-key]" + trailing
	gotRaw, err := Known([]byte(raw))
	if err != nil {
		t.Fatalf("Known(raw) error = %v", err)
	}
	if string(gotRaw) != wantRaw {
		t.Fatalf("Known(raw) mismatch (len got=%d want=%d, hasPlaceholder=%v)", len(gotRaw), len(wantRaw), bytes.Contains(gotRaw, []byte("[REDACTED:private-key]")))
	}
	if bytes.Contains(gotRaw, []byte(line1)) || bytes.Contains(gotRaw, []byte(line2)) {
		t.Fatalf("Known(raw) left key line in output")
	}

	inJSON, _ := json.Marshal(map[string]string{"text": raw})
	wantJSON, _ := json.Marshal(map[string]string{"text": wantRaw})
	gotJSON, err := Known(inJSON)
	if err != nil {
		t.Fatalf("Known(json) error = %v", err)
	}
	if !json.Valid(gotJSON) {
		t.Fatalf("Known(json) broke valid JSON")
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("Known(json) mismatch (len got=%d want=%d)", len(gotJSON), len(wantJSON))
	}
	if bytes.Contains(gotJSON, []byte(line1)) || bytes.Contains(gotJSON, []byte(line2)) {
		t.Fatalf("Known(json) left key line in output")
	}
}

func TestKnownPEMAdversarialTiming(t *testing.T) {
	hdr := "-----BEG" + "IN RSA PRIVATE KEY-----"
	cases := []struct {
		name string
		body string
	}{
		{"a_dash_1_dash", strings.Repeat("a-1-", 100000)},
		{"1_colon", strings.Repeat("1:", 200000)},
		{"newlines", strings.Repeat("\n", 400000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(hdr + tc.body)
			start := time.Now()
			got, err := Known(in)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("Known() error = %v", err)
			}
			// Limit catches quadratic work or hangs, not to measure speed.
			if elapsed >= 30*time.Second {
				t.Fatalf("Known() took %v, want < 30s", elapsed)
			}
			if !bytes.Equal(got, in) {
				t.Fatalf("Known() unexpectedly modified adversarial input (len got=%d want=%d)", len(got), len(in))
			}
		})
	}
}

func TestKnownPGPHeaderKeys(t *testing.T) {
	beginHdr := "-----BEG" + "IN PGP PRIVATE KEY BLOCK-----"
	endFtr := "-----EN" + "D PGP PRIVATE KEY BLOCK-----"
	line1 := rep("MIIEowIBAAKCAQEA", 4)
	line2 := rep("abcd1234EFGH5678", 4)

	headers := []struct {
		name string
		line string
	}{
		{"version_parens", "Version: GnuPG v1.4.11 (GNU/Linux)"},
		{"comment_apostrophe", "Comment: Sam's key"},
	}

	for _, h := range headers {
		modes := []struct {
			name string
			pgp  string
		}{
			{"with_end", beginHdr + "\n" + h.line + "\n\n" + line1 + "\n" + line2 + "\n=aB3c\n" + endFtr},
			{"cutoff", beginHdr + "\n" + h.line + "\n\n" + line1 + "\n" + line2},
		}
		for _, m := range modes {
			jsonIn, err := json.Marshal(map[string]string{"text": m.pgp})
			if err != nil {
				t.Fatalf("%s/%s: marshal json: %v", h.name, m.name, err)
			}
			jsonWant, err := json.Marshal(map[string]string{"text": "[REDACTED:private-key]"})
			if err != nil {
				t.Fatalf("%s/%s: marshal want json: %v", h.name, m.name, err)
			}

			cases := []struct {
				name   string
				in     []byte
				want   []byte
				isJSON bool
			}{
				{"text", []byte("before\n" + m.pgp + "\nafter"), []byte("before\n[REDACTED:private-key]\nafter"), false},
				{"json", jsonIn, jsonWant, true},
			}
			for _, tc := range cases {
				t.Run(h.name+"/"+m.name+"/"+tc.name, func(t *testing.T) {
					got, err := Known(tc.in)
					if err != nil {
						t.Fatalf("%s/%s/%s: Known() error = %v", h.name, m.name, tc.name, err)
					}
					if !bytes.Equal(got, tc.want) {
						t.Fatalf("%s/%s/%s: Known() mismatch (len got=%d want=%d, hasPlaceholder=%v)",
							h.name, m.name, tc.name, len(got), len(tc.want), bytes.Contains(got, []byte("[REDACTED:private-key]")))
					}
					if bytes.Contains(got, []byte(line1)) || bytes.Contains(got, []byte(line2)) {
						t.Fatalf("%s/%s/%s: Known() left PGP key line in output", h.name, m.name, tc.name)
					}
					if tc.isJSON && !json.Valid(got) {
						t.Fatalf("%s/%s/%s: Known() broke valid JSON line", h.name, m.name, tc.name)
					}
					got2, err := Known(got)
					if err != nil {
						t.Fatalf("%s/%s/%s: second Known() error = %v", h.name, m.name, tc.name, err)
					}
					if !bytes.Equal(got, got2) {
						t.Fatalf("%s/%s/%s: Known() is not idempotent", h.name, m.name, tc.name)
					}
				})
			}
		}
	}

	nonKey := beginHdr + "\nComment: see below (really)\n\nThis is an ordinary sentence explaining how keys look."
	nonKeyJSON, err := json.Marshal(map[string]string{"text": nonKey})
	if err != nil {
		t.Fatalf("non_key: marshal json: %v", err)
	}
	for _, tc := range []struct {
		name   string
		in     []byte
		isJSON bool
	}{
		{"text", []byte(nonKey), false},
		{"json", nonKeyJSON, true},
	} {
		t.Run("non_key_comment_parens/"+tc.name, func(t *testing.T) {
			got, err := Known(tc.in)
			if err != nil {
				t.Fatalf("non_key_comment_parens/%s: Known() error = %v", tc.name, err)
			}
			if !bytes.Equal(got, tc.in) {
				t.Fatalf("non_key_comment_parens/%s: Known() modified non-key text (len got=%d want=%d)", tc.name, len(got), len(tc.in))
			}
			if tc.isJSON && !json.Valid(got) {
				t.Fatalf("non_key_comment_parens/%s: Known() broke valid JSON line", tc.name)
			}
		})
	}
}

func BenchmarkKnown20MB(b *testing.B) {
	const target = 20 << 20
	cleanLine := []byte(`{"type":"assistant","sessionId":"sess-bench-1","timestamp":"2026-01-12T08:00:00Z","message":{"role":"assistant","text":"Checked the build logs and verified unit tests pass without regressions."}}` + "\n")
	key := "gh" + "p_" + rep("aB34", 9)
	keyLine := []byte(`{"type":"user","sessionId":"sess-bench-1","timestamp":"2026-01-12T08:01:00Z","message":{"role":"user","text":"env sample ` + key + `"}}` + "\n")

	buf := make([]byte, 0, target+len(cleanLine))
	for i := 0; len(buf) < target; i++ {
		if i%500 == 499 {
			buf = append(buf, keyLine...)
		} else {
			buf = append(buf, cleanLine...)
		}
	}
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := Known(buf)
		if err != nil {
			b.Fatalf("Known() error = %v", err)
		}
		if len(out) == 0 {
			b.Fatalf("unexpected empty output")
		}
	}
}
