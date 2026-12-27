//go:build linux

package timer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xs/internal/testkit"
)

func newFakeSystemd(exe string, run func(ctx context.Context, args ...string) (string, string, error)) *Systemd {
	tm := NewSystemd()
	tm.executable = func() (string, error) { return exe, nil }
	tm.run = run
	return tm
}

func makeFakeBinary(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent, err = %v", path, err)
	}
}

func TestInstallUnitsAndCalls(t *testing.T) {
	home := testkit.Env(t)
	cfgHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	exe := makeFakeBinary(t, filepath.Join(home, ".local", "lib", "xs", "0.1.0", "xs"))

	var calls [][]string
	tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
		calls = append(calls, append([]string(nil), args...))
		return "", "", nil
	})

	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	unitDir := filepath.Join(cfgHome, "systemd", "user")
	gotService := mustRead(t, filepath.Join(unitDir, "xs-collect.service"))
	wantService := "[Unit]\n" +
		"Description=Collect xs session transcripts\n" +
		"\n" +
		"[Service]\n" +
		"Type=oneshot\n" +
		"Nice=10\n" +
		"IOSchedulingClass=idle\n" +
		`Environment="XDG_CONFIG_HOME=` + cfgHome + `"` + "\n" +
		`Environment="XDG_DATA_HOME=` + dataHome + `"` + "\n" +
		`ExecStart="` + exe + `" collect` + "\n"
	if gotService != wantService {
		t.Errorf("service mismatch:\ngot:\n%s\nwant:\n%s", gotService, wantService)
	}

	gotTimer := mustRead(t, filepath.Join(unitDir, "xs-collect.timer"))
	wantTimer := "[Unit]\n" +
		"Description=Collect xs session transcripts\n" +
		"ConditionPathExists=" + exe + "\n" +
		"\n" +
		"[Timer]\n" +
		"OnStartupSec=5min\n" +
		"OnUnitActiveSec=15min\n" +
		"\n" +
		"[Install]\n" +
		"WantedBy=timers.target\n"
	if gotTimer != wantTimer {
		t.Errorf("timer mismatch:\ngot:\n%s\nwant:\n%s", gotTimer, wantTimer)
	}

	wantCalls := [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", "--now", "xs-collect.timer"},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("systemctl calls = %v, want %v", calls, wantCalls)
	}
}

func TestInstallReplacesUnitsAndPreservesDropIns(t *testing.T) {
	home := testkit.Env(t)
	exe := makeFakeBinary(t, filepath.Join(home, "bin", "xs"))
	tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
		return "", "", nil
	})

	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("first Install() error = %v", err)
	}

	unitDir := filepath.Join(home, ".config", "systemd", "user")
	servicePath := filepath.Join(unitDir, "xs-collect.service")
	timerPath := filepath.Join(unitDir, "xs-collect.timer")
	origService := mustRead(t, servicePath)
	origTimer := mustRead(t, timerPath)

	if err := os.WriteFile(servicePath, []byte("changed service\n"), 0o600); err != nil {
		t.Fatalf("mutate service: %v", err)
	}
	if err := os.WriteFile(timerPath, []byte("changed timer\n"), 0o600); err != nil {
		t.Fatalf("mutate timer: %v", err)
	}

	kept := map[string]string{
		filepath.Join(unitDir, "xs-collect.timer.d", "override.conf"):   "[Timer]\nOnUnitActiveSec=30min\n",
		filepath.Join(unitDir, "xs-collect.service.d", "override.conf"): "[Service]\nNice=15\n",
		filepath.Join(unitDir, "other.service"):                         "[Unit]\nDescription=Other\n",
	}
	for path, content := range kept {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("second Install() error = %v", err)
	}

	if got := mustRead(t, servicePath); got != origService {
		t.Errorf("service after reinstall:\ngot:\n%s\nwant:\n%s", got, origService)
	}
	if got := mustRead(t, timerPath); got != origTimer {
		t.Errorf("timer after reinstall:\ngot:\n%s\nwant:\n%s", got, origTimer)
	}
	for path, want := range kept {
		if got := mustRead(t, path); got != want {
			t.Errorf("%s modified: got %q, want %q", path, got, want)
		}
	}
}

