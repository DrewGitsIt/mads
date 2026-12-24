-- Rows whose session was deleted (NULL session_id) cannot satisfy NOT NULL
-- and are dropped, which is what the old CASCADE would have done.
CREATE TABLE commits_old (
    hash       TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    task_id    TEXT,
    repo       TEXT NOT NULL DEFAULT '',
    message    TEXT NOT NULL,
    author     TEXT NOT NULL DEFAULT '',
    linked_via TEXT NOT NULL DEFAULT '',
    orphan     INTEGER NOT NULL DEFAULT 0,
    timestamp  TEXT NOT NULL
);

INSERT INTO commits_old (hash, session_id, task_id, repo, message, author, linked_via, orphan, timestamp)
SELECT hash, session_id, task_id, repo, message, author, linked_via, orphan, timestamp
FROM commits WHERE session_id IS NOT NULL;

DROP TABLE commits;
ALTER TABLE commits_old RENAME TO commits;

CREATE INDEX idx_commits_session ON commits (session_id);
CREATE INDEX idx_commits_task ON commits (task_id);
