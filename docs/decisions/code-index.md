# Decision: a local code index (rule 7 exception)

Status: DECIDED 2026-12-14 by the project owner. Nothing is built yet (plan Phase 8, technique C32).

## The question
Rule 7 lets Trove store token counts, sizes, hashes, model names, timings and outcome signals. A symbol index for
large repos needs file paths and symbol names on disk, which is code-derived data, more than metadata.

## Decisions
1. **A third rule 7 exception** (added to [PRINCIPLES.md](../../PRINCIPLES.md)): the opt-in local code index. For
   repos the user enables it on, it stores file paths, symbol names, kinds, line ranges and one-line signatures,
   never file content, in a separate file under `~/.trove/index` (permissions 0600, size-capped, removed after a
   period unused and by a clear command). Nothing from it goes into the main database, logs or reports, or off the
   machine; measurement uses only counts and sizes.
   - Rejected: names and line ranges only (no signatures); no stored index (rebuilt in memory every session).
2. **Parser:** tree-sitter grammars compiled to WebAssembly and run in a pure-Go runtime, so release builds keep
   `CGO_ENABLED=0`.
   - Rejected: cgo bindings (changes the cross-platform build and release setup); extending the pure-Go outline
     code (less accurate on nested and multi-line code).

## What still applies
Rule 6: it starts in shadow and is turned on only for repos where a benchmark says it pays, with rollback
guardrails. Rule 15: its tool definitions and results are charged. Rule 13: ideas from public descriptions only.
