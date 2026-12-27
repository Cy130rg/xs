package rooms

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBelowRealDarwin(t *testing.T) {
	base := ResolveLinks(t.TempDir())
	upper := filepath.Join(base, "Private")
	lower := filepath.Join(base, "private")
	lowerSub := filepath.Join(lower, "sub")
	sibling := filepath.Join(base, "Privateer")
	if err := os.Mkdir(upper, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", upper, err)
	}

	fiUpper, err := os.Lstat(upper)
	if err != nil {
		t.Fatalf("lstat %s: %v", upper, err)
	}
	wantSame := false
	if fiLower, err := os.Lstat(lower); err == nil {
		wantSame = os.SameFile(fiUpper, fiLower)
	}

	gotIC, err := defaultDisk.IgnoresCase(base)
	if err != nil {
		t.Fatalf("IgnoresCase(%s): %v", base, err)
	}
	if gotIC != wantSame {
		t.Errorf("IgnoresCase(%s) = %v, disk says %v", base, gotIC, wantSame)
	}

	check := func(phase string) {
		t.Helper()
		if got, err := Below(lower, upper); err != nil || got != wantSame {
			t.Errorf("%s: Below(%q, %q) = (%v, %v), want (%v, nil)", phase, lower, upper, got, err, wantSame)
		}
		if got, err := Below(lowerSub, upper); err != nil || got != wantSame {
			t.Errorf("%s: Below(%q, %q) = (%v, %v), want (%v, nil)", phase, lowerSub, upper, got, err, wantSame)
		}
		if got, err := Below(sibling, upper); err != nil || got {
			t.Errorf("%s: Below(%q, %q) = (%v, %v), want (false, nil)", phase, sibling, upper, got, err)
		}
	}

	check("existing")
	if err := os.Remove(upper); err != nil {
		t.Fatalf("remove %s: %v", upper, err)
	}
	check("deleted")
}
