package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xs/internal/lock"
)

func TestCollectedStoreAndFormat(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()

	// Missing file counts as never.
	if got, ok := loadCollected(dataDir); ok || !got.IsZero() {
		t.Fatalf("loadCollected(missing) = (%v, %v), want (zero, false)", got, ok)
	}
	if got := collectedJSON(dataDir); got != "" {
		t.Fatalf("collectedJSON(missing) = %q, want empty", got)
	}

	// Save and load round-trip (UTC RFC 3339).
	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()

	if err := saveCollected(nil, dataDir, time.Now()); err == nil {
		t.Fatal("saveCollected(nil lock) = nil, want error")
	}

	stamp := time.Date(2026, 12, 24, 11, 28, 45, 999, time.FixedZone("PLUS2", 2*3600))
	if err := saveCollected(held, dataDir, stamp); err != nil {
		t.Fatalf("saveCollected: %v", err)
	}
	wantUTC := stamp.UTC().Truncate(time.Second)
	got, ok := loadCollected(dataDir)
	if !ok || !got.Equal(wantUTC) {
		t.Fatalf("loadCollected = (%v, %v), want (%v, true)", got, ok, wantUTC)
	}
	if j := collectedJSON(dataDir); j != wantUTC.Format(time.RFC3339) {
		t.Fatalf("collectedJSON = %q, want %q", j, wantUTC.Format(time.RFC3339))
	}

	// Damaged file counts as never.
	if err := os.WriteFile(filepath.Join(dataDir, collectedFile), []byte("not-a-time\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadCollected(dataDir); ok {
		t.Fatal("loadCollected(damaged) ok = true, want false")
	}
	if j := collectedJSON(dataDir); j != "" {
		t.Fatalf("collectedJSON(damaged) = %q, want empty", j)
	}

	// Oversized file counts as never.
	if err := os.WriteFile(filepath.Join(dataDir, collectedFile), bytes.Repeat([]byte("a"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadCollected(dataDir); ok {
		t.Fatal("loadCollected(oversized) ok = true, want false")
	}

	// Symlink counts as never.
	realFile := filepath.Join(t.TempDir(), "real")
	if err := os.WriteFile(realFile, []byte(wantUTC.Format(time.RFC3339)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dataDir, collectedFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFile, filepath.Join(dataDir, collectedFile)); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadCollected(dataDir); ok {
		t.Fatal("loadCollected(symlink) ok = true, want false")
	}

	// Format cases using local time.
	base := time.Date(2026, 12, 24, 11, 28, 0, 0, time.UTC)
	cases := []struct {
		name       string
		t          time.Time
		ok         bool
		unfinished bool
		now        time.Time
		want       string
	}{
		{
			name: "never",
			ok:   false,
			now:  base,
			want: "xs: never collected completely. Run xs collect.",
		},
		{
			name:       "never_unfinished",
			ok:         false,
			unfinished: true,
			now:        base,
			want:       "xs: never collected completely. Run xs collect.",
		},
		{
			name: "three_minutes",
			t:    base,
			ok:   true,
			now:  base.Add(3 * time.Minute),
			want: "xs: collected " + base.Local().Format("15:04") + " (3m ago)",
		},
		{
			name: "exact_one_hour",
			t:    base,
			ok:   true,
			now:  base.Add(time.Hour),
			want: "xs: collected " + base.Local().Format("15:04") + " (60m ago)",
		},
		{
			name: "older_26h",
			t:    base,
			ok:   true,
			now:  base.Add(26 * time.Hour),
			want: "xs: last complete collect: " + base.Local().Format("01-02 15:04") + " (26h ago). Run xs collect to see why.",
		},
		{
			name: "future",
			t:    base.Add(5 * time.Minute),
			ok:   true,
			now:  base,
			want: "xs: collected " + base.Add(5*time.Minute).Local().Format("15:04") + " (0m ago)",
		},
		{
			name:       "unfinished_0m",
			t:          base,
			ok:         true,
			unfinished: true,
			now:        base,
			want:       "xs: last complete collect: " + base.Local().Format("01-02 15:04") + " (0m ago); the newest one did not finish. Run xs collect to see why.",
		},
		{
			name:       "unfinished_3m",
			t:          base,
			ok:         true,
			unfinished: true,
			now:        base.Add(3 * time.Minute),
			want:       "xs: last complete collect: " + base.Local().Format("01-02 15:04") + " (3m ago); the newest one did not finish. Run xs collect to see why.",
		},
		{
			name:       "unfinished_exact_one_hour",
			t:          base,
			ok:         true,
			unfinished: true,
			now:        base.Add(time.Hour),
			want:       "xs: last complete collect: " + base.Local().Format("01-02 15:04") + " (60m ago); the newest one did not finish. Run xs collect to see why.",
		},
		{
			name:       "unfinished_2h",
			t:          base,
			ok:         true,
			unfinished: true,
			now:        base.Add(2 * time.Hour),
			want:       "xs: last complete collect: " + base.Local().Format("01-02 15:04") + " (2h ago); the newest one did not finish. Run xs collect to see why.",
		},
		{
			name:       "unfinished_future",
			t:          base.Add(5 * time.Minute),
			ok:         true,
			unfinished: true,
			now:        base,
			want:       "xs: last complete collect: " + base.Add(5*time.Minute).Local().Format("01-02 15:04") + " (0m ago); the newest one did not finish. Run xs collect to see why.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatCollectedLine(tc.t, tc.ok, tc.unfinished, tc.now); got != tc.want {
				t.Errorf("formatCollectedLine = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCollectUnfinishedHelpers(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()

	if loadCollectUnfinished(dataDir) {
		t.Fatal("loadCollectUnfinished(missing) = true, want false")
	}
	if err := writeCollectUnfinished(nil, dataDir); err == nil {
		t.Fatal("writeCollectUnfinished(nil) = nil, want error")
	}
	if err := clearCollectUnfinished(nil, dataDir); err == nil {
		t.Fatal("clearCollectUnfinished(nil) = nil, want error")
	}

	held, err := lock.Take(ctx, dataDir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()

	if err := clearCollectUnfinished(held, dataDir); err != nil {
		t.Fatalf("clearCollectUnfinished(missing) = %v, want nil", err)
	}
	if err := writeCollectUnfinished(held, dataDir); err != nil {
		t.Fatalf("writeCollectUnfinished: %v", err)
	}
	marker := filepath.Join(dataDir, collectUnfinishedFile)
	fi, err := os.Lstat(marker)
	if err != nil {
		t.Fatalf("lstat marker: %v", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != 0 || fi.Mode().Perm() != 0o600 {
		t.Errorf("marker mode=%v size=%d perm=%o, want regular 0 bytes 0600", fi.Mode(), fi.Size(), fi.Mode().Perm())
	}
	if !loadCollectUnfinished(dataDir) {
		t.Fatal("loadCollectUnfinished(present) = false, want true")
	}
	if err := clearCollectUnfinished(held, dataDir); err != nil {
		t.Fatalf("clearCollectUnfinished: %v", err)
	}
	if loadCollectUnfinished(dataDir) {
		t.Fatal("loadCollectUnfinished(cleared) = true, want false")
	}

	// Symlink counts as absent.
	target := filepath.Join(t.TempDir(), "real")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, marker); err != nil {
		t.Fatal(err)
	}
	if loadCollectUnfinished(dataDir) {
		t.Fatal("loadCollectUnfinished(symlink) = true, want false")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	// Directory counts as absent.
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if loadCollectUnfinished(dataDir) {
		t.Fatal("loadCollectUnfinished(dir) = true, want false")
	}
}
