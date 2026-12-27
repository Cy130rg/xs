package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"xs/internal/core"
)

func TestVersion(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Version(context.Background(), IO{Out: &out, Err: &errBuf}, nil); code != ExitOK {
		t.Fatalf("Version code = %d, want 0", code)
	}
	if !strings.Contains(out.String(), core.Notice) || !strings.Contains(out.String(), "xs "+BuildVersion) {
		t.Errorf("unexpected version text: %q", out.String())
	}

	out.Reset()
	if code := Version(context.Background(), IO{Out: &out, Err: &errBuf}, []string{"--json"}); code != ExitOK {
		t.Fatalf("Version --json code = %d, want 0", code)
	}
	var got versionOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal version json: %v", err)
	}
	if got.Notice != core.Notice || got.Version != BuildVersion {
		t.Errorf("got %+v", got)
	}

	for _, helpArg := range []string{"-h", "--help"} {
		errBuf.Reset()
		if code := Version(context.Background(), IO{Out: &out, Err: &errBuf}, []string{helpArg}); code != ExitOK {
			t.Errorf("Version %s code = %d, want %d", helpArg, code, ExitOK)
		}
	}

	errBuf.Reset()
	if code := Version(context.Background(), IO{Out: &out, Err: &errBuf}, []string{"--nosuchflag"}); code != ExitUsage {
		t.Errorf("Version --nosuchflag code = %d, want %d", code, ExitUsage)
	}
}