func TestInstallPreservesUnitDirMode(t *testing.T) {
	home := testkit.Env(t)
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", unitDir, err)
	}
	if err := os.Chmod(unitDir, 0o755); err != nil {
		t.Fatalf("chmod %s: %v", unitDir, err)
	}

	exe := makeFakeBinary(t, filepath.Join(home, "bin", "xs"))
	tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
		return "", "", nil
	})
	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	fi, err := os.Stat(unitDir)
	if err != nil {
		t.Fatalf("stat %s: %v", unitDir, err)
	}
	if perm := fi.Mode().Perm(); perm != 0o755 {
		t.Errorf("unitDir mode = %#o, want 0755", perm)
	}
}

func TestExecStartQuoting(t *testing.T) {
	cases := []struct {
		name string
		path string
		want string
	}{
		{"plain", "/opt/xs/bin/xs", `ExecStart="/opt/xs/bin/xs" collect`},
		{"space", "/tmp/my dir/xs", `ExecStart="/tmp/my dir/xs" collect`},
		{"quote", `/tmp/say"hi"/xs`, `ExecStart="/tmp/say\"hi\"/xs" collect`},
		{"backslash", `/tmp/back\slash/xs`, `ExecStart="/tmp/back\\slash/xs" collect`},
		{"percent", "/tmp/100%done/xs", `ExecStart="/tmp/100%%done/xs" collect`},
		{"dollar", "/tmp/$HOME/xs", `ExecStart="/tmp/$$HOME/xs" collect`},
		{"all_special", `/tmp/a "b"\c %d $e/xs`, `ExecStart="/tmp/a \"b\"\\c %%d $$e/xs" collect`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("XDG_DATA_HOME", "")
			tm := newFakeSystemd(tc.path, func(ctx context.Context, args ...string) (string, string, error) {
				return "", "", nil
			})
			if err := tm.Install(context.Background()); err != nil {
				t.Fatalf("Install() error = %v", err)
			}
			service := mustRead(t, filepath.Join(home, ".config", "systemd", "user", "xs-collect.service"))
			var gotExec string
			for _, line := range strings.Split(service, "\n") {
				if strings.HasPrefix(line, "ExecStart=") {
					gotExec = line
					break
				}
			}
			if gotExec != tc.want {
				t.Errorf("ExecStart = %q, want %q", gotExec, tc.want)
			}
		})
	}
}

