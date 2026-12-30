-- What each target held when a rollover plan was made, to find out later what
-- staff changed. The rows for a year are deleted with the next year's first plan.
CREATE TABLE plan_snapshots (
    plan_id  INTEGER NOT NULL REFERENCES plans (id),
    target   TEXT NOT NULL,
    accounts BLOB NOT NULL, -- compressed JSON
    mac      BLOB NOT NULL, -- covers the other columns
    PRIMARY KEY (plan_id, target)
) STRICT;
