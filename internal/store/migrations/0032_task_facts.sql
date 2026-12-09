-- Task facts per history tool call, so a session's tasks and redos (internal/sessrec SplitTasks) can be read back
-- from the database once the log text is gone. Hashes and flags only (PRINCIPLES.md rule 7):
--   edit_key    hash of the edited file's path, salted with the session key so the same path hashes differently
--               in every session (redos are only ever compared within one session); NULL when the call named no
--               edit path, or the row was written before this migration
--   git_commit  1 when the call's command line runs `git commit`, 0 when it does not; NULL when no command text
--               was seen (not a Bash call, or a parser that keeps none)
ALTER TABLE history_tool_calls ADD COLUMN edit_key   TEXT;
ALTER TABLE history_tool_calls ADD COLUMN git_commit INTEGER;
