-- What was sent about each problem, for each way to send it. There is nothing about
-- students here.
CREATE TABLE alerts_sent (
    channel    TEXT NOT NULL,
    kind       TEXT NOT NULL,
    credential TEXT NOT NULL, -- which one expires; empty for any other kind
    sent_at    TEXT NOT NULL, -- the last alert, not the message that it is over
    open       INTEGER NOT NULL CHECK (open IN (0, 1)), -- nobody was told that it is over
    PRIMARY KEY (channel, kind, credential)
) STRICT;

-- When an export last arrived, also one that was rejected or was the same as before.
-- One row at most.
CREATE TABLE last_export (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    fingerprint TEXT NOT NULL, -- of the names, sizes and times of its files
    arrived_at  TEXT NOT NULL
) STRICT;
