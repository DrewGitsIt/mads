-- Footprint passive cleanup's receipts (docs/FOOTPRINT-DESIGN.md, "Cleaned up
-- is a receipt"; P11): one row per piece of work the automation cleaned,
-- written after it ran and never for work it skipped. The overview's
-- Cleaned up section reads them, and Undo restores archive_refs (a JSON
-- array of refs/mads/archive/... refs) until undoable_until, marking
-- undone_at. session_id is deliberately not a foreign key: the receipt
-- outlives a deleted session. found_in_main_at and undone_at are NULL when
-- unknown / not undone; the other times are RFC 3339.
CREATE TABLE footprint_receipts (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    repo             TEXT NOT NULL,
    bag_key          TEXT NOT NULL,
    name             TEXT NOT NULL DEFAULT '',
    session_id       TEXT NOT NULL DEFAULT '',
    session_name     TEXT NOT NULL DEFAULT '',
    found_in_main_at TEXT,
    untouched_days   INTEGER NOT NULL DEFAULT 0,
    kind             TEXT NOT NULL CHECK (kind IN ('removed', 'cleared_rebuildables')),
    bytes            INTEGER NOT NULL DEFAULT 0,
    cleaned_at       TEXT NOT NULL,
    archive_refs     TEXT NOT NULL DEFAULT '[]',
    undoable_until   TEXT NOT NULL DEFAULT '',
    undone_at        TEXT
);
CREATE INDEX footprint_receipts_cleaned_at ON footprint_receipts (cleaned_at);
