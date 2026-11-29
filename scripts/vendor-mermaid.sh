#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
assets="$root/cmd/waga/static"
version=$(<"$assets/mermaid.VERSION")
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 1
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

curl -fsSL --proto '=https' "https://registry.npmjs.org/mermaid/-/mermaid-$version.tgz" -o "$work/package.tgz"
tar -xOzf "$work/package.tgz" package/dist/mermaid.min.js >"$work/mermaid.min.js"
tar -xOzf "$work/package.tgz" package/LICENSE >"$work/mermaid.LICENSE"
tar -xOzf "$work/package.tgz" package/THIRD_PARTY_NOTICES >"$work/mermaid.THIRD_PARTY_NOTICES"
(cd "$work" && sha256sum --strict -c "$assets/mermaid.SHA256SUMS")
install -m 0644 -- "$work"/mermaid.{min.js,LICENSE,THIRD_PARTY_NOTICES} "$assets/"
