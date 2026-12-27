package timer

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xs/internal/testkit"
)

func newFakeLaunchd(exe string, run func(ctx context.Context, args ...string) (string, string, error)) *Launchd {
	tm := NewLaunchd()
	tm.executable = func() (string, error) { return exe, nil }
	tm.run = run
	tm.sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	return tm
}

func makeLaunchdScript(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func assertPathMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent, err = %v", path, err)
	}
}

func setArgs0(t *testing.T, arg0 string) {
	t.Helper()
	orig := append([]string(nil), os.Args...)
	os.Args = append([]string{arg0}, orig[1:]...)
	t.Cleanup(func() { os.Args = orig })
}

func parsePlist(t *testing.T, data string) map[string]any {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(data))

	var readVal func() any
	readString := func() string {
		var s strings.Builder
		for {
			tok, err := dec.Token()
			if err != nil {
				t.Fatalf("decode plist text: %v", err)
			}
			switch v := tok.(type) {
			case xml.CharData:
				s.Write(v)
			case xml.EndElement:
				return s.String()
			}
		}
	}
	readDict := func() map[string]any {
		m := make(map[string]any)
		for {
			tok, err := dec.Token()
			if err != nil {
				t.Fatalf("decode plist dict: %v", err)
			}
			switch v := tok.(type) {
			case xml.EndElement:
				return m
			case xml.StartElement:
				if v.Name.Local != "key" {
					t.Fatalf("expected <key>, got <%s>", v.Name.Local)
				}
				key := readString()
				m[key] = readVal()
			}
		}
	}
	var readArray func() []any
	readArray = func() []any {
		var out []any
		for {
			tok, err := dec.Token()
			if err != nil {
				t.Fatalf("decode plist array: %v", err)
			}
			switch v := tok.(type) {
			case xml.EndElement:
				return out
			case xml.StartElement:
				switch v.Name.Local {
				case "string", "integer":
					out = append(out, readString())
				case "dict":
					out = append(out, readDict())
				case "array":
					out = append(out, readArray())
				case "true":
					_ = readString()
					out = append(out, true)
				case "false":
					_ = readString()
					out = append(out, false)
				default:
					t.Fatalf("unexpected plist array element <%s>", v.Name.Local)
				}
			}
		}
	}
	readVal = func() any {
		for {
			tok, err := dec.Token()
			if err != nil {
				t.Fatalf("decode plist value: %v", err)
			}
			if v, ok := tok.(xml.StartElement); ok {
				switch v.Name.Local {
				case "string", "integer":
					return readString()
				case "dict":
					return readDict()
				case "array":
					return readArray()
				case "true":
					_ = readString()
					return true
				case "false":
					_ = readString()
					return false
				default:
					t.Fatalf("unexpected plist element <%s>", v.Name.Local)
				}
			}
		}
	}

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			t.Fatalf("no <plist> element found")
		}
		if err != nil {
			t.Fatalf("decode plist: %v", err)
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "plist" {
			v := readVal()
			m, ok := v.(map[string]any)
			if !ok {
				t.Fatalf("plist root is %T, want dict", v)
			}
			return m
		}
	}
}