func TestTimerConditionPathExists(t *testing.T) {
	unitSection := func(t *testing.T, timerContent string) string {
		t.Helper()
		unit, _, ok := strings.Cut(timerContent, "\n[Timer]\n")
		if !ok {
			t.Fatalf("timer missing [Timer] section:\n%s", timerContent)
		}
		return unit
	}

	cases := []struct {
		name     string
		path     string
		wantLine string // empty means no ConditionPathExists line expected
	}{
		{
			name:     "plain",
			path:     "/opt/xs/bin/xs",
			wantLine: "ConditionPathExists=/opt/xs/bin/xs",
		},
		{
			name:     "percent_doubled",
			path:     "/tmp/100%done/xs",
			wantLine: "ConditionPathExists=/tmp/100%%done/xs",
		},
		{
			name:     "spaces_and_special_unquoted",
			path:     `/tmp/my dir/a "b"\c $e/xs`,
			wantLine: `ConditionPathExists=/tmp/my dir/a "b"\c $e/xs`,
		},
		{
			name:     "newline_omitted",
			path:     "/tmp/bad\npath/xs",
			wantLine: "",
		},
		{
			name:     "cr_omitted",
			path:     "/tmp/bad\rpath/xs",
			wantLine: "",
		},
		{
			name:     "tab_omitted",
			path:     "/tmp/bad\tpath/xs",
			wantLine: "",
		},
		{
			name:     "escape_omitted",
			path:     "/tmp/bad\x1bpath/xs",
			wantLine: "",
		},
		{
			name:     "del_omitted",
			path:     "/tmp/bad\x7fpath/xs",
			wantLine: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("XDG_DATA_HOME", "")
			tm := newFakeSystemd(tc.path, func(ctx context.Context, args ...string) (string, string, error) {
				return "", "", nil
			})
			if err := tm.Install(context.Background()); err != nil {
				t.Fatalf("Install() error = %v", err)
			}
			unitDir := filepath.Join(home, ".config", "systemd", "user")
			service := mustRead(t, filepath.Join(unitDir, "xs-collect.service"))
			timerContent := mustRead(t, filepath.Join(unitDir, "xs-collect.timer"))

			if strings.Contains(service, "ConditionPathExists=") {
				t.Errorf("service must not contain ConditionPathExists:\n%s", service)
			}
			if tc.wantLine == "" {
				if strings.Contains(timerContent, "ConditionPathExists=") {
					t.Errorf("timer unexpectedly contains ConditionPathExists:\n%s", timerContent)
				}
				return
			}
			unit := unitSection(t, timerContent)
			found := false
			for _, line := range strings.Split(unit, "\n") {
				if line == tc.wantLine {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("timer [Unit] missing %q:\n%s", tc.wantLine, unit)
			}
		})
	}

	t.Run("matches_resolved_symlink_in_service", func(t *testing.T) {
		home := testkit.Env(t)
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("XDG_DATA_HOME", "")
		realExe := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "0.1.0")
		pathDir := filepath.Join(home, "brew", "bin")
		if err := os.MkdirAll(pathDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", pathDir, err)
		}
		link := filepath.Join(pathDir, "xs")
		if err := os.Symlink(realExe, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		t.Setenv("PATH", pathDir)
		withArgs0(t, "xs")

		tm := newFakeSystemd(realExe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		unitDir := filepath.Join(home, ".config", "systemd", "user")
		service := mustRead(t, filepath.Join(unitDir, "xs-collect.service"))
		timerContent := mustRead(t, filepath.Join(unitDir, "xs-collect.timer"))

		execPath := parseExecStartPath(t, service)
		if execPath != link {
			t.Fatalf("ExecStart path = %q, want link %q", execPath, link)
		}
		if strings.Contains(service, "ConditionPathExists=") {
			t.Errorf("service must not contain ConditionPathExists:\n%s", service)
		}
		unit := unitSection(t, timerContent)
		wantLine := "ConditionPathExists=" + link
		if !strings.Contains(unit, "\n"+wantLine+"\n") && !strings.HasSuffix(unit, "\n"+wantLine) {
			t.Errorf("timer [Unit] missing %q:\n%s", wantLine, unit)
		}
		if strings.Contains(timerContent, "Cellar") || strings.Contains(timerContent, "0.1.0") {
			t.Errorf("timer leaked versioned path:\n%s", timerContent)
		}
	})
}

func TestProgramResolution(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, home string) (exe, want string)
	}{
		{
			name: "symlink_to_running_binary",
			setup: func(t *testing.T, home string) (string, string) {
				realExe := makeFakeBinary(t, filepath.Join(home, ".local", "lib", "xs", "0.1.0", "xs"))
				currentLink := filepath.Join(home, ".local", "lib", "xs", "current")
				if err := os.Symlink(filepath.Dir(realExe), currentLink); err != nil {
					t.Fatalf("symlink current: %v", err)
				}
				binLink := filepath.Join(home, ".local", "bin", "xs")
				if err := os.MkdirAll(filepath.Dir(binLink), 0o700); err != nil {
					t.Fatalf("mkdir bin: %v", err)
				}
				if err := os.Symlink(filepath.Join(currentLink, "xs"), binLink); err != nil {
					t.Fatalf("symlink bin: %v", err)
				}
				return realExe, binLink
			},
		},
		{
			name: "link_missing",
			setup: func(t *testing.T, home string) (string, string) {
				realExe := makeFakeBinary(t, filepath.Join(home, ".local", "lib", "xs", "0.1.0", "xs"))
				return realExe, realExe
			},
		},
		{
			name: "link_points_elsewhere",
			setup: func(t *testing.T, home string) (string, string) {
				realExe := makeFakeBinary(t, filepath.Join(home, ".local", "lib", "xs", "0.2.0", "xs"))
				otherExe := makeFakeBinary(t, filepath.Join(home, ".local", "lib", "xs", "0.1.0", "xs"))
				binLink := filepath.Join(home, ".local", "bin", "xs")
				if err := os.MkdirAll(filepath.Dir(binLink), 0o700); err != nil {
					t.Fatalf("mkdir bin: %v", err)
				}
				if err := os.Symlink(otherExe, binLink); err != nil {
					t.Fatalf("symlink bin: %v", err)
				}
				return realExe, realExe
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			exe, want := tc.setup(t, home)
			tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
				return "", "", nil
			})
			if err := tm.Install(context.Background()); err != nil {
				t.Fatalf("Install() error = %v", err)
			}
			service := mustRead(t, filepath.Join(home, ".config", "systemd", "user", "xs-collect.service"))
			wantLine := `ExecStart="` + want + `" collect`
			if !strings.Contains(service, wantLine+"\n") {
				t.Errorf("service missing %q:\n%s", wantLine, service)
			}
		})
	}
}

