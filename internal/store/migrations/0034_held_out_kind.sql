-- A hook that is on holds out about 10% of the calls it would act on, chosen per call by a hash (internal/hooks
-- HeldOut; PRINCIPLES.md rule 6). hook_events.kind gains one value:
--   held_out  the hook would have acted on this call but ran in shadow (bytes, tokens = what it would have removed)
-- Only the timestamp, the hashed session key, the optimizer name, this word and the sizes are stored.
-- SQLite cannot change a CHECK constraint in place, so the table is rebuilt, as in 0012, 0018, 0027, 0028, 0030 and
-- 0033.
CREATE TABLE hook_events_new (
    id          INTEGER PRIMARY KEY,
    ts          INTEGER NOT NULL,
    session_key TEXT    NOT NULL,
    hook        TEXT    NOT NULL,
    kind        TEXT    NOT NULL CHECK (kind IN ('blocked', 'would_block', 'advised', 'would_advise', 'reread_anyway', 'rewritten', 'would_rewrite', 'reissued', 'fetched_back', 'extra_read', 'adopted', 'overridden', 'cleared', 'steered', 'would_steer', 'reprompted', 'turn_end',
        'checkpointed', 'restored', 'pointed', 'would_restore', 'reread_unchanged', 'repeat_failure', 'recovered',
        'switched_on', 'held_out')),
    bytes       INTEGER NOT NULL DEFAULT 0,
    tokens      INTEGER NOT NULL DEFAULT 0
);
INSERT INTO hook_events_new (id, ts, session_key, hook, kind, bytes, tokens)
    SELECT id, ts, session_key, hook, kind, bytes, tokens FROM hook_events;
DROP TABLE hook_events;
ALTER TABLE hook_events_new RENAME TO hook_events;
CREATE INDEX hook_events_session ON hook_events (session_key);
CREATE INDEX hook_events_hook_ts ON hook_events (hook, ts);
