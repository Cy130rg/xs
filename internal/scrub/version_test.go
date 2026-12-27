package scrub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"testing"
)

func hashGoSource(t *testing.T, name string, src any) []byte {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, token.NewFileSet(), f); err != nil {
		t.Fatalf("print %s: %v", name, err)
	}
	return buf.Bytes()
}

func TestRulesVersionMatchesHash(t *testing.T) {
	files := []string{"known.go", "secrets.go", "guess.go"}
	h := sha256.New()
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(hashGoSource(t, name, data))
	}
	got := hex.EncodeToString(h.Sum(nil))
	expected := map[int]string{
		1: "d39b42c3fdae71c9b8f9e399e036c94fef9dddf93f0acd36e7ba0faf220e495c",
		2: "f29741cce6ce0892c694b0518ceda13731b945ecb49f25ce5aed158130731e83",
		3: "4f4c4a1703387230cc721242710852e108065394714ee8ea707322552243abfa",
	}
	want, ok := expected[RulesVersion]
	if !ok {
		t.Fatalf("RulesVersion %d has no recorded hash (got %s)", RulesVersion, got)
	}
	if got != want {
		t.Fatalf("RulesVersion %d hash = %s, want %s; bump RulesVersion and update expected map if rules changed", RulesVersion, got, want)
	}
}

func TestHashGoSourceIgnoresCommentsDetectsCode(t *testing.T) {
	base := "package scrub\n// comment one\nvar x = 1\n"
	withComment := "package scrub\n/* different\ncomment */\n\nvar x = 1 // trailing\n"
	changedCode := "package scrub\n// comment one\nvar x = 2\n"

	hBase := hashGoSource(t, "a.go", base)
	hComment := hashGoSource(t, "a.go", withComment)
	hCode := hashGoSource(t, "a.go", changedCode)

	if !bytes.Equal(hBase, hComment) {
		t.Fatalf("comment-only change altered output:\nbase: %q\ncomment: %q", hBase, hComment)
	}
	if bytes.Equal(hBase, hCode) {
		t.Fatalf("code change did not alter output: %q", hCode)
	}
}
