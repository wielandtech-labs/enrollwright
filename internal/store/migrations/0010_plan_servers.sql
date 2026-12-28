-- The server that each target was read from, if that matters: another domain
-- controller of AD may not know the latest changes. The code in mac covers it, but
-- only if there is one, so that the codes of earlier plans stay valid.
ALTER TABLE plans ADD COLUMN servers TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(servers));
