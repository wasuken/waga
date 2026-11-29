# waga

公開技術記事を定期取得し、タグ・要約・検証済みの図をSQLiteに保存するGoアプリケーションです。

## ビルドと配布

Archboxでテストと配布物の生成を行います。Linux amd64向けの静的バイナリを使うため、配置先のLXCにはGoのツールチェーンは不要です。

```sh
make test
make test-install
make release VERSION=v0.0.1
(cd dist && sha256sum -c SHA256SUMS)
```

GitHub Releasesの対象バージョンに `dist/waga-v0.0.1.tar.gz` と `dist/SHA256SUMS` を添付します。インストールテストは一時ディレクトリに展開し、ユーザー作成やsystemdの操作を省略します。

## LXCへの配置

本番では先にコンテナのスナップショットを取得します。初回の検証では、ホストから `pct push` で配布物とチェックサムを渡すと、ダウンロード経路とインストーラーを切り分けられます。

LXCで対象バージョンのリリースURLを指定し、展開前にアーカイブを検証します。

```sh
release_url='https://github.com/OWNER/waga/releases/download/v0.0.1'
curl -fLO "$release_url/waga-v0.0.1.tar.gz"
curl -fLO "$release_url/SHA256SUMS"
sha256sum -c SHA256SUMS
tar -xzf waga-v0.0.1.tar.gz
cd waga-v0.0.1
```

初回はrootで `/etc/waga/` を作成し、`.env.example` を参考に `/etc/waga/.env` を用意します。既存の `.env` は更新時も使います。必須キーは `required_env_keys` で管理します。ダミー値は実値に置き換え、実値をリリースやリポジトリに含めないでください。

```sh
install -d -m 0755 /etc/waga
# 初回のみ。まだ存在しない場合に管理者が制限付きでファイルを作る。
if [ ! -e /etc/waga/.env ]; then
    install -m 0600 .env.example /etc/waga/.env
fi
./install.sh
/opt/waga/current/bin/waga version
systemctl list-timers --all waga-run.timer waga-digest.timer
```

インストーラーは `.env` を `fcc` 所有の0600に設定します。各サービスの環境変数はsystemdが `EnvironmentFile` として読み込みます。定期タイマーは毎日03:00 JSTに設定され、インストーラーで有効化されます。このリリースでは `waga run` にAIクライアントの接続が必要で、AI未設定時は終了コード2が返ります。巡回を運用できる状態になったら `systemctl start waga-run.timer` で現在のブートでも起動します。

Discordの日次配信は設定画面で `discord_webhook_url` を保存し、「テスト送信」で確認します。
図がある記事のリンクを添える場合は、設定画面で閲覧者がアクセスできる公開ベースURLを
`serve_base_url` にJSON文字列として設定します。日次タイマーは毎日07:00 JSTに実行します。
初回配置後の現在のブートでも実行するには `systemctl start waga-digest.timer` を使います。

`waga-serve.service` は初回配置時に有効化して起動します。既定のWeb画面は
`http://127.0.0.1:8090/` です。更新時は有効化状態を維持し、稼働中のサービスを
DB移行後に再起動します。

## FCCのセットアップ

wagaのインストール後、FCCを手動で導入します。配布元とキーの入手先は、[free-claude-code](https://github.com/alishahryar1/free-claude-code) と [NVIDIA NIM](https://build.nvidia.com) です。

1. `fcc` ユーザーに切り替え、上流のインストーラーをダウンロードします。パイプでシェルに流す前に内容を読み、下記の手順では確認したファイルをそのまま実行します。コーディングエージェントは対応するものを最低1つ選びます。RTKとHeadroomは任意です。[上流のインストーラー](https://github.com/alishahryar1/free-claude-code/blob/main/scripts/install.sh)

   ```sh
   su - fcc
   curl -fsSLo fcc-install.sh https://raw.githubusercontent.com/Alishahryar1/free-claude-code/main/scripts/install.sh
   less fcc-install.sh
   sh ./fcc-install.sh
   fcc-server --version
   ```

2. `fcc` ユーザーで `fcc-server` を起動し、Admin UIでNVIDIA NIMのAPIキーを設定します。キーはリポジトリやログに残さないでください。
3. 手動起動したFCCを停止し、rootでサービスを有効化します。

   ```sh
   systemctl enable --now fcc-server
   systemctl status fcc-server
   ```

4. FCCを更新するときは `su - fcc -c 'fcc-update'` を実行します。更新後は `fcc-server --version` と、インストール済みのwagaの `version` および `migrate` の成功を確認します。

### 使い捨てLXCで確認する項目

- FCCのログインシェルでの実行ファイルの配置先と、ヘッドレス起動時のAdmin UIのポート・バインド先。
- wagaからFCCを呼ぶエンドポイントと認証方式。
- FCCの設定の保存先、再起動後の保持、`.env` に必要なキー。
- FCCの非対話インストールが可能か。
- systemd上でのユーザー・権限・タイマーの動作。

## ロールバック

タイマーを停止して処理が終了したことを確認し、rootで `current` を残っている旧版に戻します。

```sh
systemctl stop waga-run.timer
systemctl status waga-run.service
cd /opt/waga
ln -sfn releases/v0.0.1 current
./current/bin/waga version
systemctl start waga-run.timer
```

DBの移行は前進のみです。旧版と移行済みDBの互換性を確認し、DBの復元が必要な場合は更新前の `waga.db.bak` またはコンテナのスナップショットを使います。バイナリの切り替えとDBの復元は個別に行います。
