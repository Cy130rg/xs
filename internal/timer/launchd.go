package timer

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"xs/internal/fsx"
)

const (
	launchdLabel       = "xs-collect"
	launchdPlist       = "xs-collect.plist"
	launchdLog         = "xs-collect.log"
	bootstrapAttempts  = 5
	bootstrapRetryWait = time.Second
)

var _ Timer = (*Launchd)(nil)

// Launchd manages the macOS launchd user agent for xs collect.
type Launchd struct {
	run        func(ctx context.Context, args ...string) (stdout, stderr string, err error)
	executable func() (string, error)
	sleep      func(ctx context.Context, d time.Duration) error
}

// NewLaunchd returns a macOS launchd user Timer.
func NewLaunchd() *Launchd { return &Launchd{} }

func launchdDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

// Supported reports whether this user has a launchd GUI domain.
func (l *Launchd) Supported() bool {
	_, _, err := l.launchctl(context.Background(), "print", launchdDomain())
	return err == nil
}

// Describe returns the setup line for the macOS launchd timer.
func (l *Launchd) Describe() string {
	if !l.Supported() {
		return "not collect by itself: the timer needs a login on the Mac's own screen, so run xs setup again there, or run xs collect yourself"
	}
	return "install the launchd job xs-collect to collect every 15 minutes while you are logged in"
}

// Install writes and loads the launchd agent plist for xs collect.
func (l *Launchd) Install(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("launchd timer install: %w", err)
	}
	domain := launchdDomain()
	service := domain + "/" + launchdLabel

	if stdout, stderr, err := l.launchctl(ctx, "print", domain); err != nil {
		return launchctlUnsupportedErr(ctx, stdout, stderr, err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("launchd timer install: resolve home directory: %w", err)
	}
	agentDir := filepath.Join(home, "Library", "LaunchAgents")
	plistPath := filepath.Join(agentDir, launchdPlist)
	logDir := filepath.Join(home, "Library", "Logs")
	logPath := filepath.Join(logDir, launchdLog)

	program, err := ResolveProgram(l.executable)
	if err != nil {
		return fmt.Errorf("launchd timer install: %w", err)
	}
	plistContent, err := renderPlist(program, logPath)
	if err != nil {
		return fmt.Errorf("launchd timer install: %w", err)
	}

	var prev []byte
	hadPrev := false
	data, readErr := os.ReadFile(plistPath)
	if readErr == nil {
		prev = data
		hadPrev = true
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("launchd timer install: read %s: %w", plistPath, readErr)
	}

	if err := ensureDir(agentDir); err != nil {
		return fmt.Errorf("launchd timer install: %w", err)
	}
	if err := ensureDir(logDir); err != nil {
		return fmt.Errorf("launchd timer install: %w", err)
	}
	logFile, err := fsx.OpenPrivate(logPath)
	if err != nil {
		return fmt.Errorf("launchd timer install: %w", err)
	}
	if err := logFile.Close(); err != nil {
		return fmt.Errorf("launchd timer install: close %s: %w", logPath, err)
	}
	if err := writeUnitAtomic(plistPath, plistContent); err != nil {
		return fmt.Errorf("launchd timer install: %w", err)
	}

	rollback := func() {
		if hadPrev {
			_ = writeUnitAtomic(plistPath, string(prev))
			_, _, _ = l.launchctl(context.WithoutCancel(ctx), "bootstrap", domain, plistPath)
		} else {
			_ = os.Remove(plistPath)
		}
	}

	// Ignore bootout failure: usually no job is loaded yet.
	_, _, _ = l.launchctl(ctx, "bootout", service)
	if ctxErr := ctx.Err(); ctxErr != nil {
		rollback()
		return fmt.Errorf("launchd timer install: %w", ctxErr)
	}

	if stdout, stderr, err := l.launchctl(ctx, "enable", service); err != nil {
		rollback()
		return launchctlErr(ctx, "install", []string{"enable", service}, stdout, stderr, err)
	}

	var lastStdout, lastStderr string
	var lastErr error
	for attempt := 0; attempt < bootstrapAttempts; attempt++ {
		if attempt > 0 {
			if err := l.wait(ctx, bootstrapRetryWait); err != nil {
				rollback()
				return fmt.Errorf("launchd timer install: %w", err)
			}
		}
		lastStdout, lastStderr, lastErr = l.launchctl(ctx, "bootstrap", domain, plistPath)
		if lastErr == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			rollback()
			return fmt.Errorf("launchd timer install: %w", ctxErr)
		}
	}
	rollback()
	return launchctlErr(ctx, "install", []string{"bootstrap", domain, plistPath}, lastStdout, lastStderr, lastErr)
}

