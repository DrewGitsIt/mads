-- "Ask the session" on Footprint passive cleanup (docs/FOOTPRINT-DESIGN.md,
-- P10): one row per piece of work that was asked about, replaced by a newer
-- ask. status is waiting | replied | unclear | no_reply | failed. turn_seq
-- is the event log's head when the question was sent: the asked session's
-- first session.turn_ended after it is the reply turn. asked_at names the
-- ask (a resolve must match it), and a waiting row older than 30 minutes
-- is read as no_reply whether or not anything swept it.
CREATE TABLE footprint_asks (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    repo         TEXT NOT NULL,
    bag_key      TEXT NOT NULL,
    session_id   TEXT NOT NULL,
    work         TEXT NOT NULL DEFAULT '',
    asked_at     TEXT NOT NULL,
    status       TEXT NOT NULL,
    reply_answer TEXT NOT NULL DEFAULT '',
    reply_text   TEXT NOT NULL DEFAULT '',
    reason       TEXT NOT NULL DEFAULT '',
    turn_seq     INTEGER NOT NULL DEFAULT 0,
    UNIQUE (repo, bag_key)
);
CREATE INDEX footprint_asks_session ON footprint_asks (session_id, status);
