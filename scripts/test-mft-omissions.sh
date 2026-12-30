#!/usr/bin/env bash
# Run the controller MFT omission cases and retain Go's JSON log.
set -euo pipefail

if (( $# != 1 )); then
    printf 'Usage: %s <absolute-path-to-json-log>\n' "$0" >&2
    exit 2
fi
log=$1
if [[ $log != /* ]]; then
    log="$PWD/$log"
fi
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
for tool in go jq mkntfs ntfscp sfdisk cmp; do
    command -v "$tool" >/dev/null || { printf 'Missing dependency: %s\n' "$tool" >&2; exit 1; }
done
test -x /usr/bin/python3
go test -json -count=1 -short=false ./internal/controller \
  -run '^TestOfflinePrecopyFallsBackOnMFTDifferences$' | tee "$log"
jq -se '
  [ .[] | select(.Action == "pass" and .Test != null) | .Test ] as $passed
  | [
      "TestOfflinePrecopyFallsBackOnMFTDifferences",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/named-stream",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/nonresident-64k",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/partition-gap",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/resident-and-gap",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/false-positive",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/omission-and-false-positive",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/native-4k",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/corrupt-usa-4k",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/native-4k-match",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/nonresident-4k",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/nonresident-extension-4k",
      "TestOfflinePrecopyFallsBackOnMFTDifferences/nonresident-truncation-4k"
    ] - $passed == []
' "$log"
