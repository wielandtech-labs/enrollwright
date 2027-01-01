-- People can start runs on the dashboard too. SQLite can't change the list of
-- reasons in place, so the table is made again.
CREATE TABLE service_runs_new (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    reason      TEXT NOT NULL CHECK (reason IN ('schedule', 'new_export', 'resume', 'person')),
    slot        TEXT NOT NULL, -- the scheduled time in the district; empty for another reason
    started_at  TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT '', -- empty while it runs, or if it was cut off
    outcome     TEXT NOT NULL DEFAULT '', -- empty until it is finished
    detail      TEXT NOT NULL DEFAULT '', -- why, without any student
    plan_id     INTEGER REFERENCES plans (id), -- the one it made or went on with
    person      TEXT NOT NULL DEFAULT '', -- who started it; empty for another reason
    job         TEXT NOT NULL DEFAULT '' CHECK (job IN ('', 'plan', 'rollover_plan', 'apply')),
    CHECK ((reason = 'person') = (person <> '') AND (reason = 'person') = (job <> ''))
) STRICT;
INSERT INTO service_runs_new (id, reason, slot, started_at, finished_at, outcome, detail, plan_id)
    SELECT id, reason, slot, started_at, finished_at, outcome, detail, plan_id FROM service_runs ORDER BY id;
DROP TABLE service_runs;
ALTER TABLE service_runs_new RENAME TO service_runs;

-- What a run did not do, for one account or OU each.
CREATE TABLE service_run_skips (
    run_id         INTEGER NOT NULL REFERENCES service_runs (id),
    position       INTEGER NOT NULL,
    student_number TEXT NOT NULL, -- empty for an OU
    target         TEXT NOT NULL, -- the connector's name
    kind           TEXT NOT NULL, -- the first change that was not made
    reason         TEXT NOT NULL, -- in Enrollwright's words, never the directory's
    changes        INTEGER NOT NULL,
    PRIMARY KEY (run_id, position)
) STRICT;
