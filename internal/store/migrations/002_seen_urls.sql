CREATE TABLE seen_urls (
    url TEXT PRIMARY KEY NOT NULL,
    first_seen_at INTEGER NOT NULL,
    source_id INTEGER NOT NULL
);
