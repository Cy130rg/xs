# 003: Single Command-Level Lock

## Decision

`internal/lock.Take` is called only by top-level command handlers. Every
lower-level function that mutates raw storage or the search index takes a
`*lock.Held` argument and never acquires the lock itself.

## Why

Commands such as `collect` compose operations like copy, pack, and rescrub.
Passing `*lock.Held` explicitly makes the locking boundary visible in function
signatures and prevents deadlocks from recursive locking.
