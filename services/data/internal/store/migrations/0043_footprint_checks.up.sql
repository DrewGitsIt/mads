-- The T3 job's cached content checks on Footprint passive cleanup (docs/
-- FOOTPRINT-DESIGN.md, P8): one row per piece of work, holding the name
-- FastModel gave it and, for an "is it already in main?" card, the answer
-- and its one line of evidence. The two have different lifetimes, and the
-- caller compares them (the row never expires): the name holds while
-- tips_hash (a hash of the sorted member branch -> tip map) matches the work
-- as it is now, whatever central does; the answer and evidence hold only
-- while tips_hash AND central_sha both match. central_sha is the answer's
-- key alone. answer is '' for a name-only check.
CREATE TABLE footprint_checks (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    repo        TEXT NOT NULL,
    bag_key     TEXT NOT NULL,
    tips_hash   TEXT NOT NULL,
    central_sha TEXT NOT NULL,
    name        TEXT NOT NULL DEFAULT '',
    answer      TEXT NOT NULL DEFAULT '',
    evidence    TEXT NOT NULL DEFAULT '',
    checked_at  TEXT NOT NULL,
    model       TEXT NOT NULL DEFAULT '',
    UNIQUE (repo, bag_key)
);
