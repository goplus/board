#!/usr/bin/env bash
set -euo pipefail

publish="$(cd "$(dirname "$0")" && pwd)/publish-release.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export GITHUB_REPOSITORY=example/board TAG=v1.0.0 TESTED_COMMIT=abc123
printf amd64 > board-linux-amd64
printf arm64 > board-linux-arm64
sha256sum board-linux-amd64 board-linux-arm64 > SHA256SUMS

# Simulate two pages of releases and record every attempted write.
gh() {
  case "$*" in
    "api --paginate repos/$GITHUB_REPOSITORY/releases?per_page=100")
      echo '[{"tag_name":"v2.0.0","draft":true}]'
      cat releases.json ;;
    "api repos/$GITHUB_REPOSITORY/commits/tags/$TAG --jq .sha")
      echo "${REMOTE_COMMIT:-$TESTED_COMMIT}" ;;
    *) echo "$*" >> writes ;;
  esac
}
export -f gh

expect() {
  local result=ok
  : > writes
  "$publish" >log 2>&1 || result=error
  if [[ "$result" != "$1" || "$(cat writes)" != "${2:-}" ]]; then
    cat log writes >&2
    echo "Expected $*, got $result at line ${BASH_LINENO[0]}" >&2
    exit 1
  fi
}

release() {
  local file
  for file in "$@"; do
    sha256sum "$file"
  done | jq -Rsc --arg tag "$TAG" '[{tag_name: $tag, assets:
    [split("\n")[] | select(length > 0) | split("  ") |
      {name: .[1], state: "uploaded", digest: ("sha256:" + .[0])}]}]' > releases.json
}

files="board-linux-amd64 board-linux-arm64 SHA256SUMS"
expect error # Failed API request, no releases.json yet.
echo '[]' > releases.json
expect ok "release create $TAG --repo $GITHUB_REPOSITORY --verify-tag --title Board $TAG --generate-notes $files"
REMOTE_COMMIT=moved expect error
release
expect ok "release upload $TAG --repo $GITHUB_REPOSITORY $files"
release board-linux-amd64
expect ok "release upload $TAG --repo $GITHUB_REPOSITORY board-linux-arm64 SHA256SUMS"
release board-linux-amd64 board-linux-arm64 SHA256SUMS
expect ok

# A conflict on the last file must stop the entire upload.
echo '[{"tag_name":"v1.0.0","assets":[{"name":"SHA256SUMS","state":"uploaded","digest":"sha256:bad"}]}]' > releases.json
expect error
echo '[{"tag_name":"v1.0.0","assets":[{"name":"SHA256SUMS","state":"starter"}]}]' > releases.json
expect error
echo '[{"tag_name":"v1.0.0","assets":[{"name":"SHA256SUMS","state":"uploaded","digest":""}]}]' > releases.json
expect error
echo '[{"tag_name":"v1.0.0","immutable":true,"assets":[]}]' > releases.json
expect error
echo '[{"tag_name":"v1.0.0","draft":true,"assets":[]}]' > releases.json
expect error
release
printf tampered > board-linux-amd64
expect error
