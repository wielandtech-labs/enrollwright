-- The first of the latest imports in a row that showed the student as inactive.
-- A delay is counted from it if the SIS gives no exit date. For a student who was
-- inactive before this column existed, the last import is the best guess. It is
-- too late rather than too early.
ALTER TABLE students ADD COLUMN inactive_import_id INTEGER REFERENCES imports (id);
UPDATE students SET inactive_import_id = last_import_id WHERE status = 'inactive';

-- A student has one hold at a time.
ALTER TABLE holds ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
DROP INDEX holds_student;
CREATE UNIQUE INDEX holds_student ON holds (student_number);

-- An account that was created turned off was never on, unlike one that
-- Enrollwright turned off.
ALTER TABLE turned_off ADD COLUMN created INTEGER NOT NULL DEFAULT 0 CHECK (created IN (0, 1));
