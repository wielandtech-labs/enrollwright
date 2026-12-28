-- The name a student had when their first username was saved. Imports overwrite
-- the name in students, so this is how a later name change is noticed.
--
-- It is not part of reserved_usernames because those rows can never change, and
-- a person who has dealt with a name change will need to update this one.
CREATE TABLE username_names (
    student_number TEXT PRIMARY KEY CHECK (student_number <> ''),
    first_name     TEXT NOT NULL,
    last_name      TEXT NOT NULL
) STRICT;

-- Usernames saved before this table existed get the student's current name.
-- A student who was never imported gets a blank one, which is never compared.
INSERT INTO username_names (student_number, first_name, last_name)
SELECT DISTINCT r.student_number, coalesce(s.first_name, ''), coalesce(s.last_name, '')
FROM reserved_usernames r LEFT JOIN students s USING (student_number);
