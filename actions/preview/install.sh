#!/usr/bin/env bash
# Puts the released marquire of VERSION on the PATH, after checking it against the release's sums.
set -euo pipefail

: "${VERSION:?}" "${RUNNER_TEMP:?}" "${GITHUB_PATH:?}"

case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) platform=linux_amd64 ;;
  Linux-aarch64) platform=linux_arm64 ;;
  Darwin-x86_64) platform=darwin_amd64 ;;
  Darwin-arm64) platform=darwin_arm64 ;;
  *) echo "::error::no marquire release for $(uname -s) $(uname -m)"; exit 1 ;;
esac

dir="$RUNNER_TEMP/marquire"
mkdir -p "$dir"
cd "$dir"
base="https://github.com/harehare/marquire/releases/download/$VERSION"
file="marquire_$platform.tar.gz"
curl -fsSL --retry 3 -o "$file" "$base/$file"
curl -fsSL --retry 3 -o SHA256SUMS "$base/SHA256SUMS"
if command -v sha256sum >/dev/null; then sum=(sha256sum); else sum=(shasum -a 256); fi
grep " $file\$" SHA256SUMS | "${sum[@]}" -c -
tar -xzf "$file" marquire
echo "$dir" >>"$GITHUB_PATH"
