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
