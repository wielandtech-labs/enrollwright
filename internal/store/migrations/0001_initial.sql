-- Never edit a migration that has been released. Add a new one instead.
--
-- Times are UTC text such as 2027-07-01T04:00:00.000Z, and dates are text such
-- as 2027-07-01, so both sort correctly.
--
-- The issue that first uses a table adds any further columns it needs.

CREATE TABLE imports (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    source        TEXT NOT NULL,
    file_hash     TEXT NOT NULL,
    imported_at   TEXT NOT NULL,
    student_count INTEGER NOT NULL,
    active_count  INTEGER NOT NULL
) STRICT;

-- One current row for each student ever imported. A student who is missing from
-- a later import keeps the row, with an older last_import_id.
CREATE TABLE students (
    student_number TEXT PRIMARY KEY CHECK (student_number <> ''),
    status         TEXT NOT NULL,
    first_name     TEXT NOT NULL,
    middle_name    TEXT NOT NULL,
    last_name      TEXT NOT NULL,
    preferred_name TEXT NOT NULL,
    grade          TEXT NOT NULL,
    school_code    TEXT NOT NULL,
    grad_year      INTEGER NOT NULL, -- zero if not known
    exit_date      TEXT,
    exit_reason    TEXT NOT NULL,
    extra          TEXT NOT NULL CHECK (json_valid(extra)),
    last_import_id INTEGER NOT NULL REFERENCES imports (id)
) STRICT;

CREATE INDEX students_last_import ON students (last_import_id);

-- Accounts as last seen in each target. Two accounts may carry the same student
-- number: that is a conflict to report, so it has to be possible to store it.
CREATE TABLE accounts (
    target         TEXT NOT NULL,
    target_id      TEXT NOT NULL,
    student_number TEXT, -- null if not linked
    username       TEXT NOT NULL,
    aliases        TEXT NOT NULL CHECK (json_valid(aliases)),
    email          TEXT NOT NULL,
    enabled        INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    placement      TEXT NOT NULL,
    groups         TEXT NOT NULL CHECK (json_valid(groups)),
    fields         TEXT NOT NULL CHECK (json_valid(fields)),
    privileged     INTEGER NOT NULL CHECK (privileged IN (0, 1)),
    read_only      INTEGER NOT NULL CHECK (read_only IN (0, 1)),
    version        TEXT NOT NULL,
    seen_at        TEXT NOT NULL,
    PRIMARY KEY (target, target_id)
) STRICT;

CREATE INDEX accounts_student ON accounts (student_number);

-- A username belongs to one student number, in every target, for good.
CREATE TABLE reserved_usernames (
    username       TEXT NOT NULL CHECK (username <> ''),
    username_key   TEXT NOT NULL, -- the username with letter case removed
    student_number TEXT NOT NULL CHECK (student_number <> ''),
    reserved_at    TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX reserved_usernames_key ON reserved_usernames (username_key);
-- Holds even if username_key was worked out wrongly, but only for A to Z.
CREATE UNIQUE INDEX reserved_usernames_nocase ON reserved_usernames (username COLLATE NOCASE);
CREATE INDEX reserved_usernames_student ON reserved_usernames (student_number);

CREATE TRIGGER reserved_usernames_no_update BEFORE UPDATE ON reserved_usernames
BEGIN
    SELECT RAISE(ABORT, 'a reserved username is never reassigned');
END;

CREATE TRIGGER reserved_usernames_no_delete BEFORE DELETE ON reserved_usernames
BEGIN
    SELECT RAISE(ABORT, 'a reserved username is never deleted');
END;

CREATE TABLE plans (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    created_at TEXT NOT NULL,
    state      TEXT NOT NULL,
    import_id  INTEGER REFERENCES imports (id)
) STRICT;

-- There is no password column. Passwords go only in one_time_secrets.
CREATE TABLE plan_changes (
    plan_id        INTEGER NOT NULL REFERENCES plans (id),
    position       INTEGER NOT NULL,
    change_id      TEXT NOT NULL,
    target         TEXT NOT NULL,
    kind           TEXT NOT NULL,
    student_number TEXT NOT NULL, -- empty for create_ou
    target_id      TEXT NOT NULL, -- empty for create and create_ou
    before_values  TEXT NOT NULL CHECK (json_valid(before_values)),
    after_values   TEXT NOT NULL CHECK (json_valid(after_values)),
    base_version   TEXT NOT NULL,
    reason         TEXT NOT NULL,
    PRIMARY KEY (plan_id, position),
    UNIQUE (plan_id, change_id)
) STRICT;

-- Changes that wait for a date, such as a graduate's disable.
CREATE TABLE pending_actions (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    student_number TEXT NOT NULL,
    kind           TEXT NOT NULL,
    due_on         TEXT NOT NULL,
    reason         TEXT NOT NULL,
    created_at     TEXT NOT NULL
) STRICT;

CREATE INDEX pending_actions_student ON pending_actions (student_number);

CREATE TABLE holds (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    student_number TEXT NOT NULL,
    reason         TEXT NOT NULL CHECK (reason <> ''),
    ends_on        TEXT NOT NULL CHECK (ends_on <> ''),
    created_at     TEXT NOT NULL
) STRICT;

CREATE INDEX holds_student ON holds (student_number);

CREATE TABLE audit_events (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    at             TEXT NOT NULL,
    plan_id        INTEGER REFERENCES plans (id),
    target         TEXT NOT NULL,
    student_number TEXT NOT NULL,
    kind           TEXT NOT NULL,
    reason         TEXT NOT NULL,
    approver       TEXT NOT NULL,
    result         TEXT NOT NULL
) STRICT;

CREATE INDEX audit_events_student ON audit_events (student_number);

CREATE TRIGGER audit_events_no_update BEFORE UPDATE ON audit_events
BEGIN
    SELECT RAISE(ABORT, 'an audit event is never changed');
END;

CREATE TRIGGER audit_events_no_delete BEFORE DELETE ON audit_events
BEGIN
    SELECT RAISE(ABORT, 'an audit event is never deleted');
END;

-- First passwords, encrypted before they get here. Backups leave them out.
CREATE TABLE one_time_secrets (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    student_number TEXT NOT NULL,
    ciphertext     BLOB NOT NULL,
    created_at     TEXT NOT NULL,
    expires_at     TEXT NOT NULL
) STRICT;

CREATE INDEX one_time_secrets_student ON one_time_secrets (student_number);
