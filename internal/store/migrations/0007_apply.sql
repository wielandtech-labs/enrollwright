-- Which changes of a plan were made, with the account's ID and version after
-- each. A change that isn't here was not made, or its result was lost. The code
-- in mac covers every other column.
CREATE TABLE plan_progress (
    plan_id   INTEGER NOT NULL,
    position  INTEGER NOT NULL,
    change_id TEXT NOT NULL,
    target_id TEXT NOT NULL,
    version   TEXT NOT NULL,
    made_at   TEXT NOT NULL,
    mac       BLOB NOT NULL,
    PRIMARY KEY (plan_id, position),
    FOREIGN KEY (plan_id, position) REFERENCES plan_changes (plan_id, position)
) STRICT;

-- The targets that changes may be written to. The connector's name says whether
-- the target was a file or a real directory when a person turned it on.
CREATE TABLE enabled_targets (
    target     TEXT PRIMARY KEY CHECK (target <> ''),
    connector  TEXT NOT NULL,
    enabled_by TEXT NOT NULL,
    enabled_at TEXT NOT NULL
) STRICT;

-- The accounts that Enrollwright turned off, or created turned off, and has not
-- turned on since. Only these may be turned on again.
CREATE TABLE turned_off (
    connector      TEXT NOT NULL,
    target_id      TEXT NOT NULL,
    student_number TEXT NOT NULL,
    plan_id        INTEGER NOT NULL REFERENCES plans (id),
    at             TEXT NOT NULL,
    PRIMARY KEY (connector, target_id)
) STRICT;
