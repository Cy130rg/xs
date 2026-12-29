package cmd

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"xs/internal/core"
	"xs/internal/search"
)

func expandHome(v string) (string, error) {
	if v != "~" && !strings.HasPrefix(v, "~/") {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if v == "~" {
		return filepath.Clean(home), nil
	}
	return filepath.Join(home, v[2:]), nil
}

var filterNow = time.Now

func nonEmptyFlag(name string, dst *string) func(string) error {
	return func(v string) error {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s cannot be empty", name)
		}
		*dst = v
		return nil
	}
}

// BindFilterFlags registers the filter flags shared by search, recent, and show.
// It does not call f.Validate because flags have not been parsed yet.
// It silences fs with quietFlags: flagResult prints the help, without flags whose
// usage text is empty (silent aliases such as --room), and says what was wrong.
func BindFilterFlags(fs *flag.FlagSet, f *search.Filter) error {
	if fs == nil || f == nil {
		return fmt.Errorf("bind filter flags: nil flag set or filter")
	}
	bindWhen := func(name, usage string, end bool, dst *time.Time) {
		fs.Func(name, usage, func(v string) error {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("%s cannot be empty", name)
			}
			t, err := search.ParseWhen(v, filterNow(), end)
			if err != nil {
				return err
			}
			*dst = t
			return nil
		})
	}
	var folderVal, roomVal string
	var folderSet, roomSet bool
	bindFolder := func(name, usage string, selfVal *string, selfSet *bool, otherVal *string, otherSet *bool) {
		fs.Func(name, usage, func(v string) error {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("folder cannot be empty")
			}
			var err error
			if v, err = expandHome(v); err != nil {
				return err
			}
			if *otherSet && *otherVal != v {
				return fmt.Errorf("folder given twice with different values (%q and %q)", *otherVal, v)
			}
			*selfVal = v
			*selfSet = true
			f.Room = v
			return nil
		})
	}
	bindFolder("folder", "`DIR` one other folder, by name, or by path with the folders below it", &folderVal, &folderSet, &roomVal, &roomSet)
	bindFolder("room", "", &roomVal, &roomSet, &folderVal, &folderSet)
	fs.BoolVar(&f.AllRooms, "A", false, "all folders, not only the project you are in")
	fs.BoolVar(&f.AllRooms, "all", false, "")
	fs.Func("engine", "`NAME` only one tool, such as claude, agy or grok", nonEmptyFlag("engine", &f.Engine))
	fs.Func("model", "`NAME` only sessions with this model, such as opus", nonEmptyFlag("model", &f.Model))
	fs.Func("source", "`NAME` only this source, also if it is hidden", nonEmptyFlag("source", &f.Source))
	bindWhen("since", "`WHEN` not older than 30m, 12h, 3d, 2w or 2026-04-01", false, &f.Since)
	bindWhen("until", "`WHEN` not newer; a date counts to the end of that day", true, &f.Until)
	fs.BoolVar(&f.Workers, "W", false, "")
	fs.BoolVar(&f.Workers, "worker", false, "")
	quietFlags(fs)
	return nil
}

// printDefaults prints one line per flag, "  --since WHEN     text", with the
// word in backquotes that the usage text starts with as the value, and leaves out flags without usage text.
func printDefaults(w io.Writer, fs *flag.FlagSet) {
	fs.VisitAll(func(fl *flag.Flag) {
		if fl.Usage == "" {
			return
		}
		value, usage := "", fl.Usage
		if rest, ok := strings.CutPrefix(fl.Usage, "`"); ok {
			value, usage, _ = strings.Cut(rest, "` ")
			value = " " + value
		}
		name := dashes(fl.Name)
		if fl.Name == "A" {
			name = "-A, --all"
		}
		_, _ = fmt.Fprintf(w, "  %-15s  %s\n", name+value, usage)
	})
}

// bindKindFlag registers --kind on commands that accept it (search and recent).
// Enum validation is deferred to f.Validate.
func bindKindFlag(fs *flag.FlagSet, f *search.Filter) error {
	if fs == nil || f == nil {
		return fmt.Errorf("bind kind flag: nil flag set or filter")
	}
	usage := fmt.Sprintf("`KIND` only sessions of this kind: %s, %s or %s", core.KindConversation, core.KindJob, core.KindSubagent)
	fs.Func("kind", usage, func(v string) error {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("kind cannot be empty")
		}
		f.Kind = core.Kind(v)
		return nil
	})
	return nil
}

// bindSearchFilterFlags registers the search-only filter flags (--role, --tool,
// --session) alongside --kind. Enum validation is deferred to f.Validate.
func bindSearchFilterFlags(fs *flag.FlagSet, f *search.Filter) error {
	if fs == nil || f == nil {
		return fmt.Errorf("bind search filter flags: nil flag set or filter")
	}
	if err := bindKindFlag(fs, f); err != nil {
		return err
	}
	roleUsage := fmt.Sprintf("`ROLE` only turns of this role: %s, %s, %s, %s or %s",
		core.RoleUser, core.RoleAssistant, core.RoleToolCall, core.RoleToolResult, core.RoleSystem)
	fs.Func("role", roleUsage, func(v string) error {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("role cannot be empty")
		}
		f.Role = core.ParseRole(v)
		return nil
	})
	fs.Func("tool", "`NAME` only turns of this tool, such as Bash", nonEmptyFlag("tool", &f.Tool))
	fs.Func("session", "`ID` only this session; the beginning is enough", nonEmptyFlag("session", &f.Session))
	return nil
}

// parseArgs parses flags interleaved with positional words and returns the
// words in order. Everything after the first "--" is returned as a word, and
// "--" itself is never treated as a word or a flag value. A lone "-" is a word.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	if fs == nil {
		return nil, fmt.Errorf("parse args: nil flag set")
	}
	var tail []string
	if i := slices.Index(args, "--"); i >= 0 {
		tail = args[i+1:]
		args = args[:i]
	}
	if len(args) == 0 {
		if err := fs.Parse(nil); err != nil {
			return nil, err
		}
		if len(tail) == 0 {
			return nil, nil
		}
		return append([]string(nil), tail...), nil
	}
	var words []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rem := fs.Args()
		if len(rem) == 0 {
			break
		}
		words = append(words, rem[0])
		args = rem[1:]
	}
	return append(words, tail...), nil
}
