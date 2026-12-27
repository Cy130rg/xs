//go:build darwin

package timer

// System returns the default Timer for macOS.
func System() Timer { return NewLaunchd() }
