package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/lock"
	"xs/internal/testkit"
)

func leaveOutRun(t *testing.T, in string, args ...string) (int, string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := LeaveOut(context.Background(), IO{In: strings.NewReader(in), Out: &out, Err: &errBuf}, args)
	return code, out.String(), errBuf.String()
}

func TestLeaveOutUsageAndHelp(t *testing.T) {
	testkit.Env(t)
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no_args", nil, ExitUsage},
		{"empty_dir", []string{""}, ExitUsage},
		{"two_dirs", []string{"/a", "/b"}, ExitUsage},
		{"list_and_undo", []string{"--list", "--undo"}, ExitUsage},
		{"undo_and_list", []string{"--undo", "--list"}, ExitUsage},
		{"list_undo_dir", []string{"--list", "--undo", "/a"}, ExitUsage},
		{"list_and_dir", []string{"--list", "/a"}, ExitUsage},
		{"undo_no_dir", []string{"--undo"}, ExitUsage},
		{"undo_empty_dir", []string{"--undo", ""}, ExitUsage},
		{"undo_two_dirs", []string{"--undo", "/a", "/b"}, ExitUsage},
		{"yes_flag_rejected", []string{"--yes", "/a"}, ExitUsage},
		{"json_flag_rejected", []string{"--json", "--list"}, ExitUsage},
		{"unknown_flag", []string{"--nope"}, ExitUsage},
		{"help_short", []string{"-h"}, ExitOK},
		{"help_long", []string{"--help"}, ExitOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _, errStr := leaveOutRun(t, "", tc.args...)
			if code != tc.want {
				t.Errorf("LeaveOut(%v) = %d, want %d (stderr=%q)", tc.args, code, tc.want, errStr)
			}
		})
	}
}

func TestLeaveOutFormsAndRelativeDir(t *testing.T) {
	home := testkit.Env(t)
	proj := filepath.Join(home, "my-proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", proj, err)
	}
	t.Chdir(home)

	// Empty list.
	code, out, errStr := leaveOutRun(t, "", "--list")
	if code != ExitOK || !strings.Contains(out, "No folders are left out") {
		t.Fatalf("--list empty = (%d, %q, %q)", code, out, errStr)
	}

	// Exclude relative directory.
	code, out, errStr = leaveOutRun(t, "", "my-proj")
	if code != ExitOK || !strings.Contains(out, "Left out") {
		t.Fatalf("leave-out my-proj = (%d, %q, %q)", code, out, errStr)
	}

	// Populated list.
	code, out, errStr = leaveOutRun(t, "", "--list")
	if code != ExitOK || !strings.Contains(out, fmt.Sprintf("%q", proj)) {
		t.Fatalf("--list = (%d, %q, %q), want %q", code, out, errStr, proj)
	}

	// Undo with relative directory.
	code, out, errStr = leaveOutRun(t, "", "--undo", "my-proj")
	if code != ExitOK || !strings.Contains(out, "next xs collect") {
		t.Fatalf("--undo my-proj = (%d, %q, %q)", code, out, errStr)
	}

	// Empty again.
	code, out, errStr = leaveOutRun(t, "", "--list")
	if code != ExitOK || !strings.Contains(out, "No folders are left out") {
		t.Fatalf("--list after undo = (%d, %q, %q)", code, out, errStr)
	}
}

func TestLeaveOutBusyLock(t *testing.T) {
	home := testkit.Env(t)
	dataDir := filepath.Join(home, ".local", "share", "xs")
	held, err := lock.Take(context.Background(), dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	defer func() { _ = held.Release() }()

	origWait := leaveOutLockWait
	leaveOutLockWait = 50 * time.Millisecond
	t.Cleanup(func() { leaveOutLockWait = origWait })

	for _, args := range [][]string{{filepath.Join(home, "a")}, {"--undo", filepath.Join(home, "a")}} {
		code, _, errStr := leaveOutRun(t, "", args...)
		if code != ExitFail || !strings.Contains(errStr, "busy") {
			t.Errorf("LeaveOut(%v) while busy = (%d, %q), want ExitFail and busy", args, code, errStr)
		}
	}

	// --list does not take the lock.
	code, _, errStr := leaveOutRun(t, "", "--list")
	if code != ExitOK {
		t.Errorf("LeaveOut(--list) while busy = (%d, %q), want ExitOK", code, errStr)
	}
}

func TestLeaveOutQuotesEscapeChar(t *testing.T) {
	home := testkit.Env(t)
	badDir := filepath.Join(home, "esc\x1bdir")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	quoted := fmt.Sprintf("%q", badDir)

	for _, tc := range []struct {
		name     string
		args     []string
		wantCode int
	}{
		{"exclude", []string{badDir}, ExitOK},
		{"list", []string{"--list"}, ExitOK},
		{"undo", []string{"--undo", badDir}, ExitOK},
		{"undo_again", []string{"--undo", badDir}, ExitFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errStr := leaveOutRun(t, "", tc.args...)
			if code != tc.wantCode {
				t.Fatalf("LeaveOut(%v) exit = %d, want %d (out=%q err=%q)", tc.args, code, tc.wantCode, out, errStr)
			}
			combined := out + errStr
			if strings.ContainsRune(combined, '\x1b') {
				t.Errorf("raw ESC leaked in output: %q", combined)
			}
			if !strings.Contains(combined, quoted) {
				t.Errorf("output = %q, want quoted path %s", combined, quoted)
			}
		})
	}
}

func TestLeaveOutWithConfiguredMarkers(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte(`{"leave_out_markers":[".private"]}`), 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	// Exclude on a folder that already has .private leaves no .xs-leave-out behind.
	proj := filepath.Join(home, "already-marked")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".private"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errStr := leaveOutRun(t, "", proj); code != ExitOK {
		t.Fatalf("LeaveOut(already-marked) = (%d, %q, %q)", code, out, errStr)
	}
	if _, err := os.Lstat(filepath.Join(proj, ".xs-leave-out")); !os.IsNotExist(err) {
		t.Fatalf(".xs-leave-out created when .private existed: err=%v", err)
	}

	// Undo on a folder with both .xs-leave-out and .private removes both.
	if err := os.WriteFile(filepath.Join(proj, ".xs-leave-out"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errStr := leaveOutRun(t, "", "--undo", proj); code != ExitOK {
		t.Fatalf("LeaveOut(--undo both) = (%d, %q, %q)", code, out, errStr)
	}
	for _, m := range []string{".xs-leave-out", ".private"} {
		if _, err := os.Lstat(filepath.Join(proj, m)); !os.IsNotExist(err) {
			t.Errorf("%s still exists after --undo: err=%v", m, err)
		}
	}

	// Undo refuses a folder containing a directory named .private.
	dirMarked := filepath.Join(home, "dir-marked")
	if err := os.MkdirAll(filepath.Join(dirMarked, ".private"), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := leaveOutRun(t, "", "--undo", dirMarked); code != ExitFail {
		t.Fatalf("LeaveOut(--undo dir .private) = %d, want ExitFail", code)
	}
	if _, err := os.Lstat(filepath.Join(dirMarked, ".private")); err != nil {
		t.Errorf("directory .private was touched: %v", err)
	}
}
