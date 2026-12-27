// Command release builds reproducible linux/amd64 and linux/arm64 release
// archives of xs along with SHA256SUMS for manual verification and signing.
//
// It must never sign releases, hold or read signing keys, contact the network,
// or publish build artifacts. It refuses version strings that are not vX.Y.Z
// and Go toolchains that do not match the version directive in go.mod.
//
// Test it by copying the repository into two differently named temporary
// folders, building in each, and comparing every output byte for byte; by
// checking tar and gzip headers and the compiled binary's version output; and
// by exercising signature verification and install.sh with throwaway keys and
// an isolated temporary home directory.
package main
