#!/usr/bin/env bash
# Run every script test; exits non-zero if any fails. Local only: no network.
set -u
dir=$(cd "$(dirname "$0")" && pwd)
status=0
for t in "$dir"/test-*.sh; do
  echo "${t##*/}"
  "$t" || status=1
done
exit $status
