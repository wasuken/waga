CREATE TABLE tags (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL
);

CREATE INDEX tags_newest ON tags (created_at DESC, id DESC);

CREATE TABLE tag_aliases (
    alias TEXT NOT NULL UNIQUE,
    tag_id INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE
);
