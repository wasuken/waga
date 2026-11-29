#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
mkdir -p "$work/repo/scripts" "$work/tools"
cp Makefile "$work/repo/"
cp scripts/{publish,release,github-repo}.sh "$work/repo/scripts/"
export WAGA_REAL_GIT="$(command -v git)"
export WAGA_PUBLISH_TEST_LOG="$work/gh.log"
cat >"$work/tools/git" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == ls-remote ]]; then
    [[ $* == "ls-remote --refs origin refs/heads/main refs/tags/${WAGA_EXPECTED_VERSION:-v0.0.3}" ]]
    printf '%s\trefs/heads/main\n' "$WAGA_REMOTE_HEAD"
    if [[ ${WAGA_REMOTE_TAG:-0} == 1 ]]; then
        printf '%s\trefs/tags/v0.0.3\n' "$WAGA_REMOTE_HEAD"
    fi
else
    exec "$WAGA_REAL_GIT" "$@"
fi
STUB
cat >"$work/tools/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$WAGA_PUBLISH_TEST_LOG"
exit 1
STUB
chmod +x "$work/tools/git" "$work/tools/gh"
export PATH="$work/tools:$PATH"
cd -- "$work/repo"
git init -q -b main
git add Makefile scripts
git -c user.name=Test -c user.email=test@example.invalid commit -qm '公開テスト'
git remote add origin git@github.com:test-org/waga.git
head=$(git rev-parse HEAD)
export WAGA_REMOTE_HEAD="$head"

nothing_created() {
    [[ ! -e dist && ! -e $WAGA_PUBLISH_TEST_LOG ]] || fail '事前チェックが成果物を作成したか gh を呼び出しました'
}
expect_failure() {
    local version=$1 message=$2
    if make publish VERSION="$version" DRY_RUN=0 >"$work/output" 2>&1; then
        fail "事前チェックが成功しました ($message)"
    fi
    grep -Fq "$message" "$work/output" || fail "エラー理由 ($message)"
    nothing_created
}

git remote set-url origin https://example.invalid/test-org/waga.git
if make release VERSION=v0.0.3 >"$work/output" 2>&1; then
    fail 'GitHub 以外の origin からリリースが作成された'
fi
grep -Fq 'GitHub の owner/name' "$work/output" || fail 'リリースの origin 検証'
nothing_created
git remote set-url origin git@github.com:test-org/waga.git

expect_failure '' 'vX.Y.Z'
expect_failure '0.0.3' 'vX.Y.Z'
printf '未追跡\n' >dirty
expect_failure v0.0.3 '未コミット'
rm -- dirty
WAGA_REMOTE_HEAD=0000000000000000000000000000000000000000 expect_failure v0.0.3 'push されていません'
git tag v0.0.3
expect_failure v0.0.3 'ローカルに存在'
git tag -d v0.0.3 >/dev/null
WAGA_REMOTE_TAG=1 expect_failure v0.0.3 'origin に存在'

make publish VERSION=v0.0.3 DRY_RUN=1 >"$work/output"
grep -Fq 'gh release create v0.0.3 dist/waga-v0.0.3.tar.gz dist/SHA256SUMS' "$work/output" || fail 'DRY_RUN の公開コマンド'
grep -Fq "gh release view v0.0.3" "$work/output" || fail 'DRY_RUN の確認コマンド'
nothing_created
expect_auto_version() {
    local version=$1
    env -u VERSION -u MAKEFLAGS -u MFLAGS WAGA_EXPECTED_VERSION="$version" make publish DRY_RUN=1 >"$work/output"
    grep -Fxq "VERSION=$version" "$work/output" || fail "自動選択の VERSION ($version)"
    grep -Fq "gh release create $version dist/waga-$version.tar.gz dist/SHA256SUMS" "$work/output" ||
        fail "自動選択の公開コマンド ($version)"
    nothing_created
}

expect_auto_version v0.0.1
git tag test
git tag v1
expect_auto_version v0.0.1
git tag v0.0.3
expect_auto_version v0.0.4
git tag v0.0.9
git tag v0.0.10
expect_auto_version v0.0.11
git tag v0.0.99
expect_auto_version v0.0.100
printf 'PASS: publish の事前チェック、DRY_RUN、自動バージョン選択\n'
