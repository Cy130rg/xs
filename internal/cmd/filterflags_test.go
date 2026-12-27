package cmd

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/search"
)

func TestBindFilterFlagsValidation(t *testing.T) {
	var f search.Filter
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	if err := BindFilterFlags(nil, &f); err == nil {
		t.Fatal("expected error for nil FlagSet")
	}
	if err := BindFilterFlags(fs, nil); err == nil {
		t.Fatal("expected error for nil Filter")
	}
	if err := BindFilterFlags(fs, &f); err != nil {
		t.Fatalf("BindFilterFlags() error = %v", err)
	}

	// Empty values are rejected for all five value-taking flags.
	for _, flagName := range []string{"--folder=", "--room=", "--engine=", "--model=", "--since=", "--until="} {
		var tmp search.Filter
		s := flag.NewFlagSet("test", flag.ContinueOnError)
		s.SetOutput(io.Discard)
		if err := BindFilterFlags(s, &tmp); err != nil {
			t.Fatal(err)
		}
		if err := s.Parse([]string{flagName}); err == nil {
			t.Errorf("expected error for %s", flagName)
		}
	}

	// Invalid --since/--until fail while parsing.
	for _, args := range [][]string{{"--since", "nope"}, {"--until", "-3d"}} {
		var tmp search.Filter
		s := flag.NewFlagSet("test", flag.ContinueOnError)
		s.SetOutput(io.Discard)
		if err := BindFilterFlags(s, &tmp); err != nil {
			t.Fatal(err)
		}
		if err := s.Parse(args); err == nil {
			t.Errorf("expected error for %v", args)
		}
	}

	// BindFilterFlags does not call Validate: conflicting flags parse without error.
	var conflict search.Filter
	cs := flag.NewFlagSet("test", flag.ContinueOnError)
	cs.SetOutput(io.Discard)
	if err := BindFilterFlags(cs, &conflict); err != nil {
		t.Fatal(err)
	}
	if err := cs.Parse([]string{"--room", "atlas", "-A"}); err != nil {
		t.Fatalf("conflicting flags failed during parse: %v", err)
	}
	if conflict.Room != "atlas" || !conflict.AllRooms {
		t.Fatalf("got %+v, want Room=atlas AllRooms=true", conflict)
	}

	// --folder and --room with the same value succeed; different values fail.
	for _, tc := range []struct {
		name    string
		args    []string
		want    string
		wantErr bool
	}{
		{name: "folder_only", args: []string{"--folder", "atlas"}, want: "atlas"},
		{name: "room_only", args: []string{"--room", "atlas"}, want: "atlas"},
		{name: "same_folder_then_room", args: []string{"--folder", "atlas", "--room", "atlas"}, want: "atlas"},
		{name: "same_room_then_folder", args: []string{"--room", "atlas", "--folder", "atlas"}, want: "atlas"},
		{name: "diff_folder_then_room", args: []string{"--folder", "atlas", "--room", "beta"}, wantErr: true},
		{name: "diff_room_then_folder", args: []string{"--room", "beta", "--folder", "atlas"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tmp search.Filter
			s := flag.NewFlagSet("test", flag.ContinueOnError)
			s.SetOutput(io.Discard)
			if err := BindFilterFlags(s, &tmp); err != nil {
				t.Fatal(err)
			}
			err := s.Parse(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Parse(%v) succeeded, want error", tc.args)
				}
				return
			}
			if err != nil || tmp.Room != tc.want {
				t.Fatalf("Parse(%v) = (room=%q, err=%v), want (%q, nil)", tc.args, tmp.Room, err, tc.want)
			}
		})
	}
}

