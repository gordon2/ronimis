#!/usr/bin/env bash
# fetch-data.sh beyond the shared tree cases: what it writes and where.
. "$(dirname "$0")/lib.sh"

mkrepo "$T/data.git" "100644:2025/gym-stats-20251003.csv:csv" "100644:2026/gym-stats-20260101.csv:csv"
redirect "https://github.com/gordon2/ronimis-data.git" "$T/data.git"
unset RUNNER_TEMP
export TMPDIR="$T"

"$ROOT/scripts/fetch-data.sh" "$T/csv" > "$T/out" 2>&1
check "proper tree is fetched" [ $? -eq 0 ]
check "output is flat: exactly the two CSVs" [ "$(cd "$T/csv" && ls -A | tr '\n' ' ')" = "gym-stats-20251003.csv gym-stats-20260101.csv " ]
check "file content is the committed content" cmp -s "$T/csv/gym-stats-20251003.csv" <(csv_lines 20251003)
check "data commit is logged" grep -q "^data commit: [0-9a-f]\{40\}" "$T/out"
check "no temporary clone is left behind" [ -z "$(ls -A "$T" | grep '^fetch-data\.')" ]

mkdir "$T/busy" && touch "$T/busy/leftover"
"$ROOT/scripts/fetch-data.sh" "$T/busy" > "$T/out" 2>&1
check "non-empty output directory → reject" [ $? -ne 0 ]

ln -s "$T/elsewhere" "$T/link"
"$ROOT/scripts/fetch-data.sh" "$T/link" > "$T/out" 2>&1
check "symlinked output directory → reject" [ $? -ne 0 ]

finish
