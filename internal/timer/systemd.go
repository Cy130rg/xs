//go:build linux

package timer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"xs/internal/fsx"
)

const (
	serviceUnit = "xs-collect.service"
	timerUnit   = "xs-collect.timer"

	timerUnitContent = "[Unit]\nDescription=Collect xs session transcripts\n\n[Timer]\nOnStartupSec=5min\nOnUnitActiveSec=15min\n\n[Install]\nWantedBy=timers.target\n"
)

var (
	systemdEnvEsc  = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	systemdExecEsc = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	noManagerMarks = []string{
		"failed to connect to bus",
		"failed to connect to user scope bus",
		"could not connect to bus",
		"failed to get d-bus connection",
		"not been booted with systemd",
		"no user manager",
	}
)

// Systemd manages the Linux systemd user timer for xs collect.
type Systemd struct {
	run        func(ctx context.Context, args ...string) (stdout, stderr string, err error)
	executable func() (string, error)
}

// NewSystemd returns a systemd user Timer.
func NewSystemd() *Systemd { return &Systemd{} }

// System returns the default Timer for the current operating system.
func System() Timer { return NewSystemd() }

// Supported reports whether this system has systemd's command.
func (s *Systemd) Supported() bool {
	if s.run != nil {
		return true
	}
	_, err := exec.LookPath("systemctl")
	return err == nil
}

// Install writes and enables the systemd user service and timer units.
func (s *Systemd) Install(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("systemd timer install: %w", err)
	}
	unitDir, servicePath, timerPath, err := unitPaths()
	if err != nil {
		return fmt.Errorf("systemd timer install: %w", err)
	}
	program, err := s.resolveProgram()
	if err != nil {
		return fmt.Errorf("systemd timer install: %w", err)
	}
	if err := ensureUnitDir(unitDir); err != nil {
		return fmt.Errorf("systemd timer install: %w", err)
	}

	targets := []struct{ path, content string }{
		{servicePath, renderService(program)},
		{timerPath, timerUnitContent},
	}
	prev := make([][]byte, len(targets))
	for i, t := range targets {
		data, readErr := os.ReadFile(t.path)
		if readErr == nil {
			prev[i] = data
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return fmt.Errorf("systemd timer install: read %s: %w", t.path, readErr)
		}
	}
	rollback := func(n int) {
		for i := n - 1; i >= 0; i-- {
			if prev[i] == nil {
				_ = os.Remove(targets[i].path)
			} else {
				_ = writeUnitAtomic(targets[i].path, string(prev[i]))
			}
		}
	}

	for i, t := range targets {
		if err := writeUnitAtomic(t.path, t.content); err != nil {
			rollback(i)
			return fmt.Errorf("systemd timer install: %w", err)
		}
	}
	for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", "enable", "--now", timerUnit}} {
		if stdout, stderr, err := s.systemctl(ctx, args...); err != nil {
			rollback(len(targets))
			return systemctlErr(ctx, "install", args, stdout, stderr, err)
		}
	}
	return nil
}

func unitPaths() (dir, servicePath, timerPath string, err error) {
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return "", "", "", fmt.Errorf("resolve home directory: %w", homeErr)
		}
		configHome = filepath.Join(home, ".config")
	}
	dir = filepath.Join(configHome, "systemd", "user")
	return dir, filepath.Join(dir, serviceUnit), filepath.Join(dir, timerUnit), nil
}

func ensureUnitDir(dir string) error {
	fi, err := os.Stat(dir)
	if err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	return fsx.MkdirPrivate(dir)
}

func (s *Systemd) resolveProgram() (string, error) {
	exeFn := s.executable
	if exeFn == nil {
		exeFn = os.Executable
	}
	exePath, err := exeFn()
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		linkPath := filepath.Join(home, ".local", "bin", "xs")
		linkInfo, lErr := os.Stat(linkPath)
		exeInfo, eErr := os.Stat(exePath)
		if lErr == nil && eErr == nil && os.SameFile(linkInfo, exeInfo) {
			return linkPath, nil
		}
	}
	return exePath, nil
}

func renderService(program string) string {
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=Collect xs session transcripts\n\n[Service]\nType=oneshot\nNice=10\nIOSchedulingClass=idle\n")
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if val := os.Getenv(key); val != "" {
			b.WriteString(`Environment="`)
			b.WriteString(systemdEnvEsc.Replace(key + "=" + val))
			b.WriteString("\"\n")
		}
	}
	b.WriteString(`ExecStart="`)
	b.WriteString(systemdExecEsc.Replace(program))
	b.WriteString("\" collect\n")
	return b.String()
}

func (s *Systemd) systemctl(ctx context.Context, args ...string) (string, string, error) {
	if s.run != nil {
		return s.run(ctx, args...)
	}
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func isNoUserManager(stderr string) bool {
	lower := strings.ToLower(stderr)
	for _, m := range noManagerMarks {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

func systemctlErr(ctx context.Context, op string, args []string, stdout, stderr string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("systemd timer %s: %w", op, ctxErr)
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("systemd timer %s: systemctl not found: %w", op, ErrUnsupported)
	}
	if isNoUserManager(stderr) {
		return fmt.Errorf("systemd timer %s: no systemd user manager running: %w", op, ErrUnsupported)
	}
	if detail := strings.TrimSpace(stderr); detail != "" {
		return fmt.Errorf("systemd timer %s: systemctl %s: %s: %w", op, strings.Join(args, " "), detail, err)
	}
	if detail := strings.TrimSpace(stdout); detail != "" {
		return fmt.Errorf("systemd timer %s: systemctl %s: %s: %w", op, strings.Join(args, " "), detail, err)
	}
	return fmt.Errorf("systemd timer %s: systemctl %s: %w", op, strings.Join(args, " "), err)
}

func writeUnitAtomic(path, content string) error {
	return fsx.WriteAtomic(path, func(w io.Writer) error {
		_, err := io.WriteString(w, content)
		return err
	})
}
