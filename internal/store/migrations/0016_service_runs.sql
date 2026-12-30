-- The runs that the background service started.
CREATE TABLE service_runs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    reason      TEXT NOT NULL CHECK (reason IN ('schedule', 'new_export', 'resume')),
    slot        TEXT NOT NULL, -- the scheduled time in the district; empty for another reason
    started_at  TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT '', -- empty while it runs, or if it was cut off
    outcome     TEXT NOT NULL DEFAULT '', -- empty until it is finished
    detail      TEXT NOT NULL DEFAULT '', -- why, without any student
    plan_id     INTEGER REFERENCES plans (id) -- the one it made or went on with
) STRICT;

-- The last scheduled time that needs no run any more. One row at most.
CREATE TABLE service_schedule (
    id      INTEGER PRIMARY KEY CHECK (id = 1),
    handled TEXT NOT NULL
) STRICT;
