package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"xs/internal/fsx"
	"xs/internal/lock"
)

const (
	collectedFile         = "collected"
	collectUnfinishedFile = "collect-unfinished"
)

var clock = time.Now

func saveCollected(held *lock.Held, dataDir string, t time.Time) error {
	if held == nil {
		return fmt.Errorf("save collected: nil lock")
	}
	line := t.UTC().Format(time.RFC3339) + "\n"
	return fsx.WriteAtomic(filepath.Join(dataDir, collectedFile), func(w io.Writer) error {
		_, err := io.WriteString(w, line)
		return err
	})
}

func loadCollected(dataDir string) (time.Time, bool) {
	f, err := fsx.OpenRegular(dataDir, collectedFile)
	if err != nil {
		return time.Time{}, false
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 65))
	if err != nil || len(b) > 64 {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func collectedJSON(dataDir string) string {
	t, ok := loadCollected(dataDir)
	if !ok {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func writeCollectUnfinished(held *lock.Held, dataDir string) error {
	if held == nil {
		return fmt.Errorf("write collect-unfinished: nil lock")
	}
	return fsx.WriteAtomic(filepath.Join(dataDir, collectUnfinishedFile), func(io.Writer) error {
		return nil
	})
}

func clearCollectUnfinished(held *lock.Held, dataDir string) error {
	if held == nil {
		return fmt.Errorf("clear collect-unfinished: nil lock")
	}
	err := os.Remove(filepath.Join(dataDir, collectUnfinishedFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func loadCollectUnfinished(dataDir string) bool {
	f, err := fsx.OpenRegular(dataDir, collectUnfinishedFile)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func formatCollectedLine(t time.Time, ok, unfinished bool, now time.Time) string {
	if !ok {
		return "xs: never collected completely. Run xs collect."
	}
	age := now.Sub(t)
	if age < 0 {
		age = 0
	}
	local := t.Local()
	if unfinished {
		ago := fmt.Sprintf("%dm ago", int(age/time.Minute))
		if age > time.Hour {
			ago = fmt.Sprintf("%dh ago", int(age/time.Hour))
		}
		return fmt.Sprintf("xs: last complete collect: %s (%s); the newest one did not finish. Run xs collect to see why.", local.Format("01-02 15:04"), ago)
	}
	if age <= time.Hour {
		return fmt.Sprintf("xs: collected %s (%dm ago)", local.Format("15:04"), int(age/time.Minute))
	}
	return fmt.Sprintf("xs: last complete collect: %s (%dh ago). Run xs collect to see why.", local.Format("01-02 15:04"), int(age/time.Hour))
}

func writeCollectedLine(w io.Writer, dataDir string, now time.Time) error {
	t, ok := loadCollected(dataDir)
	unfinished := loadCollectUnfinished(dataDir)
	if _, err := fmt.Fprintln(w, formatCollectedLine(t, ok, unfinished, now)); err != nil {
		return fmt.Errorf("write collected line: %w", err)
	}
	return nil
}
