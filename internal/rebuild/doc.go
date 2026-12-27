// Package rebuild constructs a fresh search index beside the existing one from
// xs's own raw copies while skipping forgotten and left-out sessions. It sits
// in its own package because it asks forget for the forgotten list while forget
// depends on index.
//
// This package must never delete or corrupt the active index before the new
// file is complete, reintroduce forgotten or left-out sessions, or acquire the
// command lock itself.
package rebuild
