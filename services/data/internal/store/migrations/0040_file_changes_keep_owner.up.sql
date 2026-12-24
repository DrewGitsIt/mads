-- Footprint P2: the touch ledger outlives its session. session_id becomes
-- nullable with ON DELETE SET NULL, and session_name keeps who the rows
-- belonged to. SQLite can't alter a foreign key in place, so rebuild.
-- Nothing references file_changes, so dropping it is safe with foreign keys
-- on (the runner applies each migration in a transaction, where
-- PRAGMA foreign_keys cannot be toggled).
CREATE TABLE file_changes_new (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   TEXT REFERENCES sessions (id) ON DELETE SET NULL,
    session_name TEXT NOT NULL DEFAULT '',
    task_id      TEXT,
    repo         TEXT NOT NULL DEFAULT '',
    path         TEXT NOT NULL,
    change       TEXT NOT NULL,
    origin       TEXT NOT NULL,
    attributed   INTEGER NOT NULL,
    actor        TEXT NOT NULL DEFAULT '',
    timestamp    TEXT NOT NULL
);

INSERT INTO file_changes_new
    (id, session_id, session_name, task_id, repo, path, change, origin, attributed, actor, timestamp)
SELECT fc.id, fc.session_id,
       COALESCE((SELECT json_extract(se.data, '$.name') FROM sessions se WHERE se.id = fc.session_id), ''),
       fc.task_id, fc.repo, fc.path, fc.change, fc.origin, fc.attributed, fc.actor, fc.timestamp
FROM file_changes fc;

DROP TABLE file_changes;
ALTER TABLE file_changes_new RENAME TO file_changes;

CREATE INDEX idx_file_changes_session ON file_changes (session_id, id);
CREATE INDEX idx_file_changes_task ON file_changes (task_id);
CREATE INDEX idx_file_changes_path ON file_changes (path);
