#!/usr/bin/env bash
# Writes the PR under review to pr-review/ in the workspace, as data for the
# model: diff.patch (diffstat and patch against the merge base) and head/ (the
# files at the PR head). Nothing in pr-review/ is run. A symlink in the PR
# becomes a plain file that holds the link target. The diff uses the Git
# attributes of the base branch, so a PR cannot hide a file from the patch.
#
# Required env: HEAD_SHA (full commit SHA of the PR head), BASE_REF (base
# branch of the PR).
set -euo pipefail

: "${HEAD_SHA:?}" "${BASE_REF:?}"

OUT=pr-review

if ! [[ "$HEAD_SHA" =~ ^[0-9a-f]{40}$ ]]; then
  echo "::error::HEAD_SHA is not a full commit SHA."
  exit 1
fi

git fetch --quiet --no-tags origin "refs/heads/$BASE_REF"
BASE_SHA="$(git rev-parse FETCH_HEAD)"
git fetch --quiet --no-tags origin "$HEAD_SHA"

mkdir -p "$OUT/head"
git --attr-source="$BASE_SHA" diff --no-color --no-ext-diff --no-textconv --stat --patch \
  "$BASE_SHA...$HEAD_SHA" > "$OUT/diff.patch"

INDEX="$(mktemp -d)/index"
GIT_INDEX_FILE="$INDEX" git read-tree "$HEAD_SHA"
GIT_INDEX_FILE="$INDEX" GIT_LFS_SKIP_SMUDGE=1 \
  git -c core.symlinks=false checkout-index --all --prefix="$OUT/head/"
