#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
dist="$work/dist"

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

DIST_DIR="$dist" make release VERSION=v0.0.1
(cd "$dist" && sha256sum --strict -c SHA256SUMS)
tar -xzf "$dist/waga-v0.0.1.tar.gz" -C "$work"
release="$work/waga-v0.0.1"
expected=$'./.env.example\n./REPO\n./SHA256SUMS\n./SHA256SUMS.seed\n./VERSION\n./bin/waga\n./config/settings.example.sql\n./config/sources.seed.sql\n./install.sh\n./required_env_keys\n./systemd/fcc-server.service\n./systemd/waga-digest.service\n./systemd/waga-digest.timer\n./systemd/waga-run.service\n./systemd/waga-run.timer\n./systemd/waga-serve.service\n./waga-update'
[[ $(cd "$release" && find . -type f -print | LC_ALL=C sort) == "$expected" ]] || fail "同梱ファイル一覧"
if grep -qi discord "$release/required_env_keys"; then fail "Discord は必須環境変数ではありません"; fi
(cd "$release" && sha256sum --strict -c SHA256SUMS SHA256SUMS.seed)
[[ $("$release/bin/waga" version) == "waga v0.0.1" ]] || fail "リリースのバージョン"

# ホストにFCCが導入済みでも、未導入時の分岐を検証する。
tools="$work/tools"
mkdir "$tools"
for tool in bash curl tar gzip realpath dirname sort sha256sum readlink cmp du awk stat df chmod install mktemp mv ln rm; do
    ln -s "$(command -v "$tool")" "$tools/$tool"
done

cat >"$tools/systemctl" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$WAGA_PREFIX/systemctl.log"
serve_version() {
    local command
    while IFS= read -r line; do
        if [[ $line == ExecStart=* ]]; then
            command=${line#ExecStart=}
            break
        fi
    done <"$WAGA_PREFIX/etc/systemd/system/waga-serve.service"
    [[ $command == '/opt/waga/current/bin/waga serve' ]]
    "$WAGA_PREFIX${command% serve}" version >"$WAGA_PREFIX/serve-version"
}
case $* in
    'daemon-reload') ;;
    'enable waga-digest.timer') printf 'enabled\n' >"$WAGA_PREFIX/digest-timer-state" ;;
    'enable waga-run.timer') printf 'enabled\n' >"$WAGA_PREFIX/timer-state" ;;
    'enable --now waga-serve.service')
        printf 'enabled\n' >"$WAGA_PREFIX/serve-enabled"
        printf 'active\n' >"$WAGA_PREFIX/serve-active"
        serve_version
        ;;
    'is-active --quiet waga-serve.service') [[ $(<"$WAGA_PREFIX/serve-active") == active ]] ;;
    'restart waga-serve.service') serve_version ;;
    *) exit 1 ;;
esac
STUB
chmod +x "$tools/systemctl"
export WAGA_TEST_SYSTEMCTL=1

install_into() {
    PATH="$tools" WAGA_PREFIX="$1" WAGA_TEST=1 bash "$2/install.sh"
}

expect_failure_without_changes() {
    local root=$1 package=$2 message=$3 before after code=0
    before=$(find "$root" -printf '%P %m %y\n' | LC_ALL=C sort)
    install_into "$root" "$package" >"$work/output" 2>&1 || code=$?
    [[ $code == 1 ]] || fail "終了コード $code ($message)"
    grep -Fq -- "$message" "$work/output" || fail "エラー理由 ($message)"
    after=$(find "$root" -printf '%P %m %y\n' | LC_ALL=C sort)
    [[ $before == "$after" ]] || fail "前提チェック中に配置先が変更された ($message)"
}

root="$work/root"
mkdir "$root"
expect_failure_without_changes "$root" "$release" '.env'
mkdir -p "$root/etc/waga"
printf 'FCC_TOKEN=""\n' >"$root/etc/waga/.env"
expect_failure_without_changes "$root" "$release" 'FCC_TOKEN'
printf 'FCC_TOKEN=test-token\nEXAMPLE_KEY=""\n' >"$root/etc/waga/.env"
cp "$root/etc/waga/.env" "$work/original.env"

cp -a "$release" "$work/required"
printf 'EXAMPLE_KEY\n' >>"$work/required/required_env_keys"
(cd "$work/required" && sed -i '/  required_env_keys$/d' SHA256SUMS && sha256sum required_env_keys >>SHA256SUMS)
expect_failure_without_changes "$root" "$work/required" 'EXAMPLE_KEY'
cmp "$work/original.env" "$root/etc/waga/.env"

