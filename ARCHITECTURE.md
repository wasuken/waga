<!-- arch:project-structure | Project layout | Map the main directories to their responsibilities. -->
## プロジェクト構成

- `cmd/waga/` はCLIの起点で、巡回対象の管理、保存済み記事のWeb表示、Discordへの日次配信も行う。`cmd/waga/static/` の共通CSSと記事詳細用アセットはGoバイナリに埋め込む。
- `internal/pipeline/` は単発の巡回実行、順位付け、処理件数の記録を担当する。
- `internal/config/` はSQLite設定の既定値、読み込み、保存を担当する。
- `internal/store/` はSQLiteの初期化、スキーマバージョン管理、巡回対象の保存、代表記事一覧と記事詳細の取得を担当する。
- `internal/fetch/` はRSS・Atomの取得、接続先の検査、取得テストを担当する。
- `internal/urlnorm/` は公開記事URLを比較用に正規化する。
- `internal/ai/` はコンテキスト付きのAI呼び出しインターフェースとFCCクライアントを実装する。
- `internal/tagger/` は記事のタグ候補をAIに問い合わせ、応答を検証する。
- `internal/dedup/` は共有タグで候補を絞り、AIで比較して記事の所属クラスタを決める。
- `internal/article/` は共有HTTP取得を使って公開記事の本文を抽出する。
- `internal/summarize/` はAIによる日本語要約と図の検証を担当する。
- `internal/mermaidcheck/` は許可した形式のフローチャートを検証する。
- `internal/tagname/` はタグ名と別名の比較規則を定義する。
- `internal/logx/` は型付きログをキューに受け付け、JST日付別のJSONLに追記する。
- `scripts/` はリリースの生成・公開とVMの更新を担当し、`tests/` は公開・配置・更新を検証する。
- `systemd/` は定期巡回、Discord日次配信、Webサービス、FCCのユニット、`config/` は設定の雛形と初期ソースのSQLを格納する。

<!-- arch:high-level-diagram | System map | Show the system overview and connections between major components. -->
## システム構成

```mermaid
flowchart LR
    CLI["waga migrate"] --> Store["番号付きSQLの適用"]
    Store --> DB[("waga.db")]
    Store --> Backup[("waga.db.bak")]
    Config["設定の読み込みと一括保存"] --> DB
    SourceCLI["waga source"] --> DB
    Serve["waga serve"] --> ReadViews["記事一覧・詳細・管理・履歴・統計の表示"]
    ReadViews -->|読み取り専用| DB
    ReadViews --> Layout["共通レイアウトとCSS"]
    Layout --> Browser
    ReadViews --> Detail["記事詳細"]
    Detail -->|図を再検証| Check
    Detail -->|同一オリジンの JS| Browser["ブラウザで図を描画"]
    DigestTimer["毎日07:00 JST"] --> Digest["waga digest"]
    Digest -->|読み取り専用| DB
    Digest --> Discord["Discord Webhook"]
    Admin -->|テスト送信| Discord
    Serve --> Admin["ソース・設定の変更"]
    Admin -->|CSRF検証後に書き込み| DB
    Seed["初期ソースのSQL"] --> SourceCLI
    RunCLI["waga run"] --> Pipeline["排他ロック付きの巡回"]
    Pipeline --> Fetch
    Pipeline --> Normalize["URLの正規化と既出確認"]
    Pipeline --> Tagger
    Pipeline --> Dedup
    Pipeline --> Article["代表記事の本文取得"]
    Article --> Fetch
    Article --> Summarize["日本語要約"]
    Summarize --> AI
    Summarize --> Check["Mermaidの検証"]
    Summarize --> DB
    Pipeline --> DB
    Pipeline --> Queue
    CLIProbe["waga fetchtest"] --> Fetch
    Config --> Fetch["非同期のRSS・Atom取得"]
    Fetch --> Feeds["公開フィード"]
    Fetch --> DB
    Fetch --> Queue
    Tagger["タグ付け"] --> AI["AIクライアントのインターフェース"]
    AI --> FCC["同じホストのFCC"]
    Dedup["重複判定"] --> AI
    Dedup --> ArticleStore["代表候補の検索と記事・クラスタの保存"]
    ArticleStore --> DB
    Tagger --> TagName["タグ名の比較規則"]
    TagStore["タグ一覧と別名の保存・参照"] --> TagName
    TagStore --> DB
    CLI --> Queue["ログのバッファ付きチャネル"]
    Queue --> Writer["ログ書き込みgoroutine"]
    Writer --> Files["種別ごとの日次JSONL"]
    ReadViews --> Files
```