func TestLaunchdPlistExactAndXMLParse(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "my home & <dir>")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	cfgHome := filepath.Join(home, ".config")
	dataHome := filepath.Join(home, ".local", "share")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("PATH", t.TempDir())

	exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
	setArgs0(t, "xs")

	tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
		return "", "", nil
	})
	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	plistPath := filepath.Join(home, "Library", "LaunchAgents", "xs-collect.plist")
	fi, err := os.Stat(plistPath)
	if err != nil {
		t.Fatalf("stat plist: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("plist mode = %#o, want 0600", perm)
	}

	logPath := filepath.Join(home, "Library", "Logs", "xs-collect.log")
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace

	want := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n" +
		"<plist version=\"1.0\">\n" +
		"<dict>\n" +
		"\t<key>Label</key>\n" +
		"\t<string>xs-collect</string>\n" +
		"\t<key>ProgramArguments</key>\n" +
		"\t<array>\n" +
		"\t\t<string>" + esc(exe) + "</string>\n" +
		"\t\t<string>collect</string>\n" +
		"\t</array>\n" +
		"\t<key>StartCalendarInterval</key>\n" +
		"\t<array>\n" +
		"\t\t<dict>\n" +
		"\t\t\t<key>Minute</key>\n" +
		"\t\t\t<integer>0</integer>\n" +
		"\t\t</dict>\n" +
		"\t\t<dict>\n" +
		"\t\t\t<key>Minute</key>\n" +
		"\t\t\t<integer>15</integer>\n" +
		"\t\t</dict>\n" +
		"\t\t<dict>\n" +
		"\t\t\t<key>Minute</key>\n" +
		"\t\t\t<integer>30</integer>\n" +
		"\t\t</dict>\n" +
		"\t\t<dict>\n" +
		"\t\t\t<key>Minute</key>\n" +
		"\t\t\t<integer>45</integer>\n" +
		"\t\t</dict>\n" +
		"\t</array>\n" +
		"\t<key>EnvironmentVariables</key>\n" +
		"\t<dict>\n" +
		"\t\t<key>XDG_CONFIG_HOME</key>\n" +
		"\t\t<string>" + esc(cfgHome) + "</string>\n" +
		"\t\t<key>XDG_DATA_HOME</key>\n" +
		"\t\t<string>" + esc(dataHome) + "</string>\n" +
		"\t</dict>\n" +
		"\t<key>ProcessType</key>\n" +
		"\t<string>Background</string>\n" +
		"\t<key>Nice</key>\n" +
		"\t<integer>10</integer>\n" +
		"\t<key>LowPriorityIO</key>\n" +
		"\t<true/>\n" +
		"\t<key>StandardOutPath</key>\n" +
		"\t<string>" + esc(logPath) + "</string>\n" +
		"\t<key>StandardErrorPath</key>\n" +
		"\t<string>" + esc(logPath) + "</string>\n" +
		"</dict>\n" +
		"</plist>\n"

	got := readFileString(t, plistPath)
	if got != want {
		t.Errorf("plist mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}

	parsed := parsePlist(t, got)
	if parsed["Label"] != "xs-collect" {
		t.Errorf("Label = %v, want xs-collect", parsed["Label"])
	}
	wantArgs := []any{exe, "collect"}
	if !reflect.DeepEqual(parsed["ProgramArguments"], wantArgs) {
		t.Errorf("ProgramArguments = %#v, want %#v", parsed["ProgramArguments"], wantArgs)
	}
	wantCal := []any{
		map[string]any{"Minute": "0"},
		map[string]any{"Minute": "15"},
		map[string]any{"Minute": "30"},
		map[string]any{"Minute": "45"},
	}
	if !reflect.DeepEqual(parsed["StartCalendarInterval"], wantCal) {
		t.Errorf("StartCalendarInterval = %#v, want %#v", parsed["StartCalendarInterval"], wantCal)
	}
	if _, ok := parsed["StartInterval"]; ok {
		t.Errorf("unexpected StartInterval in plist")
	}
	if _, ok := parsed["RunAtLoad"]; ok {
		t.Errorf("unexpected RunAtLoad in plist")
	}
	wantEnv := map[string]any{
		"XDG_CONFIG_HOME": cfgHome,
		"XDG_DATA_HOME":   dataHome,
	}
	if !reflect.DeepEqual(parsed["EnvironmentVariables"], wantEnv) {
		t.Errorf("EnvironmentVariables = %#v, want %#v", parsed["EnvironmentVariables"], wantEnv)
	}
	if parsed["ProcessType"] != "Background" || parsed["Nice"] != "10" || parsed["LowPriorityIO"] != true {
		t.Errorf("unexpected priority fields: ProcessType=%v Nice=%v LowPriorityIO=%v",
			parsed["ProcessType"], parsed["Nice"], parsed["LowPriorityIO"])
	}
	if parsed["StandardOutPath"] != logPath || parsed["StandardErrorPath"] != logPath {
		t.Errorf("log paths = (%q, %q), want %q", parsed["StandardOutPath"], parsed["StandardErrorPath"], logPath)
	}
}

func TestLaunchdEnvironmentVariables(t *testing.T) {
	t.Run("only_xdg_data_home", func(t *testing.T) {
		home := testkit.Env(t)
		dataHome := filepath.Join(home, "custom-data")
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("PATH", t.TempDir())
		exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
		setArgs0(t, "xs")

		tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		parsed := parsePlist(t, readFileString(t, filepath.Join(home, "Library", "LaunchAgents", "xs-collect.plist")))
		wantEnv := map[string]any{"XDG_DATA_HOME": dataHome}
		if !reflect.DeepEqual(parsed["EnvironmentVariables"], wantEnv) {
			t.Errorf("EnvironmentVariables = %#v, want %#v", parsed["EnvironmentVariables"], wantEnv)
		}
	})

	t.Run("no_xdg_vars", func(t *testing.T) {
		home := testkit.Env(t)
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("PATH", t.TempDir())
		exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
		setArgs0(t, "xs")

		tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		parsed := parsePlist(t, readFileString(t, filepath.Join(home, "Library", "LaunchAgents", "xs-collect.plist")))
		if _, ok := parsed["EnvironmentVariables"]; ok {
			t.Errorf("unexpected EnvironmentVariables key: %#v", parsed["EnvironmentVariables"])
		}
	})
}

func TestLaunchdRejectsInvalidXMLBeforeWriting(t *testing.T) {
	cases := []struct {
		name    string
		exe     string
		xdgData string
	}{
		{"control_char_in_program", "/tmp/bad\x01path/xs", ""},
		{"escape_in_program", "/tmp/bad\x1bpath/xs", ""},
		{"invalid_utf8_in_program", "/tmp/bad\xffpath/xs", ""},
		{"control_char_in_env", "/tmp/good/xs", "/tmp/bad\x02data"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("XDG_DATA_HOME", tc.xdgData)
			t.Setenv("PATH", t.TempDir())
			setArgs0(t, "xs")

			tm := newFakeLaunchd(tc.exe, func(ctx context.Context, args ...string) (string, string, error) {
				return "", "", nil
			})
			err := tm.Install(context.Background())
			if err == nil {
				t.Fatal("Install() error = nil, want error")
			}
			assertPathMissing(t, filepath.Join(home, "Library"))
		})
	}
}

func TestLaunchdInstallAndReinstallCalls(t *testing.T) {
	home := testkit.Env(t)
	t.Setenv("PATH", t.TempDir())
	exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
	setArgs0(t, "xs")

	domain := fmt.Sprintf("gui/%d", os.Getuid())
	service := domain + "/xs-collect"
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "xs-collect.plist")

	var calls [][]string
	bootoutErr := errors.New("exit status 3")
	tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) > 0 && args[0] == "bootout" && bootoutErr != nil {
			return "", "Could not find service", bootoutErr
		}
		return "", "", nil
	})

	// First install: bootout fails because no job is loaded yet.
	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("first Install() error = %v", err)
	}
	wantCalls := [][]string{
		{"print", domain},
		{"bootout", service},
		{"enable", service},
		{"bootstrap", domain, plistPath},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("first Install calls = %v, want %v", calls, wantCalls)
	}

	// Second install: bootout succeeds, still one plist file and exact call order.
	calls = nil
	bootoutErr = nil
	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("second Install() error = %v", err)
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("second Install calls = %v, want %v", calls, wantCalls)
	}

	entries, err := os.ReadDir(filepath.Dir(plistPath))
	if err != nil {
		t.Fatalf("readdir LaunchAgents: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "xs-collect.plist" {
		t.Fatalf("LaunchAgents entries = %v, want only xs-collect.plist", entries)
	}
}

