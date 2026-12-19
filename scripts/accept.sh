#!/bin/bash
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted && $RUNNER_OS == macOS ]]

(cd dist && shasum -a 256 -c checksums.txt)
shopt -s nullglob
archives=(dist/cpm_*_darwin_arm64.tar.gz dist/cpm_*_darwin_amd64.tar.gz)
[[ ${#archives[@]} == 2 ]]

for arch in arm64 amd64; do
  archive=(dist/cpm_*_darwin_"$arch".tar.gz)
  [[ ${#archive[@]} == 1 ]]
  contents=$(tar -tzf "${archive[0]}" | LC_ALL=C sort)
  [[ $contents == $'LICENSE\nREADME.md\ncpm' ]]
  binary="$RUNNER_TEMP/cpm-$arch"
  tar -xOf "${archive[0]}" cpm > "$binary"
  chmod +x "$binary"
  file "$binary" | grep -F "${arch/amd64/x86_64}"
done

host_arch=$(uname -m)
host_arch=${host_arch/x86_64/amd64}
binary="$RUNNER_TEMP/cpm-$host_arch"
if [[ -n ${EXPECTED_VERSION:-} || -n ${EXPECTED_COMMIT:-} ]]; then
  expected_version=${EXPECTED_VERSION#v}
  "$binary" version --json | jq -e --arg version "$expected_version" --arg commit "${EXPECTED_COMMIT:-}" \
    '.version == $version and .commit == $commit' >/dev/null
else
  "$binary" version --json | jq -e '.version != "" and .commit != ""' >/dev/null
fi
