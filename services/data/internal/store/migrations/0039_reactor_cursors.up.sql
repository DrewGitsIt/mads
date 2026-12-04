-- Router reactions (docs/REACTIONS-DESIGN.md, "Markers"): each reader of the
-- event log keeps a "handled through" event seq per key, so a Router start
-- reconciles what is owed instead of replaying the whole log. A marker moves
-- when its effect is created (a digest row, a notice), never on delivery or
-- discard, and only by compare-and-set. reactor is digest | signal (key: a
-- link id) or folder_notice | synthesis (key: a session id).
CREATE TABLE reactor_cursors (
    reactor     TEXT NOT NULL,
    key         TEXT NOT NULL,
    through_seq INTEGER NOT NULL,
    updated_at  TEXT NOT NULL,
    PRIMARY KEY (reactor, key)
);

-- Source anchors: the turn_ended events a digest covers. from_turn and
-- to_turn stay as the display turn numbers.
ALTER TABLE link_digests ADD COLUMN from_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE link_digests ADD COLUMN to_seq INTEGER NOT NULL DEFAULT 0;

-- Nothing in history is owed after the upgrade: every existing link and
-- session starts at the head. Held and mailbox rows are left alone.
INSERT INTO reactor_cursors (reactor, key, through_seq, updated_at)
SELECT r.reactor, l.id, (SELECT COALESCE(MAX(seq), 0) FROM events), strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
FROM links l, (SELECT 'digest' AS reactor UNION ALL SELECT 'signal') r;

INSERT INTO reactor_cursors (reactor, key, through_seq, updated_at)
SELECT r.reactor, s.id, (SELECT COALESCE(MAX(seq), 0) FROM events), strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
FROM sessions s, (SELECT 'folder_notice' AS reactor UNION ALL SELECT 'synthesis') r;
