-- What a saved plan needs besides its changes. The code in changes_mac covers
-- every change, and the one in mac covers every column of the plan but itself.
-- So the code that makes them has to know about any column added later.
ALTER TABLE plans ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN settings_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN target_names TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(target_names));
ALTER TABLE plans ADD COLUMN change_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN limits TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(limits)); -- those it is over
ALTER TABLE plans ADD COLUMN review TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(review));
ALTER TABLE plans ADD COLUMN group_names TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(group_names));
ALTER TABLE plans ADD COLUMN approved_by TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN approved_at TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN approval_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN started_at TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN closed_by TEXT NOT NULL DEFAULT ''; -- who rejected it
ALTER TABLE plans ADD COLUMN closed_reason TEXT NOT NULL DEFAULT ''; -- why it was rejected or expired
ALTER TABLE plans ADD COLUMN key_id TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN changes_mac BLOB NOT NULL DEFAULT x'';
ALTER TABLE plans ADD COLUMN mac BLOB NOT NULL DEFAULT x'';

-- Group names that the settings gave in earlier runs. Without them, the last
-- student to leave a group would stay in it.
CREATE TABLE earlier_groups (
    name TEXT PRIMARY KEY CHECK (name <> '')
) STRICT;
