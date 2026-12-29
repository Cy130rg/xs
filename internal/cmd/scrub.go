package cmd

import (
	"context"
	"fmt"
	"io"
	"os"

	"xs/internal/config"
	"xs/internal/scrub"
)

const maxScrubInput = 64 << 20

// Scrub reads all of standard input and writes it to standard output after
// applying scrub.Known, scrub.Secrets (using secret_files from settings.json),
// and scrub.Guess in order. It requires settings.json to exist as a regular
// file, opens no index, takes no lock, writes no file, and prints no notice.
func Scrub(ctx context.Context, streams IO, args []string) int {
	if helpAsked(args) {
		return writeHelp(streams.Out, "scrub", nil)
	}
	if len(args) != 0 {
		_, _ = fmt.Fprintln(streams.Err, "Usage: xs scrub")
		return ExitUsage
	}
	fail := func(msg string) int {
		_, _ = fmt.Fprintln(streams.Err, SanitizeLine("scrub: "+msg))
		return ExitFail
	}
	if err := ctx.Err(); err != nil {
		return fail(err.Error())
	}
	defaults, paths, err := config.Defaults()
	if err != nil {
		return fail(err.Error())
	}
	settingsPath := config.SettingsFile(paths.Settings)
	fi, err := os.Stat(settingsPath)
	if err != nil {
		return fail(fmt.Sprintf("read settings %s: %v", settingsPath, err))
	}
	if !fi.Mode().IsRegular() {
		return fail(fmt.Sprintf("read settings %s: not a regular file", settingsPath))
	}
	cfg, err := config.LoadFile(ctx, settingsPath, defaults)
	if err != nil {
		return fail(err.Error())
	}
	secrets, err := scrub.LoadSecrets(ctx, cfg.SecretFiles)
	if err != nil {
		return fail(err.Error())
	}
	if streams.In == nil || streams.Out == nil {
		return fail("standard input or output is unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(streams.In, maxScrubInput+1))
	if err != nil {
		return fail(fmt.Sprintf("read input: %v", err))
	}
	if len(data) > maxScrubInput {
		return fail("input exceeds 64 MiB limit")
	}
	if err := ctx.Err(); err != nil {
		return fail(err.Error())
	}
	b, err := scrub.Known(data)
	if err == nil {
		b, err = scrub.Secrets(b, secrets)
	}
	var out string
	if err == nil {
		out, err = scrub.Guess(string(b))
	}
	if err != nil {
		return fail(err.Error())
	}
	if err := ctx.Err(); err != nil {
		return fail(err.Error())
	}
	if _, err := io.WriteString(streams.Out, out); err != nil {
		return fail(fmt.Sprintf("write output: %v", err))
	}
	return ExitOK
}
