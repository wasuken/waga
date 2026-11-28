CREATE TABLE clusters (
    id INTEGER PRIMARY KEY,
    representative_article_id INTEGER UNIQUE REFERENCES articles(id),
    size INTEGER NOT NULL CHECK (size >= 1),
    created_at INTEGER NOT NULL
);

CREATE TABLE articles (
    id INTEGER PRIMARY KEY,
    url TEXT NOT NULL UNIQUE,
    source_id INTEGER NOT NULL,
    title TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    fetched_at INTEGER NOT NULL,
    cluster_id INTEGER NOT NULL REFERENCES clusters(id)
);

CREATE TABLE article_tags (
    article_id INTEGER NOT NULL REFERENCES articles(id) ON DELETE CASCADE,
    tag_id INTEGER NOT NULL REFERENCES tags(id),
    PRIMARY KEY (article_id, tag_id)
);

CREATE INDEX article_tags_by_tag ON article_tags (tag_id, article_id);
CREATE INDEX articles_by_cluster ON articles (cluster_id);
CREATE INDEX tags_by_name_nocase ON tags (name COLLATE NOCASE);
