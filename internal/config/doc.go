// Package config resolves the three xs folders (program, settings, and data)
// and loads the JSON settings file with defaults for every field. Missing
// settings files return defaults, and unknown keys fail with an error naming
// the key.
//
// This package must never create files, mutate settings on disk, or embed
// machine-specific paths or third-party config libraries.
//
// Test config with `go test ./internal/config`. Tests use testkit.Env(t) to
// cover a missing file, a fully populated file, and rejection of unknown keys.
package config
