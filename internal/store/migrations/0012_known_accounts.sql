-- The account that each student was last seen to have in each target. If it is
-- gone later, a person decides whether the student gets a new one.
CREATE TABLE known_accounts (
    connector      TEXT NOT NULL, -- the name that the connector gives its target
    student_number TEXT NOT NULL CHECK (student_number <> ''),
    target         TEXT NOT NULL, -- its name in the settings
    target_id      TEXT NOT NULL CHECK (target_id <> ''),
    PRIMARY KEY (connector, student_number)
) STRICT;