func TestParseArgs(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}
	origNow := filterNow
	filterNow = func() time.Time { return time.Date(2026, 12, 24, 15, 0, 0, 0, ny) }
	t.Cleanup(func() { filterNow = origNow })

	cases := []struct {
		name      string
		args      []string
		wantWords []string
		want      search.Filter
		wantErr   bool
		wantHelp  bool
	}{
		{name: "no_args", args: nil, wantWords: nil},
		{
			name:      "flags_before_words",
			args:      []string{"--room", "pmo", "--engine", "claude", "--model", "opus 5.6", "-A", "-W", "install", "notes"},
			wantWords: []string{"install", "notes"},
			want:      search.Filter{Room: "pmo", Engine: "claude", Model: "opus 5.6", AllRooms: true, Workers: true},
		},
		{
			name:      "flags_after_words",
			args:      []string{"install", "notes", "--room", "pmo", "--all", "--worker"},
			wantWords: []string{"install", "notes"},
			want:      search.Filter{Room: "pmo", AllRooms: true, Workers: true},
		},
		{
			name:      "flags_between_words",
			args:      []string{"install", "--room=atlas", "notes", "--since", "2026-12-20", "--until", "2026-12-24", "now"},
			wantWords: []string{"install", "notes", "now"},
			want: search.Filter{
				Room:  "atlas",
				Since: time.Date(2026, 12, 20, 0, 0, 0, 0, ny),
				Until: time.Date(2026, 12, 25, 0, 0, 0, 0, ny),
			},
		},
		{
			name:      "double_dash_before_flag_word",
			args:      []string{"--room=pmo", "--", "-W", "--all"},
			wantWords: []string{"-W", "--all"},
			want:      search.Filter{Room: "pmo"},
		},
		{
			name:    "double_dash_not_flag_value",
			args:    []string{"--room", "--", "word"},
			wantErr: true,
		},
		{
			name:      "lone_dash_is_word",
			args:      []string{"-", "--room", "pmo", "notes"},
			wantWords: []string{"-", "notes"},
			want:      search.Filter{Room: "pmo"},
		},
		{
			name:    "unknown_flag",
			args:    []string{"--bogus"},
			wantErr: true,
		},
		{
			name:     "help_flag",
			args:     []string{"-h"},
			wantErr:  true,
			wantHelp: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var f search.Filter
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			if err := BindFilterFlags(fs, &f); err != nil {
				t.Fatalf("BindFilterFlags() error = %v", err)
			}
			words, err := parseArgs(fs, tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseArgs(%v) succeeded, want error", tc.args)
				}
				if tc.wantHelp && !errors.Is(err, flag.ErrHelp) {
					t.Fatalf("parseArgs(%v) error = %v, want flag.ErrHelp", tc.args, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseArgs(%v) error = %v", tc.args, err)
			}
			if !slices.Equal(words, tc.wantWords) {
				t.Errorf("words = %v, want %v", words, tc.wantWords)
			}
			if f.Room != tc.want.Room || f.AllRooms != tc.want.AllRooms || f.Engine != tc.want.Engine ||
				f.Model != tc.want.Model || f.Workers != tc.want.Workers ||
				!f.Since.Equal(tc.want.Since) || !f.Until.Equal(tc.want.Until) {
				t.Errorf("filter = %+v, want %+v", f, tc.want)
			}
		})
	}
}