func TestLaunchdPrintFailsAndSupported(t *testing.T) {
	cases := []struct {
		name string
		err  error
		serr string
	}{
		{"no_launchctl", exec.ErrNotFound, ""},
		{"no_gui_session", errors.New("exit status 113"), "Could not find domain for uid"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := testkit.Env(t)
			exe := filepath.Join(home, "bin", "xs")
			var calls [][]string
			tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
				calls = append(calls, append([]string(nil), args...))
				return "", tc.serr, tc.err
			})

			if tm.Supported() {
				t.Errorf("Supported() = true, want false")
			}
			calls = nil
			err := tm.Install(context.Background())
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("Install() error = %v, want ErrUnsupported", err)
			}
			if len(calls) != 1 || calls[0][0] != "print" {
				t.Fatalf("calls = %v, want only print", calls)
			}
			assertPathMissing(t, filepath.Join(home, "Library"))
		})
	}

	t.Run("supported_true", func(t *testing.T) {
		tm := newFakeLaunchd("/bin/xs", func(ctx context.Context, args ...string) (string, string, error) {
			if len(args) == 2 && args[0] == "print" && args[1] == fmt.Sprintf("gui/%d", os.Getuid()) {
				return "ok", "", nil
			}
			return "", "", errors.New("unexpected call")
		})
		if !tm.Supported() {
			t.Errorf("Supported() = false, want true")
		}
	})
}

