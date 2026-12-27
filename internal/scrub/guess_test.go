package scrub

import (
	"encoding/base64"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuessKind1Tokens(t *testing.T) {
	// Made-up JWT with header {"alg":"none","typ":"JWT"}, payload {"sub":"demo-user-99"}, and made-up sig.
	jwt := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"demo-user-99","iat":1700000000}`)) + "." +
		"fAkEsIgNaTuRe_0123456789abcdef"

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "jwt_with_surrounding_words",
			in:   "received token " + jwt + " from gateway.",
			want: "received token [REDACTED:jwt] from gateway.",
		},
		{
			name: "jwt_at_end_keeps_period",
			in:   "header had " + jwt + ".",
			want: "header had [REDACTED:jwt].",
		},
		{
			name: "google_ya29_token",
			in:   "oauth=ya29.a0FakeDemoToken_9876543210XyZ done",
			want: "oauth=[REDACTED:google_token] done",
		},
		{
			name: "google_ya29_trailing_period",
			in:   "saw ya29.a0FakeDemoToken_9876543210XyZ.",
			want: "saw [REDACTED:google_token].",
		},
		{
			name: "google_refresh_token",
			in:   "refresh 1//0gFakeRefresh_Token9876543210 okay",
			want: "refresh [REDACTED:google_token] okay",
		},
		{
			name: "jwt_prefixed_by_word_not_matched",
			in:   "prefix" + jwt,
			want: "prefix" + jwt,
		},
		{
			name: "google_refresh_in_double_slash_path",
			in:   "https://example.invalid/1//0gFakeRefresh_Token",
			want: "https://example.invalid/1//0gFakeRefresh_Token",
		},
		{
			name: "jwt_placeholder_kept",
			in:   "token eyJexample.eyJexample.xxxx",
			want: "token eyJexample.eyJexample.xxxx",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Guess(tc.in)
			if err != nil {
				t.Fatalf("Guess() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Guess() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGuessKind2AuthHeaders(t *testing.T) {
	basicValid := base64.StdEncoding.EncodeToString([]byte("alice:fakePass99"))
	basicNoColon := base64.StdEncoding.EncodeToString([]byte("justaword"))
	basicPlaceholder := base64.StdEncoding.EncodeToString([]byte("alice:changeme"))
	basicEmptyPass := base64.StdEncoding.EncodeToString([]byte("alice:"))

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "bearer_header",
			in:   "Authorization: Bearer tok_9f8e7d6c5b4a3210 today",
			want: "Authorization: Bearer [REDACTED:bearer] today",
		},
		{
			name: "bearer_lowercase_trailing_period",
			in:   "sent bearer ab12cd34ef56.",
			want: "sent bearer [REDACTED:bearer].",
		},
		{
			name: "bearer_plain_word_kept",
			in:   "the bearer token was revoked",
			want: "the bearer token was revoked",
		},
		{
			name: "bearer_hyphen_prefix_kept",
			in:   "non-bearer ab12cd34ef56",
			want: "non-bearer ab12cd34ef56",
		},
		{
			name: "authorization_token_header",
			in:   "Authorization: token zq9x8c7v6b5n4m ok",
			want: "Authorization: token [REDACTED:auth_token] ok",
		},
		{
			name: "authorization_token_lowercase",
			in:   "authorization:token K8mN2pQ9rS4t!",
			want: "authorization:token [REDACTED:auth_token]!",
		},
		{
			name: "authorization_token_spaced_lowercase",
			in:   "authorization: token K8mN2pQ9rS4t done",
			want: "authorization: token [REDACTED:auth_token] done",
		},
		{
			name: "basic_valid_user_pass",
			in:   "Authorization: Basic " + basicValid + " sent",
			want: "Authorization: Basic [REDACTED:basic_auth] sent",
		},
		{
			name: "basic_no_colon_kept",
			in:   "Basic " + basicNoColon + " kept",
			want: "Basic " + basicNoColon + " kept",
		},
		{
			name: "basic_placeholder_pass_kept",
			in:   "Basic " + basicPlaceholder + " kept",
			want: "Basic " + basicPlaceholder + " kept",
		},
		{
			name: "basic_empty_pass_kept",
			in:   "Basic " + basicEmptyPass + " kept",
			want: "Basic " + basicEmptyPass + " kept",
		},
		{
			name: "basic_plain_word_kept",
			in:   "basic authentication failed",
			want: "basic authentication failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Guess(tc.in)
			if err != nil {
				t.Fatalf("Guess() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Guess() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGuessKind3URLPasswords(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "postgres_url",
			in:   "connect postgres://appuser:s3cr3tPass!@db.local:5432/main now",
			want: "connect postgres://appuser:[REDACTED:url_password]@db.local:5432/main now",
		},
		{
			name: "https_url",
			in:   "curl https://alice:FakePass42@example.invalid/api/v1",
			want: "curl https://alice:[REDACTED:url_password]@example.invalid/api/v1",
		},
		{
			name: "redis_url",
			in:   "url=redis://default:r3d1sPw9@cache.local:6379/0",
			want: "url=redis://default:[REDACTED:url_password]@cache.local:6379/0",
		},
		{
			name: "url_without_password_at_in_path",
			in:   "https://example.invalid/users/@alice:notes",
			want: "https://example.invalid/users/@alice:notes",
		},
		{
			name: "postgres_url_dollar_password",
			in:   "postgres://appuser:$ecret99!@db.local:5432/main",
			want: "postgres://appuser:[REDACTED:url_password]@db.local:5432/main",
		},
		{
			name: "url_without_userinfo",
			in:   "visit https://example.invalid:8443/health",
			want: "visit https://example.invalid:8443/health",
		},
		{
			name: "jdbc_postgres_url",
			in:   "jdbc:postgresql://appuser:s3cr3tPass!@db.local:5432/main",
			want: "jdbc:postgresql://appuser:[REDACTED:url_password]@db.local:5432/main",
		},
		{
			name: "dsn_postgres_url",
			in:   "dsn:postgres://appuser:s3cr3tPass!@db.local:5432/main",
			want: "dsn:postgres://appuser:[REDACTED:url_password]@db.local:5432/main",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Guess(tc.in)
			if err != nil {
				t.Fatalf("Guess() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Guess() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGuessKind4Assignments(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"password_eq_unquoted", "set password=mYp4ssWord now", "set password=[REDACTED:secret] now"},
		{"passwd_colon_dq", `config {"passwd": "p4ssValue"} end`, `config {"passwd": "[REDACTED:secret]"} end`},
		{"passphrase_arrow_sq", "auth passphrase => 'phrase99ok' done", "auth passphrase => '[REDACTED:secret]' done"},
		{"secret_eq_bq", "export secret=`sec987val` ok", "export secret=`[REDACTED:secret]` ok"},
		{"client_secret_colon", "client_secret: cS3cr3tVal9.", "client_secret: [REDACTED:secret]."},
		{"api_key_eq", "api_key=ak9x8z7y6w5 ok", "api_key=[REDACTED:secret] ok"},
		{"access_key_colon_dq", `access_key: "keyA1B2C3" ok`, `access_key: "[REDACTED:secret]" ok`},
		{"private_key_walrus", "private_key := pk77aabb ok", "private_key := [REDACTED:secret] ok"},
		{"token_eq", "token=t0k3nVal ok", "token=[REDACTED:secret] ok"},
		{"access_token_arrow", "access_token => at44zz88 ok", "access_token => [REDACTED:secret] ok"},
		{"refresh_token_dq", `refresh_token="rt55qq11" ok`, `refresh_token="[REDACTED:secret]" ok`},
		{"comparison_double_eq_kept", "if token == expected1 then", "if token == expected1 then"},
		{"trailing_period_kept", "using password=pass99word.", "using password=[REDACTED:secret]."},
		{"dollar_prefixed_password_not_placeholder", "password=$p4ss!word", "password=[REDACTED:secret]"},
		{"angle_prefixed_password_not_placeholder", "password=<x>s3cr3tPass9", "password=[REDACTED:secret]"},
		{"query_string_stops_at_amp", "https://example.invalid/cb?access_token=tok9x8z7y6w5&next=home", "https://example.invalid/cb?access_token=[REDACTED:secret]&next=home"},
		{"quoted_shell_single", "curl -d 'password=mYp4ssWord'", "curl -d 'password=[REDACTED:secret]'"},
		{"quoted_docker_env_double", `docker run -e "api_key=ak9x8z7y6w5" img`, `docker run -e "api_key=[REDACTED:secret]" img`},
		{"quoted_go_error_literal", `errors.New("token: t0k3nVal")`, `errors.New("token: [REDACTED:secret]")`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Guess(tc.in)
			if err != nil {
				t.Fatalf("Guess() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Guess() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGuessKind5HighEntropy(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "three_classes_high_entropy",
			in:   "found kQ9mZ2vR7pL4xT8wN1bC6fH3jD5sG0yA here",
			want: "found [REDACTED:high_entropy] here",
		},
		{
			name: "two_classes_lower_digit_high_entropy",
			in:   "key 9k3m7q2x5p8r1t4v6w0z3n7b2f5h8j1d done",
			want: "key [REDACTED:high_entropy] done",
		},
		{
			name: "two_classes_upper_digit_high_entropy",
			in:   "key 9K3M7Q2X5P8R1T4V6W0Z3N7B2F5H8J1D done",
			want: "key [REDACTED:high_entropy] done",
		},
		{
			name: "short_token_kept",
			in:   "short kQ9mZ2vR7pL4xT8wN1bC6fH3jD5sG0y here",
			want: "short kQ9mZ2vR7pL4xT8wN1bC6fH3jD5sG0y here",
		},
		{
			name: "low_entropy_three_classes_kept",
			in:   "low aaaaaaaaaaaaaaaaBBBBBBBBBBBBBBBB11111111 end",
			want: "low aaaaaaaaaaaaaaaaBBBBBBBBBBBBBBBB11111111 end",
		},
		{
			name: "letters_only_high_entropy_kept",
			in:   "letters aBcDeFgHiJkLmNoPqRsTuVwXyZaBcDeFgH end",
			want: "letters aBcDeFgHiJkLmNoPqRsTuVwXyZaBcDeFgH end",
		},
		{
			name: "two_classes_below_4_4_kept",
			in:   "two aaaaabbbbbcccccdddddeeeee111112222233333 end",
			want: "two aaaaabbbbbcccccdddddeeeee111112222233333 end",
		},
		{
			name: "double_slash_no_path_still_redacted",
			in:   "weird: //kQ9mZ2vR7pL4xT8wN1bC6fH3jD5sG0yA end",
			want: "weird: [REDACTED:high_entropy] end",
		},
		{
			name: "word_prefixed_high_entropy_redacted",
			in:   "key api_prod_kQ9mZ2vR7pL4xT8wN1bC6fH3jD5sG0yA done",
			want: "key [REDACTED:high_entropy] done",
		},
		{
			name: "base64_with_slashes_redacted",
			in:   "key aB3dE5fG7h/I9jK1lM3nO5p/Q7rS9tU1vW3xY5z0 done",
			want: "key [REDACTED:high_entropy] done",
		},
		{
			name: "two_classes_between_4_0_and_4_4_kept",
			in:   "two a9k2m7q4w1e8r3t6y5u0a9k2m7q4w1e8r3t6y5u0 end",
			want: "two a9k2m7q4w1e8r3t6y5u0a9k2m7q4w1e8r3t6y5u0 end",
		},
		{
			name: "three_classes_between_4_0_and_4_4_redacted",
			in:   "three A9k2m7q4w1e8r3t6y5u0A9k2m7q4w1e8r3t6y5u0 end",
			want: "three [REDACTED:high_entropy] end",
		},
	}
	if ent := shannonEntropy("a9k2m7q4w1e8r3t6y5u0a9k2m7q4w1e8r3t6y5u0"); ent <= 4.0 || ent >= 4.4 {
		t.Fatalf("boundary token entropy = %f, want strictly between 4.0 and 4.4", ent)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Guess(tc.in)
			if err != nil {
				t.Fatalf("Guess() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Guess() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGuessStaysReadable(t *testing.T) {
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
	jpgBytes := []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xff\xdb\x00C\x00\x08\x06\x06\x07\x06\x05\x08")
	gifBytes := []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\xff\xff\xff\x00\x00\x00!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00")
	webpBytes := []byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x000\x01\x00\x9d\x01*\x01\x00\x01\x00\x02\x004%")

	cases := []struct {
		category string
		text     string
	}{
		// Placeholders (3+ per style).
		{"placeholder", "api_key=example_key_12345"},
		{"placeholder", "password=your-password-123"},
		{"placeholder", "secret=changeme123"},
		{"placeholder", "token=xxxxxxxxxxxx1234"},
		{"placeholder", "password=<your-token-1>"},
		{"placeholder", "api_key=$MY_API_KEY_1"},
		{"placeholder", "api_key=${MY_API_KEY_1}"},
		{"placeholder", "token eyJexample.eyJexample.xxxx"},
		{"placeholder", "Bearer <token-value>"},
		{"placeholder", "postgres://user:<password>@db.local/app"},
		{"placeholder", "https://user:$DB_PASS@db.local/app"},

		// Values in 4 without both a letter and a digit.
		{"assign_no_mixed_alnum", "password=correcthorsebatterystaple"},
		{"assign_no_mixed_alnum", "api_key=1234567890123456"},
		{"assign_no_mixed_alnum", `token="just_plain_letters"`},
		{"assign_no_mixed_alnum", "secret: 999888777"},

		// Git hashes, checksums, and UUIDs (3+ each).
		{"git_hash", "commit 3174e3067dad5ce06147a6ebbca6066208d01962 merged"},
		{"git_hash", "blob e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"git_hash", "mixed A1b2C3d4E5f60718293a4B5c6D7e8F9012345678"},
		{"checksum", "integrity sha256-47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU"},
		{"checksum", "sum sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"},
		{"checksum", "go.sum h1:kQ9mZ2vR7pL4xT8wN1bC6fH3jD5sG0yA1234567890"},
		{"uuid", "session 550e8400-e29b-41d4-a716-446655440000 opened"},
		{"uuid", "id 6ba7b810-9dad-11d1-80b4-00c04fd430c8 ok"},
		{"uuid", "req f47ac10b-58cc-4372-a567-0e02b2c3d479 done"},

		// File paths (3+).
		{"file_path", "open /var/log/application/service-2026/output.log"},
		{"file_path", "open /var/log/AppService-2026/ReleaseBuild_v2/output.log"},
		{"file_path", "read builds/AppService-2026/ReleaseBuild_v2/output.log"},
		{"file_path", "dir builds/AppService-2026/ReleaseBuild_v2/artifacts"},
		{"file_path", "read ./internal/source/claude/transcript_reader.go"},
		{"file_path", "path ~/projects/demo-app/cmd/server/main_v2.go"},
		{"file_path", "password=/etc/ssl/private/service1.key"},
		{"file_path", "secret=certs/prod/v2/client.pem"},
		{"file_path", "password=builds/AppService-2026/ReleaseBuild_v2/output.log"},
		{"file_path", "open /var/log/MyApp-2026/GoServer_v2/output.log"},
		{"file_path", "open /usr/local/HTTPServer/ReleaseV2/ConfigLoader/output.log"},
		{"file_path", "/home/a/.claude/projects/x/3f2b8c1d-1a1b-4c2d-8e3f-9a4b5c5d6e7f/notes/2026-12-25-plan-v2.md"},
		{"file_path", "/var/cache/3f2b8c1d-1a1b-4c2d-8e3f-9a4b5c5d6e7f/out"},
		{"file_path", "/home/a/work/repo/commits/3174e3067dad5ce06147a6ebbca6066208d01962/patch-2026-12-25-v2"},
		{"file_path", "/home/a/Projects/Release-rc1/Build-v2/Output-2026-12-25-v3/Notes"},

		// Long names made of words (3+).
		{"word_name", "func test_reader_keeps_cut_off_line(t *testing.T)"},
		{"word_name", "call ReadTranscriptFromRawStoreOrSource(ctx, id)"},
		{"word_name", "handler ParseHTTP2RequestFromV2RawStoreNow(req)"},
		{"word_name", "check verify_session_index_row_v2_matches_raw"},

		// Known IDs like toolu_ and msg_ (3+).
		{"known_id", "call toolu_01AbCdEfGhIjKlMnOpQrStUvWxYz1234"},
		{"known_id", "reply msg_01XyZ9wVuTsRqPoNmLkJiHgFeDcBa5678"},
		{"known_id", "req_9k3m7q2x5p8r1t4v6w0z3n7b2f5h8j1d"},

		// Alphabets written out (3+).
		{"alphabet", "base64 ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"},
		{"alphabet", "base36 0123456789abcdefghijklmnopqrstuvwxyz"},
		{"alphabet", "crockford 0123456789ABCDEFGHJKMNPQRSTVWXYZ"},
		{"alphabet", "base58 123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"},

		// Base64 decoding to readable text (3+).
		{"b64_text", "note " + base64.RawStdEncoding.EncodeToString([]byte("Hello world! This is readable plain text."))},
		{"b64_text", "json " + base64.RawURLEncoding.EncodeToString([]byte(`{"greeting":"good morning from tests"}`))},
		{"b64_text", "lines " + base64.RawStdEncoding.EncodeToString([]byte("line one\nline two\nline three here!"))},

		// Base64 decoding to images (3+).
		{"b64_image", "png " + base64.RawStdEncoding.EncodeToString(pngBytes)},
		{"b64_image", "jpg " + base64.RawStdEncoding.EncodeToString(jpgBytes)},
		{"b64_image", "gif " + base64.RawStdEncoding.EncodeToString(gifBytes)},
		{"b64_image", "webp " + base64.RawStdEncoding.EncodeToString(webpBytes)},

		// Text already holding [REDACTED:...] (3+).
		{"existing_redacted", "Authorization: Bearer [REDACTED:jwt]"},
		{"existing_redacted", "password=[REDACTED:secret] and token=[REDACTED:high_entropy]"},
		{"existing_redacted", "postgres://alice:[REDACTED:url_password]@db.local/main"},
		{"existing_redacted", "kept [REDACTED:known_key] verbatim"},
	}

	for _, tc := range cases {
		t.Run(tc.category+"/"+tc.text[:min(len(tc.text), 24)], func(t *testing.T) {
			got, err := Guess(tc.text)
			if err != nil {
				t.Fatalf("Guess(%q) error = %v", tc.text, err)
			}
			if got != tc.text {
				t.Errorf("Guess() altered readable text:\n  in:   %q\n  got:  %q", tc.text, got)
			}
		})
	}
}

func TestGuessRandomTokens(t *testing.T) {
	const (
		alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		total    = 1000
		length   = 40
		wantMin  = 930
	)
	rng := rand.New(rand.NewSource(42))
	buf := make([]byte, length)
	replaced := 0
	for i := 0; i < total; i++ {
		for j := 0; j < length; j++ {
			buf[j] = alphabet[rng.Intn(len(alphabet))]
		}
		tok := string(buf)
		in := "value " + tok + " end"
		got, err := Guess(in)
		if err != nil {
			t.Fatalf("Guess(%q) error = %v", in, err)
		}
		if got != in {
			replaced++
		}
	}
	t.Logf("replaced %d/%d random 40-char tokens", replaced, total)
	if replaced < wantMin {
		t.Fatalf("replaced %d/%d random tokens, want at least %d", replaced, total, wantMin)
	}
}

func TestGuessRandomKeysAndBehindUUIDFolder(t *testing.T) {
	const (
		alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		total    = 100
		wantMin  = 85
		uuidDir  = "/home/a/3f2b8c1d-1a1b-4c2d-8e3f-9a4b5c5d6e7f/"
	)
	mixedKey := func(rng *rand.Rand, n int) string {
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return string(buf)
	}
	b64Key := func(rng *rand.Rand) string {
		raw := make([]byte, 30)
		rng.Read(raw)
		return base64.StdEncoding.EncodeToString(raw)
	}
	kinds := []struct {
		name string
		seed int64
		gen  func(*rand.Rand) string
	}{
		{name: "mixed_40", seed: 101, gen: func(r *rand.Rand) string { return mixedKey(r, 40) }},
		{name: "mixed_64", seed: 202, gen: func(r *rand.Rand) string { return mixedKey(r, 64) }},
		{name: "base64_30b", seed: 303, gen: b64Key},
	}
	places := []struct {
		name   string
		format func(string) string
	}{
		{name: "standalone", format: func(k string) string { return "value " + k + " end" }},
		{name: "behind_uuid_folder", format: func(k string) string { return uuidDir + k }},
	}
	for _, kind := range kinds {
		for _, place := range places {
			t.Run(kind.name+"/"+place.name, func(t *testing.T) {
				rng := rand.New(rand.NewSource(kind.seed))
				caught := 0
				for i := 0; i < total; i++ {
					key := kind.gen(rng)
					in := place.format(key)
					got, err := Guess(in)
					if err != nil {
						t.Fatalf("Guess(%q) error = %v", in, err)
					}
					if got != in && !strings.Contains(got, key) {
						caught++
					}
				}
				t.Logf("caught %d/%d", caught, total)
				if caught < wantMin {
					t.Fatalf("caught %d/%d keys, want at least %d", caught, total, wantMin)
				}
			})
		}
	}
}

func TestGuessRandomKeysAtEndOfLongURL(t *testing.T) {
	const (
		alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		prefix   = "https://api.example.com/integrations/webhooks/incoming/notifications/"
		total    = 100
		wantMin  = 75
	)
	for _, tc := range []struct {
		name   string
		length int
		seed   int64
	}{
		{name: "mixed_32", length: 32, seed: 404},
		{name: "mixed_40", length: 40, seed: 505},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rng := rand.New(rand.NewSource(tc.seed))
			buf := make([]byte, tc.length)
			caught := 0
			for i := 0; i < total; i++ {
				for j := range buf {
					buf[j] = alphabet[rng.Intn(len(alphabet))]
				}
				key := string(buf)
				in := prefix + key
				got, err := Guess(in)
				if err != nil {
					t.Fatalf("Guess(%q) error = %v", in, err)
				}
				if got != in && !strings.Contains(got, key) {
					caught++
				}
			}
			t.Logf("caught %d/%d", caught, total)
			if caught < wantMin {
				t.Fatalf("caught %d/%d keys, want at least %d", caught, total, wantMin)
			}
		})
	}
}

func TestGuessRepoCorpus(t *testing.T) {
	root := filepath.Join("..", "..")
	total := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".md") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if strings.HasPrefix(relSlash, "internal/scrub/") && strings.HasSuffix(relSlash, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		orig := string(data)
		got, err := Guess(orig)
		if err != nil {
			t.Errorf("Guess(%s) error = %v", relSlash, err)
			return nil
		}
		if got == orig {
			return nil
		}
		origLines := strings.Split(orig, "\n")
		gotLines := strings.Split(got, "\n")
		for i := 0; i < len(origLines) && i < len(gotLines); i++ {
			if origLines[i] == gotLines[i] {
				continue
			}
			n := strings.Count(gotLines[i], "[REDACTED:") - strings.Count(origLines[i], "[REDACTED:")
			if n < 1 {
				n = 1
			}
			total += n
			t.Logf("%s:%d (%d replacement): %s -> %s", relSlash, i+1, n, strings.TrimSpace(origLines[i]), strings.TrimSpace(gotLines[i]))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}
	t.Logf("total repo corpus replacements: %d", total)
	if total > 5 {
		t.Fatalf("repo corpus replacements = %d, want at most 5", total)
	}
}

func TestGuessIdempotent(t *testing.T) {
	jwt := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"demo-user-99"}`)) + "." +
		"fAkEsIgNaTuRe_0123456789abcdef"
	basicValid := base64.StdEncoding.EncodeToString([]byte("alice:fakePass99"))

	samples := []string{
		"",
		"plain readable sentence",
		"jwt " + jwt + " and ya29.a0FakeDemoToken_9876543210XyZ",
		"Authorization: Bearer tok_9f8e7d6c5b4a3210; Authorization: Basic " + basicValid,
		"Authorization: token zq9x8c7v6b5n4m",
		"postgres://appuser:s3cr3tPass!@db.local:5432/main",
		`password="p4ssWord9" api_key=ak9x8z7y6w5 token => 't0k3nVal'`,
		"kQ9mZ2vR7pL4xT8wN1bC6fH3jD5sG0yA and 9k3m7q2x5p8r1t4v6w0z3n7b2f5h8j1d",
		"existing [REDACTED:jwt] and password=[REDACTED:secret] and Bearer [REDACTED:bearer]",
		"commit 3174e3067dad5ce06147a6ebbca6066208d01962 ReadTranscriptFromRawStoreOrSource",
	}
	for _, s := range samples {
		once, err := Guess(s)
		if err != nil {
			t.Fatalf("first Guess(%q) error = %v", s, err)
		}
		twice, err := Guess(once)
		if err != nil {
			t.Fatalf("second Guess(%q) error = %v", once, err)
		}
		if twice != once {
			t.Errorf("Guess not idempotent:\n  in:    %q\n  once:  %q\n  twice: %q", s, once, twice)
		}
	}
}

func TestGuessLargeBase64Performance(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	raw := make([]byte, 300_000)
	if _, err := rng.Read(raw); err != nil {
		t.Fatalf("rng.Read() error = %v", err)
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	var b strings.Builder
	b.Grow(len(encoded) + len(encoded)/76 + 1)
	for i := 0; i < len(encoded); i += 76 {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(encoded[i:min(i+76, len(encoded))])
	}
	in := b.String()

	start := time.Now()
	got, err := Guess(in)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Guess() error = %v", err)
	}
	t.Logf("processed %d base64 chars in %v", len(encoded), elapsed)
	if redacted := strings.Count(got, "[REDACTED:high_entropy]"); redacted <= 4000 {
		t.Fatalf("redacted %d high-entropy lines, want > 4000", redacted)
	}
	// Limit catches quadratic work or hangs, not to measure speed.
	if elapsed >= 30*time.Second {
		t.Fatalf("Guess() took %v, want < 30s", elapsed)
	}
}
