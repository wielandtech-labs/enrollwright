-- What the last run or preview could not decide. A run with nothing to change
-- saves no plan, so the dashboard reads this. Nothing is decided by it.
CREATE TABLE latest_review (
    position       INTEGER PRIMARY KEY,
    student_number TEXT NOT NULL, -- empty if it is about no student
    kind           TEXT NOT NULL,
    detail         TEXT NOT NULL
) STRICT;

-- When that was. One row at most.
CREATE TABLE latest_review_run (
    id      INTEGER PRIMARY KEY CHECK (id = 1),
    made_at TEXT NOT NULL
) STRICT;