func TestLaunchdBootstrapRetryAndRollback(t *testing.T) {
	domain := fmt.Sprintf("gui/%d", os.Getuid())

	t.Run("fails_twice_then_succeeds", func(t *testing.T) {
		home := testkit.Env(t)
		t.Setenv("PATH", t.TempDir())
		exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
		setArgs0(t, "xs")

		var bootstraps int
		var waits []time.Duration
		tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			if args[0] == "bootstrap" {
				bootstraps++
				if bootstraps <= 2 {
					return "", "Bootstrap failed: 5: Input/output error", errors.New("exit status 5")
				}
			}
			return "", "", nil
		})
		tm.sleep = func(ctx context.Context, d time.Duration) error {
			waits = append(waits, d)
			return nil
		}

		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		if bootstraps != 3 {
			t.Errorf("bootstrap calls = %d, want 3", bootstraps)
		}
		wantWaits := []time.Duration{time.Second, time.Second}
		if !reflect.DeepEqual(waits, wantWaits) {
			t.Errorf("waits = %v, want %v", waits, wantWaits)
		}
	})

	t.Run("fails_all_with_previous_plist_restores_and_reloads", func(t *testing.T) {
		home := testkit.Env(t)
		t.Setenv("PATH", t.TempDir())
		exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
		setArgs0(t, "xs")

		agentDir := filepath.Join(home, "Library", "LaunchAgents")
		if err := os.MkdirAll(agentDir, 0o700); err != nil {
			t.Fatalf("mkdir LaunchAgents: %v", err)
		}
		plistPath := filepath.Join(agentDir, "xs-collect.plist")
		oldContent := "<?xml version=\"1.0\"?><plist><dict><key>Label</key><string>old</string></dict></plist>\n"
		if err := os.WriteFile(plistPath, []byte(oldContent), 0o600); err != nil {
			t.Fatalf("write old plist: %v", err)
		}

		var bootstraps int
		var waits []time.Duration
		var plistAtReload string
		tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			if args[0] == "bootstrap" {
				bootstraps++
				if bootstraps == 6 {
					plistAtReload = readFileString(t, plistPath)
					return "", "", nil
				}
				return "", "launchctl says boom", errors.New("exit status 5")
			}
			return "", "", nil
		})
		tm.sleep = func(ctx context.Context, d time.Duration) error {
			waits = append(waits, d)
			return nil
		}

		err := tm.Install(context.Background())
		if err == nil {
			t.Fatal("Install() error = nil, want error")
		}
		if !strings.Contains(err.Error(), "launchctl says boom") {
			t.Errorf("error %q missing launchctl output", err.Error())
		}
		if bootstraps != 6 {
			t.Errorf("bootstrap calls = %d, want 6 (5 attempts + 1 reload)", bootstraps)
		}
		wantWaits := []time.Duration{time.Second, time.Second, time.Second, time.Second}
		if !reflect.DeepEqual(waits, wantWaits) {
			t.Errorf("waits = %v, want %v", waits, wantWaits)
		}
		if got := readFileString(t, plistPath); got != oldContent {
			t.Errorf("plist after rollback = %q, want %q", got, oldContent)
		}
		if plistAtReload != oldContent {
			t.Errorf("plist during reload bootstrap = %q, want old content %q", plistAtReload, oldContent)
		}
		_ = domain
	})

	t.Run("fails_all_without_previous_plist_removes_new", func(t *testing.T) {
		home := testkit.Env(t)
		t.Setenv("PATH", t.TempDir())
		exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
		setArgs0(t, "xs")

		var bootstraps int
		tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			if args[0] == "bootstrap" {
				bootstraps++
				return "", "cannot bootstrap", errors.New("exit status 5")
			}
			return "", "", nil
		})

		err := tm.Install(context.Background())
		if err == nil {
			t.Fatal("Install() error = nil, want error")
		}
		if !strings.Contains(err.Error(), "cannot bootstrap") {
			t.Errorf("error %q missing launchctl output", err.Error())
		}
		if bootstraps != 5 {
			t.Errorf("bootstrap calls = %d, want 5", bootstraps)
		}
		assertPathMissing(t, filepath.Join(home, "Library", "LaunchAgents", "xs-collect.plist"))
	})

	t.Run("context_canceled_during_wait", func(t *testing.T) {
		home := testkit.Env(t)
		t.Setenv("PATH", t.TempDir())
		exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
		setArgs0(t, "xs")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var bootstraps int
		tm := NewLaunchd()
		tm.executable = func() (string, error) { return exe, nil }
		tm.run = func(ctx context.Context, args ...string) (string, string, error) {
			if args[0] == "bootstrap" {
				bootstraps++
				go func() {
					time.Sleep(20 * time.Millisecond)
					cancel()
				}()
				return "", "still unloading", errors.New("exit status 5")
			}
			return "", "", nil
		}

		start := time.Now()
		err := tm.Install(ctx)
		elapsed := time.Since(start)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Install() error = %v, want context.Canceled", err)
		}
		if bootstraps != 1 {
			t.Errorf("bootstrap calls = %d, want 1", bootstraps)
		}
		if elapsed >= 500*time.Millisecond {
			t.Errorf("wait took %v, expected prompt cancellation", elapsed)
		}
		assertPathMissing(t, filepath.Join(home, "Library", "LaunchAgents", "xs-collect.plist"))
	})
}

