# Shared helpers for the script tests. Sourced, not run.
# Everything happens in a fresh temporary directory; nothing touches the
# network, the real runtime folder, ~/.ssh or any real configuration.

set -u

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d "${TMPDIR:-/tmp}/ronimis-test.XXXXXX")
trap 'rm -rf "$T"' EXIT

# Test repositories must not pick up the developer's own git configuration.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS

PASSED=0
FAILED=0
ok() { PASSED=$((PASSED + 1)); echo "  ok   $*"; }
bad() { FAILED=$((FAILED + 1)); echo "  FAIL $*"; }
check() { # check <description> <command...>
  local d=$1; shift
  if "$@"; then ok "$d"; else bad "$d"; fi
}
finish() {
  echo "  $PASSED passed, $FAILED failed"
  [ "$FAILED" -eq 0 ]
}

# The same URL rewrite git applies for url.<base>.insteadOf, given through the
# environment (it still applies with GIT_CONFIG_GLOBAL=/dev/null), so the
# scripts under test run unmodified against a local bare repository.
redirect() { # redirect <public url> <local bare repo>
  export GIT_CONFIG_COUNT=1
  export GIT_CONFIG_KEY_0="url.file://$2.insteadOf"
  export GIT_CONFIG_VALUE_0="$1"
}
no_redirect() { unset GIT_CONFIG_COUNT GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0; }

# A CSV shaped like the collector's output.
csv_lines() { # csv_lines <YYYYMMDD> [count]
  local d=$1 n=${2:-3} i
  local day="${d:0:4}-${d:4:2}-${d:6:2}"
  echo "timestamp,timezone,location_id,location_name,user_count,status,response"
  for ((i = 0; i < n; i++)); do
    printf '%s 10:%02d:00,+0200,3,T1,%d,success,"{""location_id"":3,""total"":%d}"\n' "$day" "$i" "$((i + 5))" "$((i + 5))"
  done
}

# mkrepo <bare dir> <entry...>: a bare repository whose main branch has one
# commit holding exactly the given entries. An entry is MODE:PATH:CONTENT
# (PATH may hold colons, CONTENT may not); CONTENT "csv" makes a CSV for the
# date in the file name, "big=N" N zero bytes, anything else is used as it is
# (a symlink target for 120000, a commit id for 160000).
mkrepo() {
  local dir=$1; shift
  git init -q --bare "$dir"
  git -C "$dir" symbolic-ref HEAD refs/heads/main
  git -C "$dir" config uploadpack.allowFilter true
  local idx="$T/index.$RANDOM$RANDOM" e mode path content obj tree commit d
  for e in "$@"; do
    mode=${e%%:*}; e=${e#*:}
    path=${e%:*}; content=${e##*:}
    case $content in
      csv) d=${path##*gym-stats-}; d=${d%%.csv*}
           obj=$(csv_lines "${d:0:8}" | git -C "$dir" hash-object -w --stdin) ;;
      big=*) obj=$(head -c "${content#big=}" /dev/zero | git -C "$dir" hash-object -w --stdin) ;;
      *) if [ "$mode" = 160000 ]; then obj=$content
         else obj=$(printf '%s' "$content" | git -C "$dir" hash-object -w --stdin); fi ;;
    esac
    GIT_INDEX_FILE=$idx git -C "$dir" update-index --add --cacheinfo "$mode,$obj,$path"
  done
  tree=$(GIT_INDEX_FILE=$idx git -C "$dir" write-tree)
  commit=$(git -C "$dir" commit-tree -m "test data" "$tree")
  git -C "$dir" update-ref refs/heads/main "$commit"
  rm -f "$idx"
}

# A path with a newline and a would-be workflow command in it.
EVIL_PATH=$'2025/gym-stats-20251003.csv\n::warning::injected'

# The tree cases both fetch-data.sh and backup.sh must agree on. Each line:
# name|expected (accept/reject)|reason both must log (grep -E, may hold |)|entries separated by spaces
# (fetch-data.sh does not even download a blob over 20 MiB, so it cannot
# tell its size: "unknown size").
TREE_CASES=(
  "proper tree|accept||100644:2025/gym-stats-20251003.csv:csv 100644:2026/gym-stats-20260101.csv:csv"
  "symlink|reject|not a regular file: 2025/gym-stats-20251004.csv|100644:2025/gym-stats-20251003.csv:csv 120000:2025/gym-stats-20251004.csv:../../etc/passwd"
  "extra file|reject|unexpected path: (README\.md|\(a name that is not shown\))|100644:2025/gym-stats-20251003.csv:csv 100644:README.md:hello"
  "file outside its year folder|reject|not in its year's folder|100644:2025/gym-stats-20260101.csv:csv"
  "executable file|reject|not a regular file|100755:2025/gym-stats-20251003.csv:csv"
  "submodule|reject|not a regular file: 2025/gym-stats-20251004.csv|100644:2025/gym-stats-20251003.csv:csv 160000:2025/gym-stats-20251004.csv:0123456789abcdef0123456789abcdef01234567"
  "nested folder|reject|unexpected path|100644:2025/x/gym-stats-20251003.csv:csv"
  "file over 20 MiB|reject|over 20 MiB|unknown size|100644:2025/gym-stats-20251003.csv:csv 100644:2025/gym-stats-20251004.csv:big=22020096"
  "empty tree|reject|no data files|"
)
# 26 files just under 20 MiB each: over 500 MiB together.
sum_case() {
  local e="" i
  for ((i = 1; i <= 26; i++)); do
    e="$e 100644:2025/gym-stats-202510$(printf '%02d' "$i").csv:big=20971519"
  done
  echo "total over 500 MiB|reject|over 500 MiB|${e# }"
}
TREE_CASES+=("$(sum_case)")
