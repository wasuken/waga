#!/usr/bin/env bash
set -euo pipefail

work=$1 tools=$2 root=$3 dist=$4
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
opt="$root/opt/waga"
updater="$root/usr/local/sbin/waga-update"
update() {
    PATH="$tools" WAGA_PREFIX="$root" WAGA_TEST=1 WAGA_UPDATE_BASE_URL="file://$1" bash "$updater" "${@:2}"
}

expect_success() {
    if ! "$@" >"$work/update.log" 2>&1; then
        cat "$work/update.log" >&2
        fail '更新に失敗しました'
    fi
}

snapshot() (
    cd -- "$root"
    find . -printf '%P %m %y %l\n' | LC_ALL=C sort
    find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum --
)
expect_failure() {
    local message=$1 before after
    shift
    before=$(snapshot)
    if "$@" >"$work/update.log" 2>&1; then
        fail "失敗するはずの更新が成功した ($message)"
    fi
    grep -Fq -- "$message" "$work/update.log" || fail "更新のエラー理由 ($message)"
    after=$(snapshot)
    [[ $before == "$after" ]] || fail "失敗時に配置先が変更された ($message)"
}

mkdir "$work/missing" "$work/bad-hash" "$work/bad-tar" "$work/unsafe-tar" "$work/unsafe-tar/waga-v0.0.2"
cp "$dist/waga-v0.0.2.tar.gz" "$work/bad-hash/"
printf '不正なチェックサム\n' >"$work/bad-hash/SHA256SUMS"
printf '展開できないアーカイブ\n' >"$work/bad-tar/waga-v0.0.2.tar.gz"
(cd "$work/bad-tar" && sha256sum waga-v0.0.2.tar.gz >SHA256SUMS)
ln -s / "$work/unsafe-tar/waga-v0.0.2/link"
(cd "$work/unsafe-tar" && tar -czf waga-v0.0.2.tar.gz waga-v0.0.2 && sha256sum waga-v0.0.2.tar.gz >SHA256SUMS)
expect_failure '通常ファイル・ディレクトリ以外' update "$work/unsafe-tar" v0.0.2
expect_failure '取得できません' update "$work/missing" v0.0.2
expect_failure 'チェックサムが一致しません' update "$work/bad-hash" v0.0.2
expect_failure '展開に失敗しました' update "$work/bad-tar" v0.0.2
expect_failure '前のリリースがありません' update "$dist" --rollback
WAGA_TEST_EUID=1000 expect_failure 'root で実行してください' update "$dist" v0.0.2

# 最新タグの解決だけをスタブ化し、アセットの取得には実際の file:// を使う。
export WAGA_TEST_CURL="$(command -v curl)"
export WAGA_TEST_REPO="$(<"$opt/current/REPO")"
rm -- "$tools/curl"
cat >"$tools/curl" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case ${!#} in
    "https://github.com/$WAGA_TEST_REPO/releases/latest")
        printf 'HTTP/2 302\r\nlocation: https://github.com/%s/releases/tag/v0.0.2\r\n\r\n' "$WAGA_TEST_REPO"
        ;;
    file://*) exec "$WAGA_TEST_CURL" "$@" ;;
    *) exit 1 ;;
esac
STUB
chmod +x "$tools/curl"

chmod 0640 -- "$root/etc/waga/.env"
expect_success update "$dist"
[[ $(stat -c '%a' "$root/etc/waga/.env") == 640 ]] || fail '.env のモードが変更された'
grep -Fq 'v0.0.1 → v0.0.2' "$work/update.log" || fail '更新前後のバージョン'
[[ $(readlink "$opt/current") == releases/v0.0.2 ]] || fail '最新への更新'
cmp "$work/original.env" "$root/etc/waga/.env"
[[ $(<"$root/serve-version") == "waga v0.0.2" ]] || fail '更新後のWebサービスのバージョン'
[[ $(<"$root/serve-enabled") == disabled && $(<"$root/serve-active") == active ]] ||
    fail '稼働中のWebサービスの有効化状態が変更された'
printf 'inactive\n' >"$root/serve-active"
expect_success update "$dist" v0.0.2
[[ $(readlink "$opt/current") == releases/v0.0.2 ]] || fail '同じ版を再更新'
db="$root/var/lib/waga/waga.db"
db_before=$(sha256sum "$db" "$db.bak")
expect_success update "$dist" --rollback
[[ $(readlink "$opt/current") == releases/v0.0.1 ]] || fail 'ロールバック先'
grep -Fq "$db.bak" "$work/update.log" || fail 'バックアップパスの案内'
[[ $(sha256sum "$db" "$db.bak") == "$db_before" ]] || fail 'ロールバック時にDBが変更された'
expect_failure '前のリリースがありません' update "$dist" --rollback
expect_success update "$dist" v0.0.2
cmp "$work/original.env" "$root/etc/waga/.env"
numeric_root="$work/numeric"
mkdir -p "$numeric_root/opt/waga/releases/"{v0.0.2,v0.0.9,v0.0.10,v0.0.11}
ln -s releases/v0.0.10 "$numeric_root/opt/waga/current"
PATH="$tools" WAGA_PREFIX="$numeric_root" WAGA_TEST=1 bash "$updater" --rollback >"$work/update.log"
[[ $(readlink "$numeric_root/opt/waga/current") == releases/v0.0.9 ]] || fail '数値順でのロールバック先'
printf 'PASS: waga-update の最新版取得、失敗時の状態維持、再更新、ロールバック、root 検証\n'
