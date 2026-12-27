package query

import (
	"context"
	"errors"
	"math/rand"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"xs/internal/index"
)

func TestCompileWords(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		// Rule 1: bare words become quoted phrases; multiple words mean all in any order.
		{name: "dot in word", input: "install.sh", want: `"install.sh"`},
		{name: "hash in word", input: "cto#297", want: `"cto#297"`},
		{name: "hyphen in word", input: "what-if", want: `"what-if"`},
		{name: "multiple words", input: "alpha beta", want: `"alpha" "beta"`},

		// Rule 2: quoted phrases stay phrases; unclosed quote runs to end.
		{name: "exact phrase", input: `"an exact phrase"`, want: `"an exact phrase"`},
		{name: "unclosed quote", input: `"unclosed phrase runs to end`, want: `"unclosed phrase runs to end"`},
		{name: "word then unclosed quote", input: `alpha "beta gamma`, want: `"alpha" "beta gamma"`},

		// Rule 3: prefix wildcards; star elsewhere is punctuation.
		{name: "simple prefix", input: "prefix*", want: `"prefix"*`},
		{name: "dotted prefix", input: "inst.pre*", want: `"inst.pre"*`},
		{name: "quoted phrase prefix", input: `"two wor"*`, want: `"two wor"*`},
		{name: "star inside word", input: "a*b", want: `"a*b"`},
		{name: "leading star", input: "*prefix", want: `"*prefix"`},
		{name: "double trailing star", input: "foo**", want: `"foo**"`},
		{name: "punctuation before star", input: "foo.*", want: `"foo.*"`},
		{name: "star inside quotes", input: `"two wor*"`, want: `"two wor*"`},
		{name: "star inside unclosed quote", input: `"two wor*`, want: `"two wor*"`},
		{name: "quoted star before word", input: `"foo"*bar`, want: `"foo" "*bar"`},

		// Rule 4: uppercase AND/OR/NOT between terms keep FTS5 meaning.
		{name: "binary AND", input: "a AND b", want: `"a" AND "b"`},
		{name: "binary OR", input: "a OR b", want: `"a" OR "b"`},
		{name: "binary NOT", input: "a NOT b", want: `"a" NOT "b"`},
		{name: "mixed operators", input: "a OR b AND c NOT d", want: `"a" OR "b" AND "c" NOT "d"`},
		{name: "leading NOT", input: "NOT a", want: `"NOT" "a"`},
		{name: "trailing OR", input: "a OR", want: `"a" "OR"`},
		{name: "bare AND", input: "AND", want: `"AND"`},
		{name: "consecutive AND OR", input: "a AND OR b", want: `"a" "AND" "OR" "b"`},
		{name: "consecutive AND NOT", input: "a AND NOT b", want: `"a" "AND" "NOT" "b"`},
		{name: "lowercase operators", input: "a and b or c not d", want: `"a" "and" "b" "or" "c" "not" "d"`},
		{name: "quoted operator", input: `a "OR" b`, want: `"a" "OR" "b"`},
		{name: "prefix operator", input: "AND*", want: `"AND"*`},

		// Rule 5: other FTS5 syntax is ordinary text.
		{name: "NEAR call", input: "NEAR(a b)", want: `"NEAR(a" "b)"`},
		{name: "NEAR space call", input: "NEAR (a b)", want: `"NEAR" "(a" "b)"`},
		{name: "column prefix", input: "text:alpha", want: `"text:alpha"`},
		{name: "caret", input: "^alpha", want: `"^alpha"`},
		{name: "plus", input: "a+b", want: `"a+b"`},
		{name: "minus", input: "-alpha", want: `"-alpha"`},
		{name: "parens around OR", input: "(alpha OR beta)", want: `"(alpha" OR "beta)"`},
		{name: "brackets and braces", input: "[alpha] {beta}", want: `"[alpha]" "{beta}"`},

		// Rule 6: non-letter/digit pieces and dangling operators dropped; any script.
		{name: "empty", input: "", wantErr: ErrNoWords},
		{name: "whitespace only", input: "   \t\n ", wantErr: ErrNoWords},
		{name: "punctuation only", input: "--- *** ()", wantErr: ErrNoWords},
		{name: "trailing dropped term drops op", input: "foo OR ---", want: `"foo"`},
		{name: "leading dropped term drops op", input: "--- AND foo", want: `"foo"`},
		{name: "both sides dropped", input: "--- OR ---", wantErr: ErrNoWords},
		{name: "middle dropped drops adjacent ops", input: "foo AND --- OR bar", want: `"foo" "bar"`},
		{name: "accented word", input: "café", want: `"café"`},
		{name: "cyrillic word", input: "привет", want: `"привет"`},
		{name: "arabic-indic digits", input: "١٢٣", want: `"١٢٣"`},

		// NUL and broken UTF-8.
		{name: "nul only", input: "\x00", wantErr: ErrNoWords},
		{name: "broken utf8 only", input: "\xff\xfe", wantErr: ErrNoWords},
		{name: "nul inside word", input: "alpha\x00beta", want: `"alpha" "beta"`},
		{name: "broken utf8 inside word", input: "alpha\xffbeta", want: `"alpha" "beta"`},
		{name: "nul inside quotes", input: "\"alpha\x00beta\"", want: `"alpha beta"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CompileWords(tc.input)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("CompileWords(%q) error = %v, want %v", tc.input, err, tc.wantErr)
				}
				if got != "" {
					t.Fatalf("CompileWords(%q) = %q, want empty on error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("CompileWords(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("CompileWords(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func openTestIndex(t *testing.T, turns []string) *index.DB {
	t.Helper()
	ctx := context.Background()
	db, err := index.Open(ctx, filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.SQL().ExecContext(ctx,
		`INSERT INTO sessions (id, source, native_id, engine) VALUES ('example:s1', 'example', 's1', 'example')`,
	); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	for i, text := range turns {
		if _, err := db.SQL().ExecContext(ctx,
			`INSERT INTO turns (session_id, seq, role, text) VALUES ('example:s1', ?, 'user', ?)`,
			i+1, text,
		); err != nil {
			t.Fatalf("insert turn %d: %v", i+1, err)
		}
	}
	return db
}

func TestCompileWordsAgainstIndex(t *testing.T) {
	turns := []string{
		"run install.sh before deploy",          // 1
		"install the helper then run sh script", // 2
		"fixed cto#297 yesterday",               // 3
		"cto talked about 297 items",            // 4
		"explore what-if scenarios",             // 5
		"what happens if we retry",              // 6
		"contains an exact phrase inside",       // 7
		"exact match for this phrase",           // 8
		"inst.prefix and two words here",        // 9
		"alpha only turn",                       // 10
		"beta only turn",                        // 11
		"alpha and beta together",               // 12
		"café menu notes",                       // 13
		"привет мир тест",                       // 14
	}
	db := openTestIndex(t, turns)
	ctx := context.Background()

	querySeqs := func(input string) []int {
		t.Helper()
		compiled, err := CompileWords(input)
		if err != nil {
			t.Fatalf("CompileWords(%q) error = %v", input, err)
		}
		rows, err := db.SQL().QueryContext(ctx,
			`SELECT t.seq FROM turns_fts JOIN turns t ON t.id = turns_fts.rowid WHERE turns_fts MATCH ? ORDER BY t.seq`,
			compiled,
		)
		if err != nil {
			t.Fatalf("MATCH %q (compiled %q) error = %v", input, compiled, err)
		}
		defer rows.Close()

		var got []int
		for rows.Next() {
			var seq int
			if err := rows.Scan(&seq); err != nil {
				t.Fatalf("scan seq: %v", err)
			}
			got = append(got, seq)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows error: %v", err)
		}
		return got
	}

	cases := []struct {
		input string
		want  []int
	}{
		{input: "install.sh", want: []int{1}},
		{input: "cto#297", want: []int{3}},
		{input: "what-if", want: []int{5}},
		{input: `"exact phrase"`, want: []int{7}},
		{input: "inst*", want: []int{1, 2, 9}},
		{input: "inst.pre*", want: []int{9}},
		{input: `"two wor"*`, want: []int{9}},
		{input: "alpha OR beta", want: []int{10, 11, 12}},
		{input: "alpha NOT beta", want: []int{10}},
		{input: "café", want: []int{13}},
		{input: "привет", want: []int{14}},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			got := querySeqs(tc.input)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("query %q matched seqs %v, want %v", tc.input, got, tc.want)
			}
		})
	}

	// Verify FTS5 special syntax inputs execute without error.
	for _, raw := range []string{"NEAR(alpha beta)", "text:alpha", "^alpha", "-alpha", "(alpha)"} {
		_ = querySeqs(raw)
	}
}

func TestCompileWordsFuzzAgainstIndex(t *testing.T) {
	db := openTestIndex(t, []string{
		"run install.sh with café and привет",
		"alpha beta gamma delta 12345",
	})
	ctx := context.Background()
	stmt, err := db.SQL().PrepareContext(ctx, `SELECT count(*) FROM turns_fts WHERE turns_fts MATCH ?`)
	if err != nil {
		t.Fatalf("prepare MATCH: %v", err)
	}
	defer stmt.Close()

	check := func(input string) (bool, error) {
		compiled, err := CompileWords(input)
		if err != nil {
			if !errors.Is(err, ErrNoWords) {
				t.Fatalf("CompileWords(%q) unexpected error = %v, want ErrNoWords", input, err)
			}
			if compiled != "" {
				t.Fatalf("CompileWords(%q) = %q on ErrNoWords", input, compiled)
			}
			return false, nil
		}
		if compiled == "" {
			t.Fatalf("CompileWords(%q) returned empty query with nil error", input)
		}
		var n int
		if err := stmt.QueryRowContext(ctx, compiled).Scan(&n); err != nil {
			t.Fatalf("SQLite error for input %q (compiled %q): %v", input, compiled, err)
		}
		return true, nil
	}

	// Targeted Unicode and combining-mark edge cases.
	for _, edge := range []string{
		`"cafe\u0301"*`,
		"cafe\u0301*",
		"\U000108E0",
		"\U000108E0*",
		"\"",
		"\"*",
		"*",
		"***",
		"\x00\"\xff*",
	} {
		_, _ = check(edge)
	}

	rng := rand.New(rand.NewSource(12345))
	pieces := []string{
		"a", "z", "0", "9", "foo", "bar", "é", "ü", "привет", "١",
		`"`, `*`, `(`, `)`, `[`, `]`, `{`, `}`,
		"AND", "OR", "NOT", "and", "or", "not", "NEAR",
		":", "text:", "^", "+", "-", ".", "#",
		" ", "  ", "\t", "\n",
		"\x00", "\xff", "\xfe", "\x80", "\xc0\xaf", "\xe0\x80",
		"\u0301", "\U000108E0",
	}

	var okCount, emptyCount int
	var b strings.Builder
	for i := 0; i < 5000; i++ {
		b.Reset()
		parts := 1 + rng.Intn(12)
		for j := 0; j < parts; j++ {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		matched, _ := check(b.String())
		if matched {
			okCount++
		} else {
			emptyCount++
		}
	}
	if okCount == 0 || emptyCount == 0 {
		t.Fatalf("expected both valid and ErrNoWords results, got ok=%d empty=%d", okCount, emptyCount)
	}
}