func makeScriptBinary(t *testing.T, path, version string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	content := "#!/bin/sh\necho " + version + "\n"
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func withArgs0(t *testing.T, arg0 string) {
	t.Helper()
	orig := append([]string(nil), os.Args...)
	os.Args = append([]string{arg0}, orig[1:]...)
	t.Cleanup(func() { os.Args = orig })
}

func parseExecStartPath(t *testing.T, service string) string {
	t.Helper()
	for _, line := range strings.Split(service, "\n") {
		if after, ok := strings.CutPrefix(line, `ExecStart="`); ok {
			if path, ok := strings.CutSuffix(after, `" collect`); ok {
				return path
			}
		}
	}
	t.Fatalf("no ExecStart line found in service:\n%s", service)
	return ""
}

func TestProgramResolutionLink(t *testing.T) {
	installAndGetPath := func(t *testing.T, home, exe string) string {
		t.Helper()
		tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		service := mustRead(t, filepath.Join(home, ".config", "systemd", "user", "xs-collect.service"))
		return parseExecStartPath(t, service)
	}

	t.Run("path_link_started_through_link_and_updated", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "0.1.0")
		v2 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.2.0", "bin", "xs"), "0.2.0")
		pathDir := filepath.Join(home, "brew", "bin")
		if err := os.MkdirAll(pathDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", pathDir, err)
		}
		link := filepath.Join(pathDir, "xs")
		if err := os.Symlink(v1, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		t.Setenv("PATH", pathDir)
		withArgs0(t, link)

		got := installAndGetPath(t, home, v1)
		if got != link {
			t.Fatalf("named path = %q, want link %q", got, link)
		}
		if err := os.Remove(link); err != nil {
			t.Fatalf("remove link: %v", err)
		}
		if err := os.Symlink(v2, link); err != nil {
			t.Fatalf("retarget symlink: %v", err)
		}
		out, err := exec.Command(got).Output()
		if err != nil {
			t.Fatalf("exec %s: %v", got, err)
		}
		if strings.TrimSpace(string(out)) != "0.2.0" {
			t.Fatalf("retargeted output = %q, want %q", strings.TrimSpace(string(out)), "0.2.0")
		}
	})

	t.Run("path_link_started_by_full_path", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "0.1.0")
		v2 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.2.0", "bin", "xs"), "0.2.0")
		pathDir := filepath.Join(home, "brew", "bin")
		if err := os.MkdirAll(pathDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", pathDir, err)
		}
		link := filepath.Join(pathDir, "xs")
		if err := os.Symlink(v1, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		t.Setenv("PATH", pathDir)
		withArgs0(t, v1)

		got := installAndGetPath(t, home, v1)
		if got != link {
			t.Fatalf("named path = %q, want link %q", got, link)
		}
		if err := os.Remove(link); err != nil {
			t.Fatalf("remove link: %v", err)
		}
		if err := os.Symlink(v2, link); err != nil {
			t.Fatalf("retarget symlink: %v", err)
		}
		out, err := exec.Command(got).Output()
		if err != nil {
			t.Fatalf("exec %s: %v", got, err)
		}
		if strings.TrimSpace(string(out)) != "0.2.0" {
			t.Fatalf("retargeted output = %q, want %q", strings.TrimSpace(string(out)), "0.2.0")
		}
	})

	t.Run("link_not_in_path_uses_args0", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "0.1.0")
		linkDir := filepath.Join(home, "custom-bin")
		if err := os.MkdirAll(linkDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", linkDir, err)
		}
		link := filepath.Join(linkDir, "xs")
		if err := os.Symlink(v1, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		t.Setenv("PATH", t.TempDir())
		withArgs0(t, link)

		got := installAndGetPath(t, home, v1)
		if got != link {
			t.Fatalf("named path = %q, want %q", got, link)
		}
	})

	t.Run("local_bin_wins_over_path_and_args0", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "0.1.0")
		pathDir := filepath.Join(home, "brew", "bin")
		localDir := filepath.Join(home, ".local", "bin")
		for _, d := range []string{pathDir, localDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatalf("mkdir %s: %v", d, err)
			}
		}
		pathLink := filepath.Join(pathDir, "xs")
		localLink := filepath.Join(localDir, "xs")
		if err := os.Symlink(v1, pathLink); err != nil {
			t.Fatalf("symlink path: %v", err)
		}
		if err := os.Symlink(v1, localLink); err != nil {
			t.Fatalf("symlink local: %v", err)
		}
		t.Setenv("PATH", pathDir)
		withArgs0(t, pathLink)

		got := installAndGetPath(t, home, v1)
		if got != localLink {
			t.Fatalf("named path = %q, want %q", got, localLink)
		}
	})

	t.Run("local_bin_different_program_ignored", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "0.1.0")
		other := makeScriptBinary(t, filepath.Join(home, "other", "xs"), "other")
		pathDir := filepath.Join(home, "brew", "bin")
		localDir := filepath.Join(home, ".local", "bin")
		for _, d := range []string{pathDir, localDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatalf("mkdir %s: %v", d, err)
			}
		}
		pathLink := filepath.Join(pathDir, "xs")
		localLink := filepath.Join(localDir, "xs")
		if err := os.Symlink(v1, pathLink); err != nil {
			t.Fatalf("symlink path: %v", err)
		}
		if err := os.Symlink(other, localLink); err != nil {
			t.Fatalf("symlink local: %v", err)
		}
		t.Setenv("PATH", pathDir)
		withArgs0(t, v1)

		got := installAndGetPath(t, home, v1)
		if got != pathLink {
			t.Fatalf("named path = %q, want %q", got, pathLink)
		}
	})

	t.Run("other_xs_on_path_ignored", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeScriptBinary(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "0.1.0")
		pathDir := filepath.Join(home, "other-bin")
		makeScriptBinary(t, filepath.Join(pathDir, "xs"), "other")
		t.Setenv("PATH", pathDir)
		withArgs0(t, "xs")

		got := installAndGetPath(t, home, v1)
		if got != v1 {
			t.Fatalf("named path = %q, want %q", got, v1)
		}
	})
}

