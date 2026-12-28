-- Everything about an event that audit_events did not hold yet. The code in mac
-- covers every column but itself, so a later column needs a new format number.
ALTER TABLE audit_events ADD COLUMN format INTEGER NOT NULL DEFAULT 0;
ALTER TABLE audit_events ADD COLUMN run TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_events ADD COLUMN change_id TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_events ADD COLUMN person TEXT NOT NULL DEFAULT '';
-- The names of the changed fields. Only OU, status and group values are kept.
ALTER TABLE audit_events ADD COLUMN fields TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(fields));
ALTER TABLE audit_events ADD COLUMN before_values TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(before_values));
ALTER TABLE audit_events ADD COLUMN after_values TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(after_values));
ALTER TABLE audit_events ADD COLUMN key_id TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_events ADD COLUMN mac BLOB NOT NULL DEFAULT x'';
