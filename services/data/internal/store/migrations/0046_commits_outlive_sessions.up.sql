-- Footprint P12: commit records outlive their session, like the touch
-- ledger (0040). session_id becomes nullable with ON DELETE SET NULL and
-- session_name keeps who recorded the commit, so a branch whose tip commit
-- was recorded by a since-deleted session can still be traced. SQLite can't
-- alter a foreign key in place, so rebuild. Nothing references commits.
CREATE TABLE commits_new (
    hash         TEXT PRIMARY KEY,
    session_id   TEXT REFERENCES sessions (id) ON DELETE SET NULL,
    session_name TEXT NOT NULL DEFAULT '',
    task_id      TEXT,
    repo         TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL,
    author       TEXT NOT NULL DEFAULT '',
    linked_via   TEXT NOT NULL DEFAULT '',
    orphan       INTEGER NOT NULL DEFAULT 0,
    timestamp    TEXT NOT NULL
);

INSERT INTO commits_new
    (hash, session_id, session_name, task_id, repo, message, author, linked_via, orphan, timestamp)
SELECT c.hash, c.session_id,
       COALESCE((SELECT json_extract(se.data, '$.name') FROM sessions se WHERE se.id = c.session_id), ''),
       c.task_id, c.repo, c.message, c.author, c.linked_via, c.orphan, c.timestamp
FROM commits c;

DROP TABLE commits;
ALTER TABLE commits_new RENAME TO commits;

CREATE INDEX idx_commits_session ON commits (session_id);
CREATE INDEX idx_commits_task ON commits (task_id);