<!-- arch:core-components | Components | Describe each central module and the responsibility it owns. -->
## コンポーネント

- `waga migrate` はWALモードのSQLiteを開き、未適用SQLをトランザクションで実行する。適用前の状態はWALを含めて `.bak` に複製する。
- 設定のキーと既定値は `internal/config/` にまとめ、一括保存はバックグラウンドで1トランザクションとして行う。
- 取得ワーカーは設定に従ってHTTPリクエストの全体並列数とホストごとの間隔を制御する。入力URL、リダイレクト先、DNSで解決した接続先を検査する。
- `waga source` は巡回対象の登録・一覧・有効状態の切り替えを行う。初期ソースは `config/sources.seed.sql` から無効で追加し、巡回は有効な行だけを取得する。
- 登録済みソースの取得結果は `source_status` に記録する。保存前の取得テストは判定と先頭3件のタイトルを返す。取得ごとのログは `logx` に渡す。
- `urlnorm.Normalize` はURLをローカルで正規化する。`store.MarkSeen` は正規化済みURLを1文で登録し、初回だけ新規と判定する。
- `waga run` はDB設定と環境変数 `FCC_TOKEN` からFCCクライアントを組み立てる。5xxと空のテキスト応答は、解析失敗と同じ `tag_retries` の上限内で再試行する。
- タグ付けはタイトルと冒頭をデータとしてプロンプトに含め、候補の実在、別名、重複、件数を検証する。既存タグと別名は `internal/store/` から参照する。
- 重複判定は共有タグ数と取得時刻で候補クラスタを並べ、代表の保存済み要約と新着の冒頭を比較する。記事・タグの関連・クラスタは一括で保存する。
- 巡回は取得候補を全ソースで順位付けし、上位K件を順に処理する。既出URLは記事と同じトランザクションで記録する。実行件数は `runs` とrunログに記録する。
- 代表記事は保存後に本文を取得して要約する。本文は抽出とAI呼び出しに使い、DBには要約と検証済みの図を保存する。巡回の冒頭で要約保留中の代表記事を再処理する。要約に失敗した記事のIDと理由は実行ログに記録する。
- `waga serve` は`serve_addr` で待ち受ける。既定は `127.0.0.1:8090`。`cmd/waga/serve.go` と `cmd/waga/article_list.html` は記事カードを取得日のJST日付で区切り、詳細へ案内する。`internal/store/article_list.go` は代表記事の検索、要約状態を含む絞り込み、状態別件数の集計、20件ずつの取得を行う。既定の並び順は取得日時の降順。`/healthz` は稼働状態を返す。
- `cmd/waga/layout.html` と `layout.go` は全HTML画面のヘッダーとパスに応じた現在地を管理する。色・書体・共通部品は `cmd/waga/static/app.css` にまとめ、記事の図と同じ `/static/` から配信する。
- `cmd/waga/article_page.go` と `cmd/waga/article_page.html` は記事の要約状態と同じクラスタの記事を表示する。図は許可リストで再検証し、描画できる場合は `/static/` から固定版のMermaidと初期化スクリプトを配信し、折りたたみを開いたときに描画する。図を描画できない場合はエスケープ済みのテキストを表示する。
- `cmd/waga/admin.go` と `cmd/waga/admin.html` はソースと設定の管理を担当する。ソース一覧の未要約件数は `internal/store/sources.go` で集計する。GETは読み取り専用のDB接続を使い、POSTはCSRFトークンと送信元ホストを確認してから書き込み接続を開く。ソース追加はCLIと検証・登録処理を共有し、設定フォームは `internal/config/` の既知の設定だけを扱う。
- `cmd/waga/digest.go` は直近24時間に保存された代表記事を最大10件取得し、Discordの本文上限に合わせて配信する。保存時刻は記事と同じトランザクションで記録したクラスタ作成時刻を使う。
- 設定画面はWebhookの保存・削除・テスト送信を扱う。Webhookの秘密値は設定フォームに返さない。`serve_base_url` を設定すると、図がある記事の配信本文から `/articles/{id}` の記事ページを参照できる。
- `cmd/waga/history.go` は履歴と統計を読み取り専用で表示する。実行ログは `internal/logx/` が実行IDで抽出し、最新1000行を対象にする。日別の保存件数は保存済み記事の取得日時をJSTで集計する。
- ロガーは `app`、`fetch`、`ai`、`run` を種別ごとに書く。キューが満杯なら破棄数を記録し、終了時は受け付け済みの行を書き切る。