func TestBindKindAndSearchFilterFlags(t *testing.T) {
	var f search.Filter
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	if err := bindKindFlag(nil, &f); err == nil {
		t.Fatal("expected error for nil FlagSet in bindKindFlag")
	}
	if err := bindKindFlag(fs, nil); err == nil {
		t.Fatal("expected error for nil Filter in bindKindFlag")
	}
	if err := bindSearchFilterFlags(nil, &f); err == nil {
		t.Fatal("expected error for nil FlagSet in bindSearchFilterFlags")
	}
	if err := bindSearchFilterFlags(fs, nil); err == nil {
		t.Fatal("expected error for nil Filter in bindSearchFilterFlags")
	}

	// BindFilterFlags alone (used by show) rejects all four flags.
	for _, args := range [][]string{
		{"--kind", "conversation"},
		{"--role", "user"},
		{"--tool", "Bash"},
		{"--session", "s1"},
	} {
		var tmp search.Filter
		s := flag.NewFlagSet("show", flag.ContinueOnError)
		s.SetOutput(io.Discard)
		if err := BindFilterFlags(s, &tmp); err != nil {
			t.Fatal(err)
		}
		if err := s.Parse(args); err == nil {
			t.Errorf("BindFilterFlags unexpectedly accepted %v", args)
		}
	}

	// bindKindFlag (used by recent) accepts --kind and rejects --role, --tool, --session.
	var rf search.Filter
	rfs := flag.NewFlagSet("recent", flag.ContinueOnError)
	rfs.SetOutput(io.Discard)
	if err := BindFilterFlags(rfs, &rf); err != nil {
		t.Fatal(err)
	}
	if err := bindKindFlag(rfs, &rf); err != nil {
		t.Fatal(err)
	}
	if err := rfs.Parse([]string{"--kind", "job"}); err != nil || rf.Kind != core.KindJob {
		t.Errorf("recent --kind job: err=%v kind=%q", err, rf.Kind)
	}
	for _, args := range [][]string{{"--role", "user"}, {"--tool", "Bash"}, {"--session", "s1"}} {
		var tmp search.Filter
		s := flag.NewFlagSet("recent", flag.ContinueOnError)
		s.SetOutput(io.Discard)
		if err := BindFilterFlags(s, &tmp); err != nil {
			t.Fatal(err)
		}
		if err := bindKindFlag(s, &tmp); err != nil {
			t.Fatal(err)
		}
		if err := s.Parse(args); err == nil {
			t.Errorf("bindKindFlag unexpectedly accepted %v", args)
		}
	}

	// Empty and whitespace-only values are rejected for all four flags.
	for _, arg := range []string{"--kind=", "--kind= ", "--role=", "--role= ", "--tool=", "--tool= ", "--session=", "--session= "} {
		var tmp search.Filter
		s := flag.NewFlagSet("search", flag.ContinueOnError)
		s.SetOutput(io.Discard)
		if err := bindSearchFilterFlags(s, &tmp); err != nil {
			t.Fatal(err)
		}
		if err := s.Parse([]string{arg}); err == nil {
			t.Errorf("expected error for %q", arg)
		}
	}

	// Interleaved parsing via parseArgs and help output names valid kind and role values.
	var sf search.Filter
	var helpBuf bytes.Buffer
	sfs := flag.NewFlagSet("search", flag.ContinueOnError)
	sfs.SetOutput(&helpBuf)
	if err := BindFilterFlags(sfs, &sf); err != nil {
		t.Fatal(err)
	}
	if err := bindSearchFilterFlags(sfs, &sf); err != nil {
		t.Fatal(err)
	}
	words, err := parseArgs(sfs, []string{"--kind", "subagent", "alpha", "--role", "tool_result", "--tool", "Bash", "beta", "--session", "claude:abc"})
	if err != nil {
		t.Fatalf("parseArgs error = %v", err)
	}
	if !slices.Equal(words, []string{"alpha", "beta"}) {
		t.Errorf("words = %v, want [alpha beta]", words)
	}
	if sf.Kind != core.KindSubagent || sf.Role != core.RoleToolResult || sf.Tool != "Bash" || sf.Session != "claude:abc" {
		t.Errorf("got filter %+v", sf)
	}
	sfs.Usage()
	helpText := helpBuf.String()
	for _, want := range []string{"-folder", "filter by folder name or path", "search all folders", "conversation", "job", "subagent", "user", "assistant", "tool_call", "tool_result", "harness", "-tool", "-session"} {
		if !strings.Contains(helpText, want) {
			t.Errorf("search help missing %q:\n%s", want, helpText)
		}
	}
	if strings.Contains(strings.ToLower(helpText), "room") {
		t.Errorf("help text mentions room:\n%s", helpText)
	}
}
