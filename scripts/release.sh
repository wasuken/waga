#!/usr/bin/env bash
set -euo pipefail

version=${VERSION:-}
if [[ ! $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    printf 'VERSION を vX.Y.Z 形式で指定してください。\n' >&2
    exit 1
fi

source scripts/github-repo.sh
if ! repo=$(github_repo); then
    printf 'エラー: origin から GitHub の owner/name を取得できません\n' >&2
    exit 1
fi

dist=${DIST_DIR:-dist}
mkdir -p -- "$dist"
stage=$(mktemp -d -- "$dist/.waga-release.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
name=waga-$version
release="$stage/$name"
mkdir -p -- "$release"/{bin,config,systemd}
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-X main.version=$version" -o "$release/bin/waga" ./cmd/waga
install -m 0755 install.sh scripts/waga-update "$release/"
install -m 0644 .env.example required_env_keys "$release/"
install -m 0644 config/settings.example.sql config/sources.seed.sql "$release/config/"
install -m 0644 systemd/{waga-digest.service,waga-digest.timer,waga-run.service,waga-run.timer,waga-serve.service,fcc-server.service} "$release/systemd/"
printf '%s\n' "$version" >"$release/VERSION"
printf '%s\n' "$repo" >"$release/REPO"
(
    cd -- "$release"
    sha256sum config/sources.seed.sql >SHA256SUMS.seed
    sha256sum .env.example REPO SHA256SUMS.seed VERSION bin/waga config/settings.example.sql config/sources.seed.sql \
        install.sh required_env_keys waga-update systemd/fcc-server.service systemd/waga-run.service systemd/waga-run.timer \
        systemd/waga-serve.service systemd/waga-digest.service systemd/waga-digest.timer >SHA256SUMS
)
tar -C "$stage" -czf "$stage/$name.tar.gz" "$name"
(cd -- "$stage" && sha256sum "$name.tar.gz" >SHA256SUMS)
mv -f -- "$stage/$name.tar.gz" "$stage/SHA256SUMS" "$dist/"
printf '%s\n' "$dist/$name.tar.gz" "$dist/SHA256SUMS"
