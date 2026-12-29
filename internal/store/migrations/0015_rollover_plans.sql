-- The year of the rollover that a plan is for, or zero for every other plan, and
-- the grades that get new passwords, such as "9,10". The code in mac covers both.
ALTER TABLE plans ADD COLUMN rollover_year INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN reset_grades TEXT NOT NULL DEFAULT '';

-- The school before the summer. Empty if it was not saved yet.
ALTER TABLE rollover_grades ADD COLUMN school_code TEXT NOT NULL DEFAULT '';

-- The graduation year of each student for whom the SIS gives none. It stays the
-- same if a student is retained.
CREATE TABLE graduation_years (
    student_number TEXT PRIMARY KEY CHECK (student_number <> ''),
    grad_year      INTEGER NOT NULL,
    -- The grade that the year was last compared with, and the year in which that
    -- school year ends, or zero if it was not known.
    grade          TEXT NOT NULL,
    school_year    INTEGER NOT NULL
) STRICT;
