//go:build !linux && !darwin

package ask

import "os"

func flushTerminal(*os.File) {}
