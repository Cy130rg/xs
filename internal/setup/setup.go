package setup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"xs/internal/ask"
	"xs/internal/config"
	"xs/internal/leaveout"
	"xs/internal/rooms"
	"xs/internal/source"
	"xs/internal/timer"
)

// Run guides first-time setup without locking or creating files before "yes".
// It refuses a data folder in a git checkout, lists sources, asks, runs
// collect, and then installs tm. done is true once collect has been called.
// A nil in, or one that ends without a line, means that no person can answer.
func Run(ctx context.Context, cfg config.Config, paths config.Paths, sources []source.Source, tm timer.Timer, collect func(context.Context) bool, in io.Reader, term *os.File, out io.Writer) (done bool, err error) {
	if err = ctx.Err(); err != nil {
		return false, fmt.Errorf("setup: %w", err)
	}
	settingsFile := config.SettingsFile(paths.Settings)
	if err = checkNoGit(cfg.DataDir, settingsFile); err != nil {
		return false, err
	}
	if out == nil {
		return false, errors.New("setup: nil output")
	}
	srcPaths := make(map[string]string, len(cfg.Sources))
	for _, s := range cfg.Sources {
		srcPaths[s.Name] = s.Path
	}
	total := 0
	for _, src := range sources {
		items, listErr := src.List(ctx)
		if err = ctx.Err(); err != nil {
			return false, fmt.Errorf("setup: %w", err)
		}
		total += len(items)
		var newest time.Time
		for _, it := range items {
			if it.Modified.After(newest) {
				newest = it.Modified
			}
		}
		extra := ""
		if !newest.IsZero() {
			extra += ", newest " + newest.Local().Format("2006-01-02")
		}
		if listErr != nil {
			extra += " (not everything could be read)"
		}
		sfx := map[bool]string{true: "", false: "s"}[len(items) == 1]
		if _, err = fmt.Fprintf(out, "%s: %d session%s in %q%s\n", src.Name(), len(items), sfx, srcPaths[src.Name()], extra); err != nil {
			return false, err
		}
	}
	if total == 0 {
		_, err = fmt.Fprintf(out, "No sessions found in the folders above. If you haven't used your AI tool on this computer yet, use it once, then run xs setup again. The folders are set in %q.\n", settingsFile)
		return false, err
	}
	timerLine := timer.Describe(tm)
	if timerLine == "" {
		timerLine = "install the systemd user timer xs-collect.timer to collect every 15 minutes while you are logged in"
		if !timer.Supported(tm) {
			timerLine = "not collect by itself: the timer needs systemd, which isn't running here, so run xs collect every 15 minutes yourself, for example with cron"
		}
	}
	scrubLine := "scrub known key formats first"
	switch n := len(cfg.SecretFiles); n {
	case 0:
	case 1:
		scrubLine = "scrub known key formats and 1 secret file first"
	default:
		scrubLine = fmt.Sprintf("scrub known key formats and %d secret files first", n)
	}
	if _, err = fmt.Fprintf(out, "xs will:\n- copy sessions to %q (readable only by you) and build an index\n- %s (this still misses some secrets)\n- %s\n- send nothing over the network\nFolders containing a %s file are left out. To leave a folder out, stop here and run: xs leave-out DIR\nSettings file: %q\n", cfg.DataDir, scrubLine, timerLine, leaveout.MarkerName, settingsFile); err != nil {
		return false, err
	}
	var lines *bufio.Reader
	if in != nil {
		var ok bool
		if lines, ok = in.(*bufio.Reader); !ok {
			lines = bufio.NewReader(in)
		}
	}
	yes, err := ask.YesNo(out, "Continue? [Y/n] ", lines, term)
	if errors.Is(err, io.EOF) {
		_, err = fmt.Fprintln(out, "\nNothing was copied and no timer was installed. A person has to run xs setup in a terminal window of its own and answer there; with ! in an AI session it does not work.")
		return false, err
	}
	if err != nil {
		return false, err
	}
	if !yes {
		_, err = fmt.Fprintln(out, "Nothing was copied and no timer was installed.")
		return false, err
	}
	if collect == nil || tm == nil {
		return false, errors.New("setup: nil collect or timer")
	}
	var errs []error
	if !collect(ctx) {
		errs = append(errs, errors.New("not everything was collected; the next xs collect will try again"))
	}
	if err = tm.Install(ctx); errors.Is(err, timer.ErrUnsupported) {
		if _, werr := fmt.Fprintln(out, "No supported timer on this system; run xs collect yourself."); werr != nil {
			errs = append(errs, werr)
		}
	} else if err != nil {
		errs = append(errs, fmt.Errorf("install timer (run xs setup again): %w", err))
	}
	return true, errors.Join(errs...)
}

func checkNoGit(dataDir, settingsFile string) error {
	checkErr := func(err error) error {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return fmt.Errorf("cannot check data folder %q for git checkout: %w", dataDir, err)
	}
	if !filepath.IsAbs(dataDir) || slices.Contains(strings.Split(dataDir, "/"), "..") {
		return fmt.Errorf("cannot check data folder %q: must be an absolute path without \"..\"; change data_dir in %q", dataDir, settingsFile)
	}
	clean := filepath.Clean(dataDir)
	resolved := rooms.ResolveLinks(clean)
	starts := []string{resolved}
	if resolved != clean {
		starts = append(starts, clean)
	}
	for _, start := range starts {
		for dir := start; ; dir = filepath.Dir(dir) {
			if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
				return fmt.Errorf("data folder %q is inside git checkout %q; change data_dir in %q", dataDir, dir, settingsFile)
			} else if !errors.Is(err, os.ErrNotExist) {
				return checkErr(err)
			}
			if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				if _, err = filepath.EvalSymlinks(dir); err != nil {
					return checkErr(err)
				}
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return checkErr(err)
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	return nil
}
