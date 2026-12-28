-- One row for each year in which the SIS could move students up.
CREATE TABLE rollovers (
    year            INTEGER PRIMARY KEY,
    -- The import that the grades in rollover_grades are from. Null if there was
    -- none from the same school year.
    start_import_id INTEGER REFERENCES imports (id),
    state           TEXT NOT NULL DEFAULT '' CHECK (state IN ('', 'approved', 'applying', 'complete')),
    -- When the audit log got the event that the window was missed, or empty.
    missed_at       TEXT NOT NULL DEFAULT ''
) STRICT;

-- The grade of each active student before the summer. Only the latest year is kept.
CREATE TABLE rollover_grades (
    student_number TEXT PRIMARY KEY,
    grade          TEXT NOT NULL
) STRICT;

-- How each import since then compares. The same import has several rows if its
-- export came again unchanged. Only the latest year is kept.
CREATE TABLE rollover_checks (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    import_id  INTEGER NOT NULL REFERENCES imports (id),
    checked_at TEXT NOT NULL,
    students   INTEGER NOT NULL,
    moved_up   INTEGER NOT NULL
) STRICT;
