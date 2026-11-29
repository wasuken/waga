-- 既存の名前またはURLに一致する行を保持し、未登録の初期ソースだけを無効で追加する。
WITH initial_sources(name, url) AS (
    VALUES
        ('はてなブックマーク IT', 'https://b.hatena.ne.jp/hotentry/it.rss'),
        ('Zenn', 'https://zenn.dev/feed'),
        ('Qiita', 'https://qiita.com/popular-items/feed.atom'),
        ('Publickey', 'https://www.publickey1.jp/atom.xml'),
        ('DZone', 'https://feeds.dzone.com/home')
)
INSERT INTO sources (name, url, kind, enabled)
SELECT initial.name, initial.url, 'rss', 0
FROM initial_sources AS initial
WHERE NOT EXISTS (
    SELECT 1 FROM sources WHERE name = initial.name OR url = initial.url
);