func TestEnvironmentLines(t *testing.T) {
	t.Run("only_xdg_data_home", func(t *testing.T) {
		home := testkit.Env(t)
		dataHome := filepath.Join(home, "custom-data")
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("XDG_DATA_HOME", dataHome)

		exe := makeFakeBinary(t, filepath.Join(home, "bin", "xs"))
		tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		service := mustRead(t, filepath.Join(home, ".config", "systemd", "user", "xs-collect.service"))
		wantLine := `Environment="XDG_DATA_HOME=` + dataHome + `"`
		if !strings.Contains(service, wantLine+"\n") {
			t.Errorf("service missing %q:\n%s", wantLine, service)
		}
		if strings.Contains(service, "XDG_CONFIG_HOME=") {
			t.Errorf("unexpected XDG_CONFIG_HOME in service:\n%s", service)
		}
	})

	t.Run("no_xdg_vars", func(t *testing.T) {
		home := testkit.Env(t)
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("XDG_DATA_HOME", "")

		exe := makeFakeBinary(t, filepath.Join(home, "bin", "xs"))
		tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		service := mustRead(t, filepath.Join(home, ".config", "systemd", "user", "xs-collect.service"))
		if strings.Contains(service, "Environment=") {
			t.Errorf("unexpected Environment= line in service:\n%s", service)
		}
	})

	t.Run("both_xdg_vars_with_special_chars", func(t *testing.T) {
		home := testkit.Env(t)
		cfgHome := filepath.Join(home, "cfg dir")
		dataHome := filepath.Join(home, "data 100% $VAR")
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)

		exe := makeFakeBinary(t, filepath.Join(home, "bin", "xs"))
		tm := newFakeSystemd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		service := mustRead(t, filepath.Join(cfgHome, "systemd", "user", "xs-collect.service"))
		wantCfg := `Environment="XDG_CONFIG_HOME=` + cfgHome + `"`
		wantData := `Environment="XDG_DATA_HOME=` + filepath.Join(home, "data 100%% $VAR") + `"`
		if !strings.Contains(service, wantCfg+"\n") {
			t.Errorf("service missing %q:\n%s", wantCfg, service)
		}
		if !strings.Contains(service, wantData+"\n") {
			t.Errorf("service missing %q:\n%s", wantData, service)
		}
	})
}