cp -a "$release" "$work/corrupt"
printf '\000' | dd of="$work/corrupt/bin/waga" bs=1 count=1 conv=notrunc status=none
expect_failure_without_changes "$root" "$work/corrupt" 'チェックサム'
cmp "$work/original.env" "$root/etc/waga/.env"

# テスト環境では通常のPATHにあるFCCに頼らず、警告の経路を確認する。
install_into "$root" "$release" >"$work/output" 2>&1
grep -Fq '警告: fcc-server' "$work/output" || fail "FCC未導入時の警告"
current="$root/opt/waga/current"
[[ $(readlink "$current") == releases/v0.0.1 ]] || fail "初回の current"
[[ $(<"$root/timer-state") == enabled ]] || fail "初回のタイマー有効化"
[[ $(stat -c '%a' "$root/usr/local/sbin/waga-update") == 755 ]] || fail "waga-update のモード"
[[ $(<"$root/serve-enabled") == enabled && $(<"$root/serve-active") == active ]] || fail "Webサービスの初回有効化・起動"
[[ $(<"$root/serve-version") == "waga v0.0.1" ]] || fail "Webサービスの初回バージョン"
cmp "$release/waga-update" "$root/usr/local/sbin/waga-update"
cmp "$release/REPO" "$current/REPO"
[[ $(<"$root/digest-timer-state") == enabled ]] || fail "初回のダイジェストタイマー有効化"
printf 'disabled\n' >"$root/digest-timer-state"
printf 'disabled\n' >"$root/timer-state"
printf 'disabled\n' >"$root/serve-enabled"
[[ $("$current/bin/waga" version) == "waga v0.0.1" ]] || fail "配置済みのバージョン"
for unit in waga-digest.service waga-digest.timer waga-run.service waga-run.timer waga-serve.service fcc-server.service; do
    cmp "$release/systemd/$unit" "$root/etc/systemd/system/$unit"
done
cmp "$work/original.env" "$root/etc/waga/.env"
[[ $(stat -c '%a' "$root/etc/waga/.env") == 600 ]] || fail ".env のモード"
db="$root/var/lib/waga/waga.db"
[[ -s $db && -s $db.bak ]] || fail "初回のDB・バックアップ"
"$current/bin/waga" source seed -db "$db"
"$current/bin/waga" source seed -db "$db"
[[ $("$current/bin/waga" source list -db "$db" | awk -F '\t' '$4 == "無効" {n++} END {print n+0}') == 5 ]] ||
    fail "配置済みバイナリでの初期ソース登録"

install_into "$root" "$release" >"$work/output" 2>&1
[[ $(readlink "$current") == releases/v0.0.1 ]] || fail "再実行後の current"
cmp "$work/original.env" "$root/etc/waga/.env"

# 初回の .bak を取り除き、同じDBスキーマでも版の更新で再作成されることを確認する。
rm -- "$db.bak"
DIST_DIR="$dist" make release VERSION=v0.0.2
tar -xzf "$dist/waga-v0.0.2.tar.gz" -C "$work"
bash tests/update.sh "$work" "$tools" "$root" "$dist"
[[ $(readlink "$current") == releases/v0.0.2 ]] || fail "更新後の current"
[[ $("$current/bin/waga" version) == "waga v0.0.2" ]] || fail "更新後のバージョン"
[[ -x "$root/opt/waga/releases/v0.0.1/bin/waga" ]] || fail "旧版がありません"
[[ -s $db.bak ]] || fail "更新前のDBバックアップがありません"
cmp "$work/original.env" "$root/etc/waga/.env"
[[ $(<"$root/timer-state") == disabled ]] || fail "更新後のタイマー無効状態"
[[ $(<"$root/digest-timer-state") == disabled ]] || fail "更新後のダイジェストタイマー無効状態"
[[ $(grep -cx 'enable waga-digest.timer' "$root/systemctl.log") == 1 ]] || fail "ダイジェストタイマーの有効化回数"
[[ $(grep -cx 'enable waga-run.timer' "$root/systemctl.log") == 1 ]] || fail "タイマーの有効化回数"
[[ $(grep -cx 'enable --now waga-serve.service' "$root/systemctl.log") == 1 ]] || fail "Webサービスの有効化回数"
[[ $(grep -cx 'restart waga-serve.service' "$root/systemctl.log") == 1 ]] || fail "Webサービスの再起動回数"
[[ $(<"$root/serve-enabled") == disabled && $(<"$root/serve-active") == inactive ]] || fail "Webサービスの無効・停止状態"
printf 'PASS: リリース検証、前提チェック4件、配置、冪等性、更新とDBバックアップ、FCC未導入時の警告\n'
