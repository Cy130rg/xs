# 007: Leave-Out Marker Name Is `.xs-leave-out`

## Decision

The built-in file name that marks a folder as left out is `.xs-leave-out`,
exported as `leaveout.MarkerName`. There is only one built-in marker name;
`leave_out_markers` in settings only adds extra names and cannot remove it.

A folder marked `.noscan` by an earlier build is left out only when
`leave_out_markers` contains `".noscan"` or the folder is already on the
left-out list (`left-out.json`).

## Why

`.noscan` did not identify `xs`, so the built-in name had to change before
external release—renaming it afterwards could expose folders people had already
marked. Keeping a single built-in name avoids carrying a permanent legacy
alias, while `leave_out_markers` and `left-out.json` cover existing setups.
