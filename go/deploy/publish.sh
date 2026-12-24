#!/usr/bin/env bash
# Publishes the release of one commit and removes old ones (release.yml):
#   publish.sh DIR COMMIT
# DIR holds what build.sh wrote. gh needs GH_TOKEN (contents: write) and
# GH_REPO.
set -euo pipefail

keep=30

[ $# -eq 2 ] || { echo "usage: publish.sh DIR COMMIT" >&2; exit 2; }
dir=$1
commit=$2
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "publish: not a full commit id: $commit" >&2; exit 2; }
tag=go-$commit

(cd "$dir" && sha256sum -c SHA256SUMS)

# A published release is never replaced: a server may run its binary. gh
# publishes a release only once every file is up, so a draft is what a run
# that was cut off left behind, and it is made again.
draft=$(gh release view "$tag" --json isDraft --jq .isDraft) || draft=missing
if [ "$draft" = false ]; then
    # Left as it is, but it has to hold what this run built and tested: a server
    # runs it, and a build of one commit is the same bytes every time.
    there=$(mktemp -d)
    trap 'rm -rf "$there"' EXIT
    gh release download "$tag" --dir "$there" --pattern klog-linux-amd64 --pattern SHA256SUMS
    for f in klog-linux-amd64 SHA256SUMS; do
        cmp "$dir/$f" "$there/$f" || {
            echo "publish: $tag is already published, and its $f is not the one this run built: do not deploy it" >&2
            exit 1
        }
    done
    echo "publish: $tag is already published with these files, and is left as it is"
else
    if [ "$draft" = true ]; then gh release delete "$tag" --yes; fi
    gh release create "$tag" "$dir/klog-linux-amd64" "$dir/SHA256SUMS" \
        --target "$commit" --title "$tag" --prerelease --latest=false \
        --notes "The Go build of Klog at $commit, for linux/amd64. SHA256SUMS shows that a download is whole, not who built it. To build it again: go/deploy/build.sh, with the Go release go.mod names."
fi

# Keep the newest $keep releases of this kind, with their tags. Other releases
# are not touched, and neither are drafts, which may be another run's upload in
# progress. Two runs may prune at once, so one that is already gone is no
# failure.
releases=$(gh release list --limit 1000 --json publishedAt,tagName,isDraft --jq '.[] | [.publishedAt, .tagName, .isDraft] | @tsv')
old=$(printf '%s\n' "$releases" |
    { grep -E $'\tgo-[0-9a-f]{40}\tfalse$' || true; } |
    LC_ALL=C sort -r | tail -n +$((keep + 1)) | cut -f2)
for t in $old; do
    gh release delete "$t" --cleanup-tag --yes || echo "::warning::could not delete the old release $t"
done
