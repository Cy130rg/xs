package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"xs/internal/cmd"
)

type command struct {
	name string
	help string
	run  func(ctx context.Context, io cmd.IO, args []string) int
}

var commands = []command{
	{name: "search", help: "Search indexed sessions", run: cmd.Search},
	{name: "recent", help: "List recent sessions", run: cmd.Recent},
	{name: "show", help: "Show a session by ID or prefix", run: cmd.Show},
	{name: "collect", help: "Copy, scrub, index, and pack new sessions", run: cmd.Collect},
	{name: "rebuild", help: "Rebuild the index from raw copies", run: cmd.Rebuild},
	{name: "forget", help: "Erase sessions from raw storage and the index", run: cmd.Forget},
	{name: "leave-out", help: "Exclude or include folders", run: cmd.LeaveOut},
	{name: "scrub", help: "Read standard input and print it without secrets", run: cmd.Scrub},
	{name: "where", help: "Print program, settings, and data folders", run: cmd.Where},
	{name: "version", help: "Print the xs version", run: cmd.Version},
	{name: "setup", help: "Set up xs and run the first collection", run: cmd.Setup},
}

func main() {
	os.Exit(run(context.Background(), cmd.IO{
		In:  os.Stdin,
		Out: os.Stdout,
		Err: os.Stderr,
	}, os.Args[1:]))
}

func pickCommand(args []string) (command, []string, bool) {
	first := args[0]
	for _, c := range commands {
		if c.name == first {
			return c, args[1:], true
		}
	}
	return commands[0], args, false
}

func writeUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage: xs <command> [args]")
	_, _ = fmt.Fprintln(w, "       xs [search flags] [WORDS]")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Commands:")
	for _, c := range commands {
		_, _ = fmt.Fprintf(w, "  %-11s %s\n", c.name, c.help)
	}
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Search also runs without words when given --role, --tool, --session, --since, or --until.")
}

func run(ctx context.Context, streams cmd.IO, args []string) int {
	if len(args) == 0 {
		writeUsage(streams.Err)
		return cmd.ExitUsage
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		writeUsage(streams.Out)
		return cmd.ExitOK
	}
	c, rest, _ := pickCommand(args)
	return c.run(ctx, streams, rest)
}