<!-- arch:data-stores | Data stores | Name persistent stores and their tables or collections without detailed schemas. -->
## データストア

- SQLite（`waga.db`）のテーブルは `settings`、`sources`、`source_status`、`fetch_daily`、`runs`、`jobs`、`seen_urls`、`tags`、`tag_aliases`、`articles`、`article_tags`、`clusters`、`schema_migrations`。

<!-- arch:external-integrations | External services | Identify outside services and the reason each connection exists. -->
## 外部連携

- 公開RSS・Atomフィードと公開記事ページをHTTPまたはHTTPSで取得する。
- GitHub Releases で配布アーカイブとチェックサムを公開し、VMの更新時に取得する。
- 日次ダイジェストと設定画面のテスト送信は、DBの `discord_webhook_url` で指定したHTTPSのDiscord Webhookに送る。
- FCCの `/v1/messages` をループバック経由で呼び出す。配置時は `/etc/waga/.env` に `FCC_TOKEN` が必要。

<!-- arch:deployment-infrastructure | Build and deploy | Outline where the system runs and how changes reach it. -->
## ビルドと配置

```mermaid
flowchart LR
    Publish["make publish で事前確認とGoの検証"] --> Build["make release"]
    Build --> Package["配布アーカイブとSHA256SUMS"]
    Package --> GitHub["GitHub Releases"]
    GitHub --> Update["VMで waga-update"]
    Update --> Installer["検証済みの install.sh"]
    Package --> Installer
    Installer --> Release["/opt/waga/releases と current"]
    Installer --> Units["巡回・Discord配信タイマー、Webサービス、FCCのsystemdユニット"]
    Installer --> Database["/var/lib/wagaのDBと更新前バックアップ"]
```

リリースには初期ソースのSQL、更新スクリプト、GitHubの配布元を示す `REPO` を同梱する。インストーラーは更新スクリプトを `/usr/local/sbin/waga-update` に配置し、タイマーは初回だけ有効にする。Webサービスはユニットの初回配置時に有効化して起動し、更新時は有効化状態を保ち、稼働中の場合だけ移行後に再起動する。ロールバックは `current` の切り替えで行い、DBの更新前バックアップは `/var/lib/waga/waga.db.bak` に保持する。

配置とFCCの手動セットアップは [README.md](README.md) に記載する。

<!-- arch:decisions | Key decisions | Summarize each decision and its reason in one line. -->
<!-- arch:security-considerations | Security | Summarize access boundaries and protections for sensitive information. -->
<!-- arch:dev-testing-environment | Development and testing | Name essential development tools and checks and link to setup instructions. -->
## 開発とテスト

- `scripts/vendor-mermaid.sh` はnpmの固定版Mermaidを取得し、配布物のSHA256を検証して配置する。
- `make test` でGoのテストを実行する。`make build` でLinux amd64向けのバイナリを生成する。

<!-- arch:future-considerations | Roadmap and known debt | Record likely architectural changes and unresolved design constraints. -->
<!-- arch:project-identification | About this project | Identify this project, its repository and maintainers, and its last reviewed date (YYYY-MM-DD). -->
## プロジェクト情報

wagaは、公開技術記事の要約と検索を目的とするGoアプリケーション。最終確認日 2026-11-28。

<!-- arch:glossary | Glossary | Define local terminology that a new contributor needs to understand. -->
