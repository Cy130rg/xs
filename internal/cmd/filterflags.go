package cmd

import (
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"xs/internal/core"
	"xs/internal/search"
)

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
// It replaces fs.Usage so help output omits flags with empty usage text (hiding
// silent aliases such as --room); callers that want a custom usage header must
// assign fs.Usage after calling BindFilterFlags and call printDefaults(fs).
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
			if *otherSet && *otherVal != v {
				return fmt.Errorf("folder given twice with different values (%q and %q)", *otherVal, v)
			}
			*selfVal = v
			*selfSet = true
			f.Room = v
			return nil
		})
	}
	bindFolder("folder", "filter by folder name or path", &folderVal, &folderSet, &roomVal, &roomSet)
	bindFolder("room", "", &roomVal, &roomSet, &folderVal, &folderSet)
	fs.BoolVar(&f.AllRooms, "A", false, "search all folders")
	fs.BoolVar(&f.AllRooms, "all", false, "search all folders")
	fs.Func("engine", "filter by engine name", nonEmptyFlag("engine", &f.Engine))
	fs.Func("model", "filter by model name", nonEmptyFlag("model", &f.Model))
	bindWhen("since", "include items at or after time", false, &f.Since)
	bindWhen("until", "include items before time", true, &f.Until)
	fs.BoolVar(&f.Workers, "W", false, "show only worker sessions")
	fs.BoolVar(&f.Workers, "worker", false, "show only worker sessions")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "Usage of %s:\n", fs.Name())
		printDefaults(fs)
	}
	return nil
}

// printDefaults prints flag help like flag.FlagSet.PrintDefaults, omitting
// flags whose usage text is empty.
func printDefaults(fs *flag.FlagSet) {
	w := fs.Output()
	fs.VisitAll(func(fl *flag.Flag) {
		if fl.Usage == "" {
			return
		}
		var b strings.Builder
		fmt.Fprintf(&b, "  -%s", fl.Name)
		name, usage := flag.UnquoteUsage(fl)
		if len(name) > 0 {
			b.WriteByte(' ')
			b.WriteString(name)
		}
		if b.Len() <= 4 {
			b.WriteByte('\t')
		} else {
			b.WriteString("\n    \t")
		}
		b.WriteString(strings.ReplaceAll(usage, "\n", "\n    \t"))
		if !isZeroValue(fl, fl.DefValue) {
			if fl.Value != nil {
				fmt.Fprintf(&b, " (default %v)", fl.DefValue)
			}
		}
		_, _ = fmt.Fprintln(w, b.String())
	})
}

func isZeroValue(fl *flag.Flag, value string) bool {
	switch value {
	case "", "0", "false", "0s":
		return true
	}
	return false
}

// bindKindFlag registers --kind on commands that accept it (search and recent).
// Enum validation is deferred to f.Validate.
func bindKindFlag(fs *flag.FlagSet, f *search.Filter) error {
	if fs == nil || f == nil {
		return fmt.Errorf("bind kind flag: nil flag set or filter")
	}
	usage := fmt.Sprintf("filter by session kind (%s, %s, %s)", core.KindConversation, core.KindJob, core.KindSubagent)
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
	roleUsage := fmt.Sprintf("filter by turn role (%s, %s, %s, %s, %s)",
		core.RoleUser, core.RoleAssistant, core.RoleToolCall, core.RoleToolResult, core.RoleHarness)
	fs.Func("role", roleUsage, func(v string) error {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("role cannot be empty")
		}
		f.Role = core.Role(v)
		return nil
	})
	fs.Func("tool", "filter by tool name", nonEmptyFlag("tool", &f.Tool))
	fs.Func("session", "filter by session ID or prefix", nonEmptyFlag("session", &f.Session))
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
