-- The user's "Keep" decisions on Footprint passive cleanup (docs/
-- FOOTPRINT-DESIGN.md, "Answered by Drew (revision 2)"). One row per piece
-- of work: bag_key is the bag's root branch name, tips the JSON map of
-- every member branch to its tip sha when Keep was decided. A Keep holds
-- until a member tip changes (or a member joins or leaves), which the
-- caller works out by comparing tips; the row itself never expires.
CREATE TABLE footprint_keeps (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    repo       TEXT NOT NULL,
    bag_key    TEXT NOT NULL,
    tips       TEXT NOT NULL,
    decided_at TEXT NOT NULL,
    decided_by TEXT NOT NULL DEFAULT '',
    UNIQUE (repo, bag_key)
);
