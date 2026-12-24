-- System rows have no link to belong to; they are dropped.
CREATE TABLE link_digests_old (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  link_id TEXT NOT NULL,
  text TEXT NOT NULL,
  from_turn INTEGER NOT NULL DEFAULT 0,
  to_turn INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  deferred INTEGER NOT NULL DEFAULT 0,
  noop INTEGER NOT NULL DEFAULT 0,
  attribution TEXT NOT NULL DEFAULT '',
  discarded_at TEXT NOT NULL DEFAULT '',
  from_seq INTEGER NOT NULL DEFAULT 0,
  to_seq INTEGER NOT NULL DEFAULT 0
);
INSERT INTO link_digests_old
  (id, link_id, text, from_turn, to_turn, created_at, deferred, noop, attribution, discarded_at, from_seq, to_seq)
SELECT id, link_id, text, from_turn, to_turn, created_at, deferred, noop, attribution, discarded_at, from_seq, to_seq
FROM link_digests WHERE link_id IS NOT NULL;
DELETE FROM sqlite_sequence WHERE name = 'link_digests_old';
INSERT INTO sqlite_sequence (name, seq) SELECT 'link_digests_old', seq FROM sqlite_sequence WHERE name = 'link_digests';
DROP TABLE link_digests;
ALTER TABLE link_digests_old RENAME TO link_digests;
CREATE INDEX idx_link_digests_link ON link_digests (link_id, id);
