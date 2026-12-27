package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"xs/internal/config"
	"xs/internal/core"
)

type whereOutput struct {
	Notice   string `json:"notice"`
	Program  string `json:"program"`
	Settings string `json:"settings"`
	Data     string `json:"data"`
}

// Where prints xs's program, settings, and data directories in text or --json.
func Where(ctx context.Context, io IO, args []string) int {
	fs := flag.NewFlagSet("where", flag.ContinueOnError)
	fs.SetOutput(io.Err)
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(io.Err, "where: unexpected arguments\n")
		return ExitUsage
	}

	_, paths, err := config.Load(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(io.Err, "where: %v\n", err)
		return ExitFail
	}

	if *asJSON {
		out := whereOutput{
			Notice:   core.Notice,
			Program:  paths.Program,
			Settings: paths.Settings,
			Data:     paths.Data,
		}
		if err := WriteJSON(io.Out, out); err != nil {
			_, _ = fmt.Fprintf(io.Err, "where: %v\n", err)
			return ExitFail
		}
		return ExitOK
	}

	if err := WriteNotice(io.Out); err != nil {
		return ExitFail
	}
	if _, err := fmt.Fprintf(io.Out, "program: %s\nsettings: %s\ndata: %s\n", paths.Program, paths.Settings, paths.Data); err != nil {
		return ExitFail
	}
	return ExitOK
}
