-- Password resets by staff. Only the newest one of a student counts. An older one
-- is there only while it isn't known yet whether the new one worked. The password
-- is kept, encrypted, only until every account has it. Backups leave it out.
CREATE TABLE password_resets (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    student_number TEXT NOT NULL,
    person         TEXT NOT NULL,
    at             TEXT NOT NULL,
    ciphertext     BLOB,
    expires_at     TEXT NOT NULL
) STRICT;

CREATE INDEX password_resets_student ON password_resets (student_number);

-- The accounts that a reset is for, in the order that they are written.
CREATE TABLE password_reset_accounts (
    reset_id  INTEGER NOT NULL REFERENCES password_resets (id) ON DELETE CASCADE,
    position  INTEGER NOT NULL,
    target    TEXT NOT NULL,
    connector TEXT NOT NULL,
    target_id TEXT NOT NULL,
    done      INTEGER NOT NULL DEFAULT 0 CHECK (done IN (0, 1)),
    version   TEXT NOT NULL DEFAULT '', -- of the account, just after its password was set
    PRIMARY KEY (reset_id, position)
) STRICT;
