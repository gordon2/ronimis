#!/usr/bin/env bash
# fetch-data.sh and backup.sh carry the same tree check: hold both to the same
# cases. backup.sh is exercised on its fresh-clone path, the one that checks a
# remote tree before checking it out.
. "$(dirname "$0")/lib.sh"

DATA_HTTPS="https://github.com/gordon2/ronimis-data.git"
DATA_SSH="ssh://git@github.com/gordon2/ronimis-data.git"

fetch() { # fetch <bare> <out>
  redirect "$DATA_HTTPS" "$1"
  "$ROOT/scripts/fetch-data.sh" "$2" > "$T/out" 2>&1
  local rc=$?
  no_redirect
  return $rc
}

backup_fresh() { # backup_fresh <bare> <home>
  local h=$2
  mkdir -p "$h/Library/Application Support/ronimis" "$h/.ssh"
  printf 'API_TOKEN=FAKE-not-a-real-token-1234\n' > "$h/Library/Application Support/ronimis/gym-config.env"
  printf 'not a key\n' > "$h/.ssh/ronimis_data_deploy"
  redirect "$DATA_SSH" "$1"
  HOME="$h" "$ROOT/backup.sh" > "$T/out" 2>&1
  local rc=$?
  no_redirect
  return $rc
}

n=0
for c in "${TREE_CASES[@]}"; do
  n=$((n + 1))
  name=${c%%|*}; rest=${c#*|}
  want=${rest%%|*}; rest=${rest#*|}
  entries=${rest##*|}; reason=${rest%|*}
  read -r -a list <<< "$entries"
  mkrepo "$T/repo$n.git" ${list[@]+"${list[@]}"}

  fetch "$T/repo$n.git" "$T/out$n" && got=accept || got=reject
  check "fetch-data: $name → $want" [ "$got" = "$want" ]
  if [ "$want" = reject ]; then
    check "fetch-data: $name — logs the reason" grep -q -E "$reason" "$T/out"
    check "fetch-data: $name leaves no files" [ -z "$(ls -A "$T/out$n" 2> /dev/null)" ]
  fi

  backup_fresh "$T/repo$n.git" "$T/home$n" && got=accept || got=reject
  check "backup: $name → $want" [ "$got" = "$want" ]
  if [ "$want" = reject ]; then
    check "backup: $name — logs the reason" grep -q -E "$reason" "$T/out"
    check "backup: $name leaves no working copy" [ ! -e "$T/home$n/Library/Application Support/ronimis/.backup-data" ]
  fi
done

# The old flat layout: the upload accepts it (and moves it), the build does not.
mkrepo "$T/flat.git" "100644:gym-stats-20251003.csv:csv" "100644:gym-stats-20251004.csv:csv"
fetch "$T/flat.git" "$T/outflat" && got=accept || got=reject
check "fetch-data: flat layout → reject" [ "$got" = reject ]
backup_fresh "$T/flat.git" "$T/homeflat" && got=accept || got=reject
check "backup: flat layout → accept" [ "$got" = accept ]

# A crafted path must not reach the log as a workflow command.
mkrepo "$T/evil.git" "100644:$EVIL_PATH:csv"
fetch "$T/evil.git" "$T/outevil" && got=accept || got=reject
check "fetch-data: path with a newline → reject" [ "$got" = reject ]
check "fetch-data: the crafted path is logged defused" grep -q 'csv???warning??injected' "$T/out"
check "fetch-data: no workflow command in its output" eval '! grep -q "^::" "$T/out"'
backup_fresh "$T/evil.git" "$T/homeevil" && got=accept || got=reject
check "backup: path with a newline → reject" [ "$got" = reject ]
check "backup: no workflow command in its output" eval '! grep -q "^::" "$T/out"'

finish
