// Package raw manages xs's private copies of session transcripts, their
// per-session read/copy progress files under state/, and zstd compression and
// decompression for quiet sessions.
//
// This package is the only package permitted to import
// github.com/klauspost/compress. Mutating functions accept a *lock.Held proof
// and must never acquire the lock themselves, delete a plain copy before a
// packed copy is verified, or call os file-creation functions directly.
package raw
