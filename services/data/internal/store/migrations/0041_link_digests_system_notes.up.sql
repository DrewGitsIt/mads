-- System notes (docs/FOOTPRINT-DESIGN.md, "Notes from cleanup"): held updates
-- from a system sender (mads-system-*) that belong to a recipient session
-- rather than to a link. A system row has link_id NULL, recipient_session_id
-- set, source = the sender's name, deferred = 1. Link rows keep link_id and
-- have recipient_session_id = '' and source = ''.
--
-- link_id was NOT NULL and SQLite can't drop that in place, so the table is
-- rebuilt. Row ids are kept (Undo and drains name rows by id), and so is the
-- AUTOINCREMENT high-water mark.
CREATE TABLE link_digests_new (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  link_id TEXT,
  text TEXT NOT NULL,
  from_turn INTEGER NOT NULL DEFAULT 0,
  to_turn INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  deferred INTEGER NOT NULL DEFAULT 0,
  noop INTEGER NOT NULL DEFAULT 0,
  attribution TEXT NOT NULL DEFAULT '',
  discarded_at TEXT NOT NULL DEFAULT '',
  from_seq INTEGER NOT NULL DEFAULT 0,
  to_seq INTEGER NOT NULL DEFAULT 0,
  recipient_session_id TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT ''
);
INSERT INTO link_digests_new
  (id, link_id, text, from_turn, to_turn, created_at, deferred, noop, attribution, discarded_at, from_seq, to_seq)
SELECT id, link_id, text, from_turn, to_turn, created_at, deferred, noop, attribution, discarded_at, from_seq, to_seq
FROM link_digests;
DELETE FROM sqlite_sequence WHERE name = 'link_digests_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'link_digests_new', seq FROM sqlite_sequence WHERE name = 'link_digests';
DROP TABLE link_digests;
ALTER TABLE link_digests_new RENAME TO link_digests;
CREATE INDEX idx_link_digests_link ON link_digests (link_id, id);
CREATE INDEX idx_link_digests_recipient ON link_digests (recipient_session_id, id);