func TestLaunchdLogFileAndDirModes(t *testing.T) {
	home := testkit.Env(t)
	t.Setenv("PATH", t.TempDir())
	exe := makeLaunchdScript(t, filepath.Join(home, "bin", "xs"), "#!/bin/sh\n")
	setArgs0(t, "xs")

	agentDir := filepath.Join(home, "Library", "LaunchAgents")
	logDir := filepath.Join(home, "Library", "Logs")
	for _, d := range []string{agentDir, logDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatalf("chmod %s: %v", d, err)
		}
	}

	tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
		return "", "", nil
	})
	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("first Install() error = %v", err)
	}

	for _, d := range []string{agentDir, logDir} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatalf("stat %s: %v", d, err)
		}
		if perm := fi.Mode().Perm(); perm != 0o755 {
			t.Errorf("%s mode = %#o, want 0755", d, perm)
		}
	}

	logPath := filepath.Join(logDir, "xs-collect.log")
	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("new log mode = %#o, want 0600", perm)
	}

	const existing = "earlier collect line\n"
	if err := os.WriteFile(logPath, []byte(existing), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}
	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("second Install() error = %v", err)
	}
	if got := readFileString(t, logPath); got != existing {
		t.Errorf("log after reinstall = %q, want %q", got, existing)
	}
}

