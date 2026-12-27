// Command release builds reproducible linux/amd64, linux/arm64, and
// darwin/arm64 release archives of xs, along with reproducible Debian packages
// (xs_X.Y.Z_amd64.deb and xs_X.Y.Z_arm64.deb) built from the same Linux
// binaries and listed after the archives in SHA256SUMS for manual verification
// and signing.
//
// It must never sign releases, hold or read signing keys, contact the network,
// publish build artifacts, invoke dpkg-deb or external packaging libraries, or
// put maintainer scripts, service units, or install.sh inside Debian packages.
// It refuses version strings that are not vX.Y.Z and Go toolchains that do not
// match the version directive in go.mod.
//
// Test it by copying the repository into two differently named temporary
// folders, building in each, and comparing every output byte for byte; by
// checking tar, gzip, and ar headers, Debian control fields, directory-before-
// file ordering, and matching Linux binary bytes between each archive and .deb;
// and by exercising signature verification and install.sh with throwaway keys
// and an isolated temporary home directory.
package main
