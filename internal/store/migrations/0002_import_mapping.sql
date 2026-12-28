-- The same file means something else once its column mapping has changed, so an
-- import is repeated only if both match.
ALTER TABLE imports ADD COLUMN mapping_hash TEXT NOT NULL DEFAULT '';