func TestInstallFailureAndUnsupported(t *testing.T) {
	cases := []struct {
		name            string
		run             func(ctx context.Context, args ...string) (string, string, error)
		wantUnsupported bool
		wantSubstr      string
	}{
		{
			name: "no_systemctl",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "", "", exec.ErrNotFound
			},
			wantUnsupported: true,
			wantSubstr:      "systemctl",
		},
		{
			name: "no_user_manager",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "", "Failed to connect to bus: No medium found\n", errors.New("exit status 1")
			},
			wantUnsupported: true,
			wantSubstr:      "user manager",
		},
		{
			name: "daemon_reload_fails",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "", "unit parse error\n", errors.New("exit status 1")
			},
			wantUnsupported: false,
			wantSubstr:      "unit parse error",
		},
		{
			name: "enable_fails_after_reload",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				if len(args) >= 2 && args[1] == "enable" {
					return "", "cannot enable timer\n", errors.New("exit status 1")
				}
				return "", "", nil
			},
			wantUnsupported: false,
			wantSubstr:      "cannot enable timer",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			exe := makeFakeBinary(t, filepath.Join(home, "bin", "xs"))
			tm := newFakeSystemd(exe, tc.run)

			err := tm.Install(context.Background())
			if err == nil {
				t.Fatal("Install() error = nil, want error")
			}
			if errors.Is(err, ErrUnsupported) != tc.wantUnsupported {
				t.Errorf("errors.Is(err, ErrUnsupported) = %v, want %v (err = %v)",
					errors.Is(err, ErrUnsupported), tc.wantUnsupported, err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantSubstr)) {
				t.Errorf("error %q does not mention %q", err.Error(), tc.wantSubstr)
			}

			unitDir := filepath.Join(home, ".config", "systemd", "user")
			assertMissing(t, filepath.Join(unitDir, "xs-collect.service"))
			assertMissing(t, filepath.Join(unitDir, "xs-collect.timer"))
		})
	}
}

func TestSupported(t *testing.T) {
	wantArgs := []string{"--user", "show", "--property=Version"}
	cases := []struct {
		name    string
		timeout time.Duration
		run     func(ctx context.Context, args ...string) (string, string, error)
		want    bool
		check   func(t *testing.T, ctxErr error, elapsed time.Duration)
	}{
		{
			name: "systemd_answers",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "Version=255\n", "", nil
			},
			want: true,
		},
		{
			name: "no_systemctl",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "", "", exec.ErrNotFound
			},
			want: false,
		},
		{
			name: "failed_to_connect_to_bus",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "", "Failed to connect to bus: No such file or directory\n", errors.New("exit status 1")
			},
			want: false,
		},
		{
			name: "not_booted_with_systemd",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "", "System has not been booted with systemd as init system (PID 1). Can't operate.\n", errors.New("exit status 1")
			},
			want: false,
		},
		{
			name: "another_error",
			run: func(ctx context.Context, args ...string) (string, string, error) {
				return "", "Failed to get properties: Access denied\n", errors.New("exit status 1")
			},
			want: true,
		},
		{
			name:    "timeout",
			timeout: 20 * time.Millisecond,
			run: func(ctx context.Context, args ...string) (string, string, error) {
				<-ctx.Done()
				return "", "", ctx.Err()
			},
			want: true,
			check: func(t *testing.T, ctxErr error, elapsed time.Duration) {
				t.Helper()
				if !errors.Is(ctxErr, context.DeadlineExceeded) {
					t.Errorf("ctx.Err() = %v, want context.DeadlineExceeded", ctxErr)
				}
				if elapsed >= time.Second {
					t.Errorf("Supported() took %v, want prompt timeout", elapsed)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs []string
			var gotDeadline time.Time
			var gotHasDeadline bool
			var gotCtxErr error
			tm := NewSystemd()
			tm.supportTimeout = tc.timeout
			tm.run = func(ctx context.Context, args ...string) (string, string, error) {
				gotArgs = append([]string(nil), args...)
				gotDeadline, gotHasDeadline = ctx.Deadline()
				stdout, stderr, err := tc.run(ctx, args...)
				gotCtxErr = ctx.Err()
				return stdout, stderr, err
			}

			start := time.Now()
			got := tm.Supported()
			elapsed := time.Since(start)

			if got != tc.want {
				t.Errorf("Supported() = %v, want %v", got, tc.want)
			}
			if !reflect.DeepEqual(gotArgs, wantArgs) {
				t.Errorf("args = %v, want %v", gotArgs, wantArgs)
			}
			if !gotHasDeadline {
				t.Fatal("expected context deadline to be set")
			}
			if tc.timeout == 0 {
				if rem := time.Until(gotDeadline); rem <= 3*time.Second || rem > 5*time.Second {
					t.Errorf("default deadline remaining = %v, want (3s, 5s]", rem)
				}
			}
			if tc.check != nil {
				tc.check(t, gotCtxErr, elapsed)
			}
		})
	}

	t.Run("no_systemctl_empty_path", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		tm := NewSystemd()
		if tm.Supported() {
			t.Errorf("Supported() = true with empty PATH, want false")
		}
	})
}
