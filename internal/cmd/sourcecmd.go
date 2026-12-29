package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/rooms"
)

const (
	sourceSearchHint      = `To search for the word "source": xs search source ...`
	sourceFixedListNotice = "Once sources is in the file, only the sources in it count, so a tool that a later version of xs learns to read has to be added there too."
	sourceUsage           = "Usage: xs source list\n       xs source add [--attended] NAME DIR"
	sourceListUsage       = "Usage: xs source list"
	sourceAddUsage        = "Usage: xs source add [--attended] NAME DIR"
)

// Source handles `xs source list` and `xs source add [--attended] NAME DIR`.
func Source(ctx context.Context, streams IO, args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(streams.Err, sourceUsage)
		_, _ = fmt.Fprintln(streams.Err, sourceSearchHint)
		return ExitUsage
	}
	switch args[0] {
	case "help", "-h", "--help":
		return writeHelp(streams.Out, "source", nil)
	case "list":
		return sourceList(ctx, streams, args[1:])
	case "add":
		return sourceAdd(ctx, streams, args[1:])
	default:
		_, _ = fmt.Fprintln(streams.Err, sourceUsage)
		_, _ = fmt.Fprintln(streams.Err, sourceSearchHint)
		return ExitUsage
	}
}

func sourceList(ctx context.Context, streams IO, args []string) int {
	fs := flag.NewFlagSet("source list", flag.ContinueOnError)
	quietFlags(fs)
	if err := fs.Parse(args); err != nil {
		code := flagResult(streams, "source", nil, err)
		if code == ExitUsage {
			_, _ = fmt.Fprintln(streams.Err, sourceSearchHint)
		}
		return code
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(streams.Err, sourceListUsage)
		_, _ = fmt.Fprintln(streams.Err, sourceSearchHint)
		return ExitUsage
	}

	_, paths, err := config.Defaults()
	if err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}
	settingsPath := config.SettingsFile(paths.Settings)
	if _, _, err := resolveSettingsFile(settingsPath); err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	cfg, _, err := config.Load(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	for _, s := range cfg.Sources {
		kind := s.Kind
		if kind == "worker" {
			kind = "session-format"
		}
		parts := []string{
			SanitizeLine(s.Name),
			"kind=" + SanitizeLine(kind),
		}
		if s.Worker {
			parts = append(parts, "[unattended]")
		}
		if s.Hidden {
			parts = append(parts, "[hidden]")
		}
		if fi, statErr := os.Stat(s.Path); statErr != nil || !fi.IsDir() {
			parts = append(parts, "[no such folder]")
		}
		parts = append(parts, SanitizeLine(s.Path))
		if _, err := fmt.Fprintln(streams.Out, strings.Join(parts, " ")); err != nil {
			return ExitFail
		}
	}
	return ExitOK
}

func sourceAdd(ctx context.Context, streams IO, args []string) int {
	fs := flag.NewFlagSet("source add", flag.ContinueOnError)
	quietFlags(fs)
	attended := fs.Bool("attended", false, "mark the source as attended (writes \"unattended\": false)")
	words, err := parseArgs(fs, args)
	if err != nil {
		code := flagResult(streams, "source", nil, err)
		if code == ExitUsage {
			_, _ = fmt.Fprintln(streams.Err, sourceSearchHint)
		}
		return code
	}
	if len(words) != 2 {
		_, _ = fmt.Fprintln(streams.Err, sourceAddUsage)
		_, _ = fmt.Fprintln(streams.Err, sourceSearchHint)
		return ExitUsage
	}

	name, dirArg := words[0], words[1]
	if err := ctx.Err(); err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	defaults, paths, err := config.Defaults()
	if err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}
	settingsPath := config.SettingsFile(paths.Settings)
	target, exists, err := resolveSettingsFile(settingsPath)
	if err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	var rawBytes []byte
	cfg := defaults
	if exists {
		rawBytes, err = os.ReadFile(target)
		if err != nil {
			_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: read settings "+settingsPath+": "+err.Error()))
			return ExitFail
		}
		cfg, err = config.LoadBytes(rawBytes, defaults)
		if err != nil {
			_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: parse settings "+settingsPath+": "+err.Error()))
			return ExitFail
		}
	}
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = paths.Data
	}

	if err := validateNewSourceName(name, cfg.Sources, defaults.Sources); err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	absDir, err := validateNewSourceDir(dirArg, dataDir, cfg.Sources)
	if err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	newSrc := config.Source{
		Name:   name,
		Kind:   "session-format",
		Path:   absDir,
		Worker: !*attended,
		Hidden: false,
	}
	updated, wroteDefaults, err := config.AddSourceJSON(rawBytes, defaults, newSrc)
	if err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	if !exists {
		dir := filepath.Dir(target)
		if fi, statErr := os.Stat(dir); statErr != nil || !fi.IsDir() {
			if err := fsx.MkdirPrivate(dir); err != nil {
				_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
				return ExitFail
			}
		}
	}
	if err := fsx.WriteAtomic(target, func(w io.Writer) error {
		_, werr := w.Write(updated)
		return werr
	}); err != nil {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("source: "+err.Error()))
		return ExitFail
	}

	var addedLine string
	if target != settingsPath {
		addedLine = fmt.Sprintf("Added source %s to %s (link to %s). The next xs collect reads it.", name, settingsPath, target)
	} else {
		addedLine = fmt.Sprintf("Added source %s to %s. The next xs collect reads it.", name, settingsPath)
	}
	if _, err := fmt.Fprintln(streams.Out, SanitizeLine(addedLine)); err != nil {
		return ExitFail
	}
	if !*attended {
		line := `Its sessions are labelled [unattended]; if you type in that tool yourself, set "unattended": false in the settings file (or pass --attended next time).`
		if _, err := fmt.Fprintln(streams.Out, SanitizeLine(line)); err != nil {
			return ExitFail
		}
	}
	if wroteDefaults {
		if _, err := fmt.Fprintln(streams.Out, SanitizeLine(sourceFixedListNotice)); err != nil {
			return ExitFail
		}
	}
	return ExitOK
}

