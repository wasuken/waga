#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'エラー: %s\n' "$*" >&2; exit 1; }

version_pattern='^v[0-9]+\.[0-9]+\.[0-9]+$'
version=${VERSION:-}
if [[ -z $version ]]; then
    # Makefile は未指定でも空の VERSION を export する。明示的な VERSION= は拒否する。
    make_flags=${MAKEFLAGS:-}
    if [[ $make_flags == *' -- '* && " ${make_flags##* -- } " == *' VERSION= '* ]]; then
        fail 'VERSION を vX.Y.Z 形式で指定してください'
    fi
    tags=$(git tag --list | LC_ALL=C sort -V) || fail 'タグの一覧を取得できません'
    latest=''
    while IFS= read -r tag; do
        if [[ $tag =~ $version_pattern ]]; then
            latest=$tag
        fi
    done <<<"$tags"
    version=v0.0.1
    if [[ -n $latest ]]; then
        patch=${latest##*.}
        patch=${patch#"${patch%%[!0]*}"}
        # 末尾の9から繰り上げ、Bashの整数範囲を超えるパッチ番号にも対応する。
        zeros=''
        while [[ $patch == *9 ]]; do
            patch=${patch%9}
            zeros+=0
        done
        digit=${patch: -1}
        version="${latest%.*}.${patch%?}$(( ${digit:-0} + 1 ))$zeros"
    fi
fi
[[ $version =~ $version_pattern ]] || fail 'VERSION を vX.Y.Z 形式で指定してください'
printf 'VERSION=%s\n' "$version"
status=$(git status --porcelain --untracked-files=all) || fail '作業ツリーを確認できません'
[[ -z $status ]] || fail '作業ツリーに未コミットの変更があります'
head=$(git rev-parse HEAD) || fail 'HEAD を確認できません'
branch=$(git symbolic-ref --quiet HEAD) || fail 'ブランチ上で実行してください'
if git show-ref --verify --quiet "refs/tags/$version"; then
    fail "タグ $version はローカルに存在します"
fi
remote_refs=$(git ls-remote --refs origin "$branch" "refs/tags/$version") || fail 'origin のブランチとタグを確認できません'
pushed=0
while IFS=$'\t' read -r oid ref; do
    case $ref in
        "refs/tags/$version") fail "タグ $version は origin に存在します" ;;
        "$branch") [[ $oid != "$head" ]] || pushed=1 ;;
    esac
done <<<"$remote_refs"
[[ $pushed == 1 ]] || fail 'HEAD が origin の同名ブランチに push されていません'

source scripts/github-repo.sh
repo=$(github_repo) || fail 'origin から GitHub の owner/name を取得できません'
archive="waga-$version.tar.gz"
create=(gh release create "$version" "dist/$archive" dist/SHA256SUMS --title "$version" --generate-notes --target "$head" --repo "$repo")
view=(gh release view "$version" --repo "$repo")
if [[ ${DRY_RUN:-0} == 1 ]]; then
    printf '%s\n' 'go vet ./...' 'go test -race -count=1 ./...' "make release VERSION=$version" '(cd dist && sha256sum -c SHA256SUMS)'
    printf '%q ' "${create[@]}"
    printf '\n'
    printf '%q ' "${view[@]}"
    printf '\n'
    exit 0
fi

go vet ./...
go test -race -count=1 ./...
DIST_DIR=dist make release VERSION="$version"
(cd dist && sha256sum -c SHA256SUMS)
"${create[@]}"
"${view[@]}"
