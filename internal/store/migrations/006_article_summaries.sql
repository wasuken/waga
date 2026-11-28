ALTER TABLE articles ADD COLUMN mermaid TEXT NOT NULL DEFAULT '';
ALTER TABLE articles ADD COLUMN diagrammable INTEGER NOT NULL DEFAULT 0 CHECK (diagrammable IN (0, 1));
ALTER TABLE articles ADD COLUMN summary_state TEXT NOT NULL DEFAULT 'pending' CHECK (summary_state IN ('pending', 'done'));

UPDATE articles SET summary_state = 'done'
WHERE summary <> ''
   OR NOT EXISTS (SELECT 1 FROM clusters WHERE representative_article_id = articles.id);

CREATE INDEX articles_pending_summary ON articles (fetched_at, id) WHERE summary_state = 'pending';
