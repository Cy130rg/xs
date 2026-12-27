// Package collect runs one pass over the sources: copy, index, pack, and rescrub
// when secrets or rules change. It never takes the lock itself, copies nothing
// before reading forget and leave-out lists, and emits no session ids or paths.
package collect
