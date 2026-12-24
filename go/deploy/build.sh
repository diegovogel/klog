#!/usr/bin/env bash
# Builds the release binary (release.yml, and the go job of tests.yml):
#   build.sh OUTDIR COMMIT
# OUTDIR gets klog-linux-amd64 and SHA256SUMS. The binary depends on nothing
# but the sources, the commit and the Go release that go.mod's toolchain line
# names, so anyone can build it again and compare checksums.
set -euo pipefail

fail() { echo "build: $*" >&2; exit 1; }

[ $# -eq 2 ] || { echo "usage: build.sh OUTDIR COMMIT" >&2; exit 2; }
commit=$2
[[ $commit =~ ^[0-9a-f]{40}$ ]] || fail "not a full commit id: $commit"
src=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$1"
out=$(cd "$1" && pwd)

# Every setting that changes the output, so none comes from whoever runs this.
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v1 GOEXPERIMENT= GOFIPS140=off
export GOENV=off GOFLAGS=-mod=vendor GOWORK=off GOPROXY=off GOTOOLCHAIN=local

want=$(awk '$1 == "toolchain" { print $2 }' "$src/go.mod")
have=$(cd "$src" && go env GOVERSION)
[ -n "$want" ] && [ "$want" = "$have" ] || fail "go.mod's toolchain line names '$want', and this Go is $have"

# build SOURCEDIR OUTPUT
build() {
    (cd "$1" && go build -trimpath -buildvcs=false \
        -ldflags "-X github.com/diegovogel/klog/internal/cli.Version=$commit" -o "$2" ./cmd/klog)
}
build "$src" "$out/klog-linux-amd64"

# The same bytes again, from a copy of the sources in another folder with an
# empty build cache: a second build from the same cache would prove nothing.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp -R "$src" "$tmp/src"
GOCACHE="$tmp/cache" build "$tmp/src" "$tmp/klog"
cmp "$out/klog-linux-amd64" "$tmp/klog" || fail "two builds of the same sources differ"

kind=$(file -b "$out/klog-linux-amd64")
case $kind in
*x86-64*"statically linked"*) ;;
*) fail "not a static x86-64 binary: $kind" ;;
esac

(cd "$out" && sha256sum klog-linux-amd64 >SHA256SUMS)
cat "$out/SHA256SUMS"