func TestLaunchdProgramResolutionLink(t *testing.T) {
	installAndGetPath := func(t *testing.T, home, exe string) string {
		t.Helper()
		tm := newFakeLaunchd(exe, func(ctx context.Context, args ...string) (string, string, error) {
			return "", "", nil
		})
		if err := tm.Install(context.Background()); err != nil {
			t.Fatalf("Install() error = %v", err)
		}
		parsed := parsePlist(t, readFileString(t, filepath.Join(home, "Library", "LaunchAgents", "xs-collect.plist")))
		args, ok := parsed["ProgramArguments"].([]any)
		if !ok || len(args) != 2 || args[1] != "collect" {
			t.Fatalf("unexpected ProgramArguments: %#v", parsed["ProgramArguments"])
		}
		s, ok := args[0].(string)
		if !ok {
			t.Fatalf("ProgramArguments[0] is %T, want string", args[0])
		}
		return s
	}

	t.Run("path_link_started_through_link_and_updated", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "#!/bin/sh\necho 0.1.0\n")
		v2 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.2.0", "bin", "xs"), "#!/bin/sh\necho 0.2.0\n")
		pathDir := filepath.Join(home, "brew", "bin")
		if err := os.MkdirAll(pathDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", pathDir, err)
		}
		link := filepath.Join(pathDir, "xs")
		if err := os.Symlink(v1, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		t.Setenv("PATH", pathDir)
		setArgs0(t, link)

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
		v1 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "#!/bin/sh\necho 0.1.0\n")
		v2 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.2.0", "bin", "xs"), "#!/bin/sh\necho 0.2.0\n")
		pathDir := filepath.Join(home, "brew", "bin")
		if err := os.MkdirAll(pathDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", pathDir, err)
		}
		link := filepath.Join(pathDir, "xs")
		if err := os.Symlink(v1, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		t.Setenv("PATH", pathDir)
		setArgs0(t, v1)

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
		v1 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "#!/bin/sh\necho 0.1.0\n")
		linkDir := filepath.Join(home, "custom-bin")
		if err := os.MkdirAll(linkDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", linkDir, err)
		}
		link := filepath.Join(linkDir, "xs")
		if err := os.Symlink(v1, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		t.Setenv("PATH", t.TempDir())
		setArgs0(t, link)

		got := installAndGetPath(t, home, v1)
		if got != link {
			t.Fatalf("named path = %q, want %q", got, link)
		}
	})

	t.Run("local_bin_wins_over_path_and_args0", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "#!/bin/sh\necho 0.1.0\n")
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
		setArgs0(t, pathLink)

		got := installAndGetPath(t, home, v1)
		if got != localLink {
			t.Fatalf("named path = %q, want %q", got, localLink)
		}
	})

	t.Run("local_bin_different_program_ignored", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "#!/bin/sh\necho 0.1.0\n")
		other := makeLaunchdScript(t, filepath.Join(home, "other", "xs"), "#!/bin/sh\necho other\n")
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
		setArgs0(t, v1)

		got := installAndGetPath(t, home, v1)
		if got != pathLink {
			t.Fatalf("named path = %q, want %q", got, pathLink)
		}
	})

	t.Run("other_xs_on_path_ignored", func(t *testing.T) {
		home := testkit.Env(t)
		v1 := makeLaunchdScript(t, filepath.Join(home, "Cellar", "xs", "0.1.0", "bin", "xs"), "#!/bin/sh\necho 0.1.0\n")
		pathDir := filepath.Join(home, "other-bin")
		makeLaunchdScript(t, filepath.Join(pathDir, "xs"), "#!/bin/sh\necho other\n")
		t.Setenv("PATH", pathDir)
		setArgs0(t, "xs")

		got := installAndGetPath(t, home, v1)
		if got != v1 {
			t.Fatalf("named path = %q, want %q", got, v1)
		}
	})
}
