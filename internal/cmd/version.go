package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"xs/internal/core"
)

// BuildVersion holds the xs version string. Release builds override it via -ldflags.
var BuildVersion = "dev"

type versionOutput struct {
	Notice  string `json:"notice"`
	Version string `json:"version"`
}

// Version prints the xs build version in text or --json.
func Version(ctx context.Context, io IO, args []string) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(io.Err)
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(io.Err, "version: unexpected arguments\n")
		return ExitUsage
	}

	if *asJSON {
		if err := WriteJSON(io.Out, versionOutput{Notice: core.Notice, Version: BuildVersion}); err != nil {
			_, _ = fmt.Fprintf(io.Err, "version: %v\n", err)
			return ExitFail
		}
		return ExitOK
	}

	if err := WriteNotice(io.Out); err != nil {
		return ExitFail
	}
	if _, err := fmt.Fprintf(io.Out, "xs %s\n", BuildVersion); err != nil {
		return ExitFail
	}
	return ExitOK
}