// resolveSettingsFile returns the real path to write for settingsPath.
// A symbolic link is followed so the target file is replaced instead of the
// link itself; a dangling link returns an error.
func resolveSettingsFile(settingsPath string) (target string, exists bool, err error) {
	lfi, err := os.Lstat(settingsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			parent := filepath.Dir(settingsPath)
			if plfi, pErr := os.Lstat(parent); pErr == nil && plfi.Mode()&os.ModeSymlink != 0 {
				if _, eErr := filepath.EvalSymlinks(parent); eErr != nil {
					return "", false, fmt.Errorf("settings folder link %s leads nowhere: %w", parent, eErr)
				}
			}
			return settingsPath, false, nil
		}
		return "", false, fmt.Errorf("stat settings %s: %w", settingsPath, err)
	}

	if lfi.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(settingsPath)
		if err != nil {
			return "", false, fmt.Errorf("settings file link %s leads nowhere: %w", settingsPath, err)
		}
		fi, err := os.Stat(resolved)
		if err != nil {
			return "", false, fmt.Errorf("stat settings target %s: %w", resolved, err)
		}
		if !fi.Mode().IsRegular() {
			return "", false, fmt.Errorf("settings target %s is not a regular file", resolved)
		}
		return resolved, true, nil
	}

	if !lfi.Mode().IsRegular() {
		return "", false, fmt.Errorf("settings file %s is not a regular file", settingsPath)
	}
	return settingsPath, true, nil
}

func validateNewSourceName(name string, configured, builtins []config.Source) error {
	if name == "" || !(core.SessionID{Source: name, Native: "x"}).Valid() {
		return fmt.Errorf("invalid source name %q", name)
	}
	for _, s := range configured {
		if s.Name == name {
			return fmt.Errorf("source name %q is already taken", name)
		}
	}
	for _, s := range builtins {
		if s.Name == name {
			return fmt.Errorf("source name %q is reserved for a built-in source", name)
		}
	}
	return nil
}

func validateNewSourceDir(dirArg, dataDir string, configured []config.Source) (absDir string, err error) {
	if dirArg == "" {
		return "", errors.New("source folder cannot be empty")
	}
	expanded, err := expandHome(dirArg)
	if err != nil {
		return "", err
	}
	absDir, err = filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve folder %q: %w", dirArg, err)
	}
	absDir = filepath.Clean(absDir)

	fi, err := os.Stat(absDir)
	if err != nil {
		return "", fmt.Errorf("folder %q cannot be used: %w", absDir, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%q is not a folder", absDir)
	}
	resolvedDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", fmt.Errorf("resolve links in %q: %w", absDir, err)
	}
	resolvedDir = filepath.Clean(resolvedDir)

	cleanData := filepath.Clean(dataDir)
	resolvedData := rooms.ResolveLinks(cleanData)
	overlap, err := pathsOverlap(absDir, cleanData)
	if err != nil {
		return "", fmt.Errorf("cannot compare folder %q with xs data folder %q: %w", absDir, dataDir, err)
	}
	if !overlap {
		overlap, err = pathsOverlap(resolvedDir, resolvedData)
		if err != nil {
			return "", fmt.Errorf("cannot compare folder %q with xs data folder %q: %w", absDir, dataDir, err)
		}
	}
	if overlap {
		return "", fmt.Errorf("folder %q overlaps the xs data folder %q", absDir, dataDir)
	}

	for _, s := range configured {
		cleanOther := filepath.Clean(s.Path)
		resolvedOther := rooms.ResolveLinks(cleanOther)
		overlap, err := pathsOverlap(absDir, cleanOther)
		if err != nil {
			return "", fmt.Errorf("cannot compare folder %q with source %q (%q): %w", absDir, s.Name, s.Path, err)
		}
		if !overlap {
			overlap, err = pathsOverlap(resolvedDir, resolvedOther)
			if err != nil {
				return "", fmt.Errorf("cannot compare folder %q with source %q (%q): %w", absDir, s.Name, s.Path, err)
			}
		}
		if overlap {
			return "", fmt.Errorf("folder %q overlaps source %q (%q)", absDir, s.Name, s.Path)
		}
	}
	return absDir, nil
}

func pathsOverlap(a, b string) (bool, error) {
	below, err := rooms.Below(a, b)
	if err != nil {
		return false, err
	}
	if below {
		return true, nil
	}
	return rooms.Below(b, a)
}
