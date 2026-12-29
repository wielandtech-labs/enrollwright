-- The password that each student gets in a plan, so that a run that is resumed
-- uses the same one. Another plan can use it too.
CREATE TABLE plan_passwords (
    plan_id        INTEGER NOT NULL REFERENCES plans (id),
    student_number TEXT NOT NULL,
    password_id    INTEGER NOT NULL REFERENCES one_time_secrets (id) ON DELETE CASCADE,
    PRIMARY KEY (plan_id, student_number)
) STRICT;

CREATE INDEX plan_passwords_password ON plan_passwords (password_id);

-- The accounts that were given a password, for the printed sheets.
CREATE TABLE password_uses (
    password_id INTEGER NOT NULL REFERENCES one_time_secrets (id) ON DELETE CASCADE,
    connector   TEXT NOT NULL,
    username    TEXT NOT NULL,
    email       TEXT NOT NULL,
    PRIMARY KEY (password_id, connector)
) STRICT;

-- The year that the school year ends in, if a person had to say so. The code in
-- mac covers it.
ALTER TABLE plans ADD COLUMN school_year INTEGER NOT NULL DEFAULT 0;
