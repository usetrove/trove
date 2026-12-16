-- model_router's mode, pinned at session start with route_to (plan Phase 7.4), so a gateway restart mid-session keeps
-- the same mode: 'tool_turns' or 'task_breaks'; '' in older pins, which ran tool turns (the only mode then).
ALTER TABLE session_pins ADD COLUMN route_at TEXT NOT NULL DEFAULT '';
