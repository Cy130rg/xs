package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"xs/internal/cmd"
)

type command struct {
	name string
	help string
	run  func(ctx context.Context, io cmd.IO, args []string) int
}

var commands = []command{
	{name: "search", help: "Find words in past sessions; the word search can stay out", run: cmd.Search},
	{name: "recent", help: "List the latest sessions", run: cmd.Recent},
	{name: "show", help: "Open a hit or a whole session", run: cmd.Show},
	{name: "collect", help: "Copy what is new right now", run: cmd.Collect},
	{name: "rebuild", help: "Make the search index again, if it is damaged", run: cmd.Rebuild},
	{name: "forget", help: "Erase a session or a folder's sessions from xs", run: cmd.Forget},
	{name: "leave-out", help: "Keep a folder's sessions out of xs", run: cmd.LeaveOut},
	{name: "scrub", help: "Take known kinds of passwords and keys out of a text", run: cmd.Scrub},
	{name: "check", help: "Say what is wrong in a session-format file", run: cmd.Check},
	{name: "source", help: "List or add the folders xs collects from", run: cmd.Source},
	{name: "where", help: "Show the program, the settings and the data folder", run: cmd.Where},
	{name: "version", help: "Show the version", run: cmd.Version},
	{name: "setup", help: "Collect for the first time and install the timer", run: cmd.Setup},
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
	_, _ = fmt.Fprint(w, cmd.TopHelp+"\n")
	_, _ = fmt.Fprintln(w, "Commands:")
	for _, c := range commands {
		_, _ = fmt.Fprintf(w, "  %-11s %s\n", c.name, c.help)
	}
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprint(w, cmd.TopFlags)
}

func run(ctx context.Context, streams cmd.IO, args []string) int {
	if len(args) == 0 {
		if !cmd.OfferSetup(ctx, streams) {
			return cmd.ExitFail
		}
		writeUsage(streams.Err)
		return cmd.ExitUsage
	}
	if args[0] == "help" && len(args) > 1 {
		// Only the name goes on: with more, xs help forget ID would erase.
		if c, rest, ok := pickCommand(args[1:]); ok {
			if len(rest) == 0 || c.name == "source" {
				return c.run(ctx, streams, []string{"--help"})
			}
			_, _ = fmt.Fprintf(streams.Err, "help: give only the command: xs help %s\n", c.name)
			return cmd.ExitUsage
		}
		_, _ = fmt.Fprintf(streams.Err, "help: no command %q; xs help lists them all\nTo search for the word \"help\": xs search help ...\n", strings.Join(args[1:], " "))
		return cmd.ExitUsage
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		writeUsage(streams.Out)
		return cmd.ExitOK
	}
	c, rest, _ := pickCommand(args)
	return c.run(ctx, streams, rest)
}
