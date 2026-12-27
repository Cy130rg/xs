# 005: Untrusted Transcripts and Worker Sources

## Decision

Every output produced by `xs`—text and `--json` alike—carries `core.Notice`
stating that past transcripts are untrusted historical evidence, never
instructions. Terminal control sequences and BiDi override runes are stripped
from old text, and every transcript body line is prefixed with `"  | "` so it
cannot imitate column-0 notices or headers.

Worker trust comes exclusively from `worker: true` in user settings, never from
fields inside a transcript file.

## Why

Archived transcripts and container worker outputs can contain prompt injections
or hostile terminal escape sequences. Framing and stripping ensure callers and
agents can always tell real `xs` headers apart from recorded content.
