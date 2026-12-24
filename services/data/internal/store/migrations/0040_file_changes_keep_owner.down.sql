-- Rows whose session was deleted (NULL session_id) cannot satisfy NOT NULL
-- and are dropped, which is what the old CASCADE would have done.
CREATE TABLE file_changes_old (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    task_id    TEXT,
    repo       TEXT NOT NULL DEFAULT '',
    path       TEXT NOT NULL,
    change     TEXT NOT NULL,
    origin     TEXT NOT NULL,
    attributed INTEGER NOT NULL,
    actor      TEXT NOT NULL DEFAULT '',
    timestamp  TEXT NOT NULL
);

INSERT INTO file_changes_old (id, session_id, task_id, repo, path, change, origin, attributed, actor, timestamp)
SELECT id, session_id, task_id, repo, path, change, origin, attributed, actor, timestamp
FROM file_changes WHERE session_id IS NOT NULL;

DROP TABLE file_changes;
ALTER TABLE file_changes_old RENAME TO file_changes;

CREATE INDEX idx_file_changes_session ON file_changes (session_id, id);
CREATE INDEX idx_file_changes_task ON file_changes (task_id);
CREATE INDEX idx_file_changes_path ON file_changes (path);
