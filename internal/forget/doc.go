// Package forget erases sessions from every form in xs's data folder (plain
// copies, .zst packs, leftover temp files, side files, state files, extra index
// files, and the index) and records forgotten IDs so they are never collected
// again.
//
// This package must never store transcript text or secrets in the forgotten
// list (IDs only), leave any copy behind, import internal/leaveout, or acquire
// the command lock itself.
package forget
