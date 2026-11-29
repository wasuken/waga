#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'エラー: %s\n' "$*" >&2; exit 1; }
warn() { printf '警告: %s\n' "$*" >&2; }

prefix=${WAGA_PREFIX:-}
test_mode=${WAGA_TEST:-0}
if [[ $test_mode == 1 ]]; then
    [[ $prefix == /* && -d $prefix && $(realpath -- "$prefix") != / ]] ||
        fail 'テストには既存の WAGA_PREFIX ディレクトリを指定してください'
else
    [[ $EUID == 0 ]] || fail 'root で実行してください'
fi
if [[ -n $prefix && $prefix != /* ]]; then
    fail 'WAGA_PREFIX は絶対パスで指定してください'
fi
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
env_file="$prefix/etc/waga/.env"
opt="$prefix/opt/waga"
data="$prefix/var/lib/waga"
units="$prefix/etc/systemd/system"
sbin="$prefix/usr/local/sbin"
payload=(.env.example REPO SHA256SUMS.seed VERSION bin/waga config/settings.example.sql config/sources.seed.sql
         install.sh required_env_keys waga-update
         systemd/fcc-server.service systemd/waga-digest.service systemd/waga-digest.timer
         systemd/waga-run.service systemd/waga-run.timer systemd/waga-serve.service)

check_bundle() (
    cd -- "$1" || return 1
    local dir name actual expected
    for dir in bin config systemd; do
        [[ -d $dir && ! -L $dir ]] || return 1
    done
    for name in "${payload[@]}" SHA256SUMS; do
        [[ -f $name && ! -L $name ]] || return 1
    done
    # 期待したファイルだけをハッシュする。マニフェストのパスを入出力に使わない。
    actual=$(sha256sum -- "${payload[@]}") || return 1
    expected=$(LC_ALL=C sort -- SHA256SUMS) || return 1
    [[ $(LC_ALL=C sort <<<"$actual") == "$expected" ]]
)

trim() {
    local value=$1
    value=${value#"${value%%[![:space:]]*}"}
    value=${value%"${value##*[![:space:]]}"}
    printf '%s' "$value"
}

env_has_value() {
    local wanted=$1 line key value='' first last
    while IFS= read -r line || [[ -n $line ]]; do
        line=$(trim "$line")
        [[ -n $line && $line != \#* && $line != \;* && $line == *=* ]] || continue
        key=$(trim "${line%%=*}")
        if [[ $key == "$wanted" ]]; then
            value=$(trim "${line#*=}")
        fi
    done <"$env_file"
    first=${value:0:1}
    last=${value: -1}
    if [[ ${#value} -ge 2 && $first == "$last" && ( $first == "'" || $first == '"' ) ]]; then
        value=${value:1:${#value}-2}
    fi
    [[ -n $(trim "$value") ]]
}

check_space() {
    local path=$1 needed=$2 probe=$1 available
    while [[ ! -d $probe ]]; do
        probe=$(dirname -- "$probe")
    done
    available=$(df -Pk -- "$probe" | awk 'END {print $4}') || fail "$path の空き容量を取得できません"
    [[ $available =~ ^[0-9]+$ && $available -ge $needed ]] ||
        fail "$path の空き容量が不足しています（必要: ${needed} KiB）"
}

# 前提チェックでは配置先を変更しない。
[[ -f $env_file && ! -L $env_file && -r $env_file ]] || fail "$env_file がありません、または読み込めません"
check_bundle "$bundle" || fail '同梱ファイルのチェックサムが一致しません'
repo=$(<"$bundle/REPO")
[[ $repo =~ ^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$ && ${repo#*/} != . && ${repo#*/} != .. ]] ||
    fail 'REPO が owner/name 形式ではありません'
version=$(<"$bundle/VERSION")
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail 'VERSION が vX.Y.Z 形式ではありません'
while IFS= read -r key || [[ -n $key ]]; do
    key=$(trim "$key")
    [[ -n $key && $key != \#* ]] || continue
    [[ $key =~ ^[a-zA-Z_][a-zA-Z0-9_]*$ ]] || fail 'required_env_keys のキー名が不正です'
    env_has_value "$key" || fail ".env の $key が未設定または空です"
done <"$bundle/required_env_keys"

destination="$opt/releases/$version"
target="releases/$version"
previous=''
serve_exists=0
if [[ -e $units/waga-serve.service || -L $units/waga-serve.service ]]; then
    serve_exists=1
fi
new_timers=()
for timer in waga-run.timer waga-digest.timer; do
    if [[ ! -e $units/$timer && ! -L $units/$timer ]]; then
        new_timers+=("$timer")
    fi
done
if [[ -L $opt/current ]]; then
    previous=$(readlink -- "$opt/current")
elif [[ -e $opt/current ]]; then
    fail "$opt/current はシンボリックリンクである必要があります"
fi
if [[ -e $destination || -L $destination ]]; then
    [[ -d $destination && ! -L $destination ]] &&
        check_bundle "$destination" && cmp -s -- "$bundle/SHA256SUMS" "$destination/SHA256SUMS" ||
        fail "$version は内容の異なる版が配置済みです"
fi
release_kib=$(du -sk -- "$bundle" | awk '{print $1}')
db_kib=0
for file in "$data/waga.db" "$data/waga.db-wal"; do
    if [[ -f $file ]]; then
        size=$(stat -c %s -- "$file")
        db_kib=$((db_kib + (size + 1023) / 1024))
    fi
done
check_space "$prefix/opt" "$((release_kib + 1024))"
check_space "$prefix/var/lib" "$((db_kib + 16384))"

# systemd が .env を読み込むため、実行ユーザーへのファイル読み取り権は不要。
if [[ $test_mode != 1 ]]; then
    id -u fcc >/dev/null 2>&1 || useradd --system --user-group --create-home --shell /bin/bash fcc
    id -u waga >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /var/lib/waga --shell /usr/sbin/nologin waga
    if [[ -z $previous ]]; then chown fcc: -- "$env_file"; fi
fi
if [[ -z $previous ]]; then chmod 0600 -- "$env_file"; fi
install -d -m 0755 -- "$opt/releases" "$units" "$sbin"
install -d -m 0750 -- "$data"
if [[ $test_mode != 1 ]]; then
    chown waga: -- "$data"
fi

stage=''
link_stage=''
update_stage=''
trap 'if [[ -n $update_stage ]]; then rm -rf -- "$update_stage"; fi; if [[ -n $stage ]]; then rm -rf -- "$stage"; fi; if [[ -n $link_stage ]]; then rm -rf -- "$link_stage"; fi' EXIT
if [[ ! -d $destination ]]; then
    stage=$(mktemp -d -- "$opt/releases/.stage.XXXXXX")
    chmod 0755 -- "$stage"
    install -d -m 0755 -- "$stage"/{bin,config,systemd}
    for name in "${payload[@]}" SHA256SUMS; do
        mode=0644
        if [[ $name == bin/waga || $name == install.sh || $name == waga-update ]]; then mode=0755; fi
        install -m "$mode" -- "$bundle/$name" "$stage/$name"
    done
    mv -T -- "$stage" "$destination"
    stage=''
fi
if [[ $previous != "$target" ]]; then
    link_stage=$(mktemp -d -- "$opt/.current.XXXXXX")
    ln -s -- "$target" "$link_stage/current"
    mv -Tf -- "$link_stage/current" "$opt/current"
fi
update_stage=$(mktemp -d -- "$sbin/.waga-update.XXXXXX")
install -m 0755 -- "$destination/waga-update" "$update_stage/waga-update"
mv -Tf -- "$update_stage/waga-update" "$sbin/waga-update"
for name in waga-digest.service waga-digest.timer waga-run.service waga-run.timer waga-serve.service fcc-server.service; do
    install -m 0644 -- "$destination/systemd/$name" "$units/$name"
done
if [[ $test_mode != 1 || ${WAGA_TEST_SYSTEMCTL:-0} == 1 ]]; then
    systemctl daemon-reload
    for timer in "${new_timers[@]}"; do
        systemctl enable "$timer"
    done
fi

run_waga() {
    if [[ $test_mode == 1 ]]; then
        "$opt/current/bin/waga" "$@"
    else
        runuser -u waga -- "$opt/current/bin/waga" "$@"
    fi
}
migration=(migrate -db "$data/waga.db")
if [[ -n $previous && $previous != "$target" ]]; then
    run_waga "${migration[@]}" -backup
else
    run_waga "${migration[@]}"
fi
[[ $(run_waga version) == "waga $version" ]] || fail 'インストール済みバイナリのバージョンが一致しません'
run_waga "${migration[@]}"

# Webサービスは新しいバイナリの配置とDBの移行が済んでから起動する。
if [[ $test_mode != 1 || ${WAGA_TEST_SYSTEMCTL:-0} == 1 ]]; then
    if [[ $serve_exists == 0 ]]; then
        systemctl enable --now waga-serve.service
    elif [[ $previous != "$target" ]] && systemctl is-active --quiet waga-serve.service; then
        systemctl restart waga-serve.service
    fi
fi

if [[ $test_mode == 1 ]]; then
    command -v fcc-server >/dev/null 2>&1 || warn 'fcc-server が PATH にありません。FCC は手動でセットアップしてください'
elif ! runuser -u fcc -- /bin/bash -lc 'command -v fcc-server' >/dev/null 2>&1; then
    warn 'fcc-server が fcc の PATH にありません。FCC は手動でセットアップしてください'
fi
printf 'waga %s を配置しました。\n' "$version"
