#!/usr/bin/env bash
set -euo pipefail

# Run in the directory downloaded from the verification job.
assets=(board-linux-amd64 board-linux-arm64 SHA256SUMS)
sha256sum board-linux-amd64 board-linux-arm64 | diff -u SHA256SUMS -

# Publishing through the GitHub UI can create the tag and release together.
# List releases so a failed lookup cannot be mistaken for an absent release.
release=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" |
  jq -c --arg tag "$TAG" '.[] | select(.tag_name == $tag) |
    if .draft then error("Refusing to publish a draft release") else . end')

tag_commit=$(gh api "repos/$GITHUB_REPOSITORY/commits/tags/$TAG" --jq .sha)
if [[ "$tag_commit" != "$TESTED_COMMIT" ]]; then
  echo "Tag no longer points at the tested commit" >&2
  exit 1
fi

if [[ -z "$release" ]]; then
  gh release create "$TAG" --repo "$GITHUB_REPOSITORY" --verify-tag \
    --title "Board $TAG" --generate-notes "${assets[@]}"
  exit 0
fi

# Check every existing file before uploading anything. Never replace a
# published asset, even if a concurrent upload wins the race.
missing=()
for file in "${assets[@]}"; do
  digest=$(jq -r --arg file "$file" '.assets[] | select(.name == $file) |
    if .state == "uploaded" and (.digest // "") != "" then .digest
    else error("Incomplete or unverifiable asset: " + $file) end' <<<"$release")
  if [[ -z "$digest" ]]; then
    missing+=("$file")
  elif [[ "$digest" != "sha256:$(sha256sum "$file" | cut -d' ' -f1)" ]]; then
    echo "Refusing to replace $file on $TAG: SHA-256 mismatch" >&2
    exit 1
  fi
done

if (( ${#missing[@]} )); then
  if jq -e '.immutable' <<<"$release" >/dev/null; then
    echo "Cannot add missing assets to immutable release $TAG" >&2
    exit 1
  fi
  gh release upload "$TAG" --repo "$GITHUB_REPOSITORY" "${missing[@]}"
else
  echo "All assets already match $TAG"
fi
