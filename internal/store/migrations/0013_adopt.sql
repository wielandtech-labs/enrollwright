-- The finished scans for accounts that exist but are not linked to a student.
CREATE TABLE adopt_scans (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    finished_at TEXT NOT NULL,
    person      TEXT NOT NULL,
    school_year INTEGER NOT NULL -- the year it ends in; zero if it was not known
) STRICT;

-- The targets that a finished scan has read. No account is created in any other.
CREATE TABLE adopt_targets (
    connector TEXT PRIMARY KEY, -- the name that the connector gives its target
    target    TEXT NOT NULL,    -- its name in the settings
    scan_id   INTEGER NOT NULL REFERENCES adopt_scans (id)
) STRICT;

-- What the latest scan found, to check the file that comes back.
CREATE TABLE adopt_rows (
    scan_id        INTEGER NOT NULL REFERENCES adopt_scans (id),
    position       INTEGER NOT NULL,
    target         TEXT NOT NULL,
    connector      TEXT NOT NULL,
    target_id      TEXT NOT NULL CHECK (target_id <> ''),
    student_number TEXT NOT NULL, -- empty if no student fits
    result         TEXT NOT NULL,
    cells          TEXT NOT NULL, -- a hash of the row, without the accept column
    account        TEXT NOT NULL, -- a hash of what the row says about the account
    PRIMARY KEY (scan_id, position)
) STRICT;

-- The accounts that a person said do not belong to a student.
CREATE TABLE adopt_rejections (
    connector      TEXT NOT NULL,
    target_id      TEXT NOT NULL CHECK (target_id <> ''),
    student_number TEXT NOT NULL CHECK (student_number <> ''),
    person         TEXT NOT NULL,
    at             TEXT NOT NULL,
    PRIMARY KEY (connector, target_id, student_number)
) STRICT;
