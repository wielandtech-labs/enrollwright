-- Emergency links to the dashboard. The link itself is never stored.
CREATE TABLE sign_in_links (
    token_hash BLOB PRIMARY KEY, -- SHA-256
    created_by TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    used_at    TEXT -- NULL until the link is used
) STRICT;