func (l *Launchd) wait(ctx context.Context, d time.Duration) error {
	if l.sleep != nil {
		return l.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (l *Launchd) launchctl(ctx context.Context, args ...string) (string, string, error) {
	if l.run != nil {
		return l.run(ctx, args...)
	}
	cmd := exec.CommandContext(ctx, "launchctl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func launchctlUnsupportedErr(ctx context.Context, stdout, stderr string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("launchd timer install: %w", ctxErr)
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("launchd timer install: launchctl not found: %w", ErrUnsupported)
	}
	if detail := strings.TrimSpace(stderr); detail != "" {
		return fmt.Errorf("launchd timer install: no launchd GUI session: %s: %w", detail, ErrUnsupported)
	}
	if detail := strings.TrimSpace(stdout); detail != "" {
		return fmt.Errorf("launchd timer install: no launchd GUI session: %s: %w", detail, ErrUnsupported)
	}
	return fmt.Errorf("launchd timer install: no launchd GUI session: %w", ErrUnsupported)
}

func launchctlErr(ctx context.Context, op string, args []string, stdout, stderr string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("launchd timer %s: %w", op, ctxErr)
	}
	if detail := strings.TrimSpace(stderr); detail != "" {
		return fmt.Errorf("launchd timer %s: launchctl %s: %s: %w", op, strings.Join(args, " "), detail, err)
	}
	if detail := strings.TrimSpace(stdout); detail != "" {
		return fmt.Errorf("launchd timer %s: launchctl %s: %s: %w", op, strings.Join(args, " "), detail, err)
	}
	return fmt.Errorf("launchd timer %s: launchctl %s: %w", op, strings.Join(args, " "), err)
}

func isXMLChar(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) ||
		(r >= 0xE000 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0x10FFFF)
}

func xmlEscape(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("path contains invalid UTF-8")
	}
	for _, r := range s {
		if !isXMLChar(r) {
			return "", fmt.Errorf("value contains character U+%04X that XML cannot represent", r)
		}
	}
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func renderPlist(program, logPath string) (string, error) {
	escProgram, err := xmlEscape(program)
	if err != nil {
		return "", fmt.Errorf("program path: %w", err)
	}
	escLog, err := xmlEscape(logPath)
	if err != nil {
		return "", fmt.Errorf("log path: %w", err)
	}

	type envEntry struct{ key, val string }
	var envEntries []envEntry
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if val := os.Getenv(key); val != "" {
			escVal, err := xmlEscape(val)
			if err != nil {
				return "", fmt.Errorf("%s: %w", key, err)
			}
			envEntries = append(envEntries, envEntry{key: key, val: escVal})
		}
	}

	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n")
	b.WriteString("<dict>\n")
	b.WriteString("\t<key>Label</key>\n")
	b.WriteString("\t<string>" + launchdLabel + "</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n")
	b.WriteString("\t<array>\n")
	b.WriteString("\t\t<string>" + escProgram + "</string>\n")
	b.WriteString("\t\t<string>collect</string>\n")
	b.WriteString("\t</array>\n")
	b.WriteString("\t<key>StartCalendarInterval</key>\n")
	b.WriteString("\t<array>\n")
	for _, minute := range []int{0, 15, 30, 45} {
		b.WriteString("\t\t<dict>\n")
		b.WriteString("\t\t\t<key>Minute</key>\n")
		b.WriteString("\t\t\t<integer>" + strconv.Itoa(minute) + "</integer>\n")
		b.WriteString("\t\t</dict>\n")
	}
	b.WriteString("\t</array>\n")
	if len(envEntries) > 0 {
		b.WriteString("\t<key>EnvironmentVariables</key>\n")
		b.WriteString("\t<dict>\n")
		for _, e := range envEntries {
			b.WriteString("\t\t<key>" + e.key + "</key>\n")
			b.WriteString("\t\t<string>" + e.val + "</string>\n")
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("\t<key>ProcessType</key>\n")
	b.WriteString("\t<string>Background</string>\n")
	b.WriteString("\t<key>Nice</key>\n")
	b.WriteString("\t<integer>10</integer>\n")
	b.WriteString("\t<key>LowPriorityIO</key>\n")
	b.WriteString("\t<true/>\n")
	b.WriteString("\t<key>StandardOutPath</key>\n")
	b.WriteString("\t<string>" + escLog + "</string>\n")
	b.WriteString("\t<key>StandardErrorPath</key>\n")
	b.WriteString("\t<string>" + escLog + "</string>\n")
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String(), nil
}
