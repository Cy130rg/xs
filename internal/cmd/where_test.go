package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"xs/internal/core"
	"xs/internal/testkit"
)

func TestWhere(t *testing.T) {
	home := testkit.Env(t)

	var out, errBuf bytes.Buffer
	code := Where(context.Background(), IO{Out: &out, Err: &errBuf}, []string{"--json"})
	if code != ExitOK {
		t.Fatalf("Where --json code = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	var got whereOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal where json: %v", err)
	}
	if got.Notice != core.Notice {
		t.Errorf("notice = %q, want %q", got.Notice, core.Notice)
	}
	if got.Settings != filepath.Join(home, ".config", "xs") {
		t.Errorf("settings = %q", got.Settings)
	}
	if got.Data != filepath.Join(home, ".local", "share", "xs") {
		t.Errorf("data = %q", got.Data)
	}

	out.Reset()
	errBuf.Reset()
	code = Where(context.Background(), IO{Out: &out, Err: &errBuf}, nil)
	if code != ExitOK {
		t.Fatalf("Where text code = %d, want 0", code)
	}
	if !strings.Contains(out.String(), core.Notice) || !strings.Contains(out.String(), "settings:") {
		t.Errorf("unexpected text output: %q", out.String())
	}

	errBuf.Reset()
	if code := Where(context.Background(), IO{Out: &out, Err: &errBuf}, []string{"--nosuchflag"}); code != ExitUsage {
		t.Errorf("Where --nosuchflag code = %d, want %d", code, ExitUsage)
	}

	for _, helpArg := range []string{"-h", "--help"} {
		errBuf.Reset()
		if code := Where(context.Background(), IO{Out: &out, Err: &errBuf}, []string{helpArg}); code != ExitOK {
			t.Errorf("Where %s code = %d, want %d", helpArg, code, ExitOK)
		}
	}
}
