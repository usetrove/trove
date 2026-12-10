-- Per-call results and rollbacks are kept per prompt label (internal/routine PromptLabel: confirm, run_tests,
-- question, fix, refactor, explore or other; a fixed word, never prompt text, PRINCIPLES.md rule 7).
--   hook_events.label       the label of the prompt the call belonged to; NULL when the session has none
--   guardrail_events.label  set when a rollback switches an optimizer off for that label only; NULL for a rollback
--                           that switches it off everywhere
ALTER TABLE hook_events ADD COLUMN label TEXT;
ALTER TABLE guardrail_events ADD COLUMN label TEXT;
