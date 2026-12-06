#!/usr/bin/env bash
# backup.sh against local bare repositories, with a made-up home folder, a
# made-up gym-config.env and a stand-in for curl. Nothing leaves the machine:
# both GitHub addresses are rewritten to local paths.
. "$(dirname "$0")/lib.sh"

DATA_SSH="ssh://git@github.com/gordon2/ronimis-data.git"
OLD_SSH="ssh://git@github.com/gordon2/ronimis.git"
DISPATCH_URL="https://api.github.com/repos/gordon2/ronimis/actions/workflows/pages.yml/dispatches"
# Made-up values; the slash and plus give them distinct JSON and URL forms.
FAKE_TOKEN='FAKE/tok+en-1234567890'
FAKE_TOKEN_JSON='FAKE\/tok+en-1234567890'
FAKE_TOKEN_URL='FAKE%2Ftok%2Ben-1234567890'
FAKE_SESSION='FAKEsession0987654321'

mkdir -p "$T/bin"
cat > "$T/bin/curl" << 'EOF'
#!/bin/sh
printf '%s\n' "$@" >> "$CURL_LOG"
printf '%s' "${CURL_CODE:-204}"
EOF
chmod +x "$T/bin/curl"

# point <data repo>: both GitHub addresses go to local paths; the old one to a
# path that does not exist, so a missed switch fails offline.
point() {
  export GIT_CONFIG_COUNT=2
  export GIT_CONFIG_KEY_0="url.file://$1.insteadOf" GIT_CONFIG_VALUE_0="$DATA_SSH"
  export GIT_CONFIG_KEY_1="url.file://$T/no-such-repo.git.insteadOf" GIT_CONFIG_VALUE_1="$OLD_SSH"
}

new_home() { # new_home <name>: sets H, RTD, BKD
  H="$T/$1"
  RTD="$H/Library/Application Support/ronimis"
  BKD="$RTD/.backup-data"
  mkdir -p "$RTD" "$H/.config/ronimis" "$H/.ssh"
  chmod 700 "$H/.config/ronimis" "$H/.ssh"
  # Never used (the addresses are local), but backup.sh requires it to exist.
  printf 'not a key\n' > "$H/.ssh/ronimis_data_deploy"
  chmod 600 "$H/.ssh/ronimis_data_deploy"
  printf 'API_TOKEN="%s"\nexport PHPSESSID=%s\nXSRF_TOKEN=short\nLOCATIONS="1:Hipodroom 3:T1"\n' \
    "$FAKE_TOKEN" "$FAKE_SESSION" > "$RTD/gym-config.env"
  printf 'Authorization: Bearer FAKE-dispatch-token\n' > "$H/.config/ronimis/github-dispatch.header"
  chmod 600 "$H/.config/ronimis/github-dispatch.header"
}

RC=0
run_backup() { # sets RC
  : > "$T/curl.log"
  CURL_LOG="$T/curl.log" HOME="$H" PATH="$T/bin:$PATH" "$ROOT/backup.sh" > "$T/out" 2>&1
  RC=$?
}

remote_head() { git -C "$1" rev-parse refs/heads/main; }
local_head() { git -C "$BKD" rev-parse HEAD; }
remote_files() { git -C "$1" ls-tree -r --name-only refs/heads/main | tr '\n' ' '; }
logged() { grep -q -F -e "$1" "$T/out"; }
leaks() { grep -q -F -e "$FAKE_TOKEN" -e "$FAKE_TOKEN_JSON" -e "$FAKE_TOKEN_URL" -e "$FAKE_SESSION" "$T/out"; }
curl_called() { [ -s "$T/curl.log" ]; }
no() { ! "$@"; }
# A commit as the old backup script made them (its history is already public).
old_script_commit() { # old_script_commit <repo> <message>
  GIT_AUTHOR_NAME=gym-backup GIT_AUTHOR_EMAIL=gym-backup@ronimis.local \
    GIT_COMMITTER_NAME=gym-backup GIT_COMMITTER_EMAIL=gym-backup@ronimis.local \
    git -C "$1" commit -q -m "$2"
}

echo "  -- switch from the old 'data' working copy"
mkrepo "$T/data.git" "100644:gym-stats-20251003.csv:csv" "100644:gym-stats-20251004.csv:csv"
new_home a
git clone -q "$T/data.git" "$BKD"
git -C "$BKD" branch -q -m main data
git -C "$BKD" remote set-url origin "$OLD_SSH"
csv_lines 20251005 > "$BKD/gym-stats-20251005.csv"
git -C "$BKD" add gym-stats-20251005.csv
old_script_commit "$BKD" "Backup 2025-10-05 03:30"
local_before=$(local_head)
csv_lines 20251003 > "$RTD/gym-stats-20251003.csv"
csv_lines 20251004 5 > "$RTD/gym-stats-20251004.csv"
csv_lines 20251005 > "$RTD/gym-stats-20251005.csv"
csv_lines 20260101 > "$RTD/gym-stats-20260101.csv"
point "$T/data.git"
run_backup
check "succeeds" [ "$RC" -eq 0 ]
check "data repo holds only year folders, every file once" \
  [ "$(remote_files "$T/data.git")" = "2025/gym-stats-20251003.csv 2025/gym-stats-20251004.csv 2025/gym-stats-20251005.csv 2026/gym-stats-20260101.csv " ]
check "the move and the fresh files are one commit on top of the earlier local one" \
  [ "$(git -C "$T/data.git" rev-parse refs/heads/main^)" = "$local_before" ]
check "the changed file is uploaded" \
  cmp -s <(git -C "$T/data.git" show refs/heads/main:2025/gym-stats-20251004.csv) "$RTD/gym-stats-20251004.csv"
check "author and committer are the neutral identity" \
  [ "$(git -C "$T/data.git" log -1 --format='%an <%ae>|%cn <%ce>' refs/heads/main)" = "ronimis-backup <backup@ronimis.invalid>|ronimis-backup <backup@ronimis.invalid>" ]
check "commit times are in UTC" \
  [ "$(git -C "$T/data.git" log -1 --format='%ad|%cd' --date=format:%z refs/heads/main)" = "+0000|+0000" ]
check "commit message is fixed" [ "$(git -C "$T/data.git" log -1 --format=%B refs/heads/main)" = "Update gym stats" ]
check "working copy is on main" [ "$(git -C "$BKD" symbolic-ref --short HEAD)" = main ]
check "working copy points to the data repository" [ "$(git -C "$BKD" config --get remote.origin.url)" = "$DATA_SSH" ]
check "no CSV left at the top of the working copy" [ -z "$(cd "$BKD" && ls gym-stats-*.csv 2> /dev/null)" ]
check "site build is triggered once, at the dispatch address" [ "$(grep -c -x -F "$DISPATCH_URL" "$T/curl.log")" -eq 1 ]
check "dispatch reads the token from the header file" grep -q -x -F "@$H/.config/ronimis/github-dispatch.header" "$T/curl.log"
check "dispatch is HTTPS only" grep -q -x -F "=https" "$T/curl.log"
check "dispatch token is not on the command line" no grep -q "FAKE-dispatch-token" "$T/curl.log"
check "log says what happened" logged "pushed 2 commit(s)"

echo "  -- nothing new"
head_before=$(remote_head "$T/data.git")
run_backup
check "succeeds" [ "$RC" -eq 0 ]
check "says so" logged "no changes"
check "no push" [ "$(remote_head "$T/data.git")" = "$head_before" ]
check "no commit" [ "$(local_head)" = "$head_before" ]
check "no site build" no curl_called

echo "  -- secrets"
cp "$RTD/gym-stats-20260101.csv" "$T/clean.csv"
for form in "$FAKE_TOKEN" "$FAKE_TOKEN_JSON" "$FAKE_TOKEN_URL" "$FAKE_SESSION" "Bearer abc" "cookie: x"; do
  cp "$T/clean.csv" "$RTD/gym-stats-20260101.csv"
  printf '2026-01-01 11:00:00,+0200,3,T1,error,401,"%s"\n' "$form" >> "$RTD/gym-stats-20260101.csv"
  run_backup
  check "added line with a secret form ($(printf '%s' "$form" | cut -c1-6)…) stops the run" [ "$RC" -ne 0 ]
  check "  and names the reason" logged "secret check"
  check "  and prints no secret value" no leaks
  check "  and pushes nothing" [ "$(remote_head "$T/data.git")" = "$head_before" ]
  check "  and commits nothing" [ "$(local_head)" = "$head_before" ]
  check "  and leaves the working copy clean" [ -z "$(git -C "$BKD" status --porcelain)" ]
  check "  and triggers no build" no curl_called
done
# Values shorter than 8 characters are not checked (XSRF_TOKEN=short).
cp "$T/clean.csv" "$RTD/gym-stats-20260101.csv"
printf '2026-01-01 11:02:00,+0200,3,T1,7,success,"short"\n' >> "$RTD/gym-stats-20260101.csv"
run_backup
check "a short config value does not count as a secret" [ "$RC" -eq 0 ]
check "  and the change is pushed" [ "$(remote_head "$T/data.git")" != "$head_before" ]

echo "  -- secret on the first run, while moving to year folders"
mkrepo "$T/data3.git" "100644:gym-stats-20251003.csv:csv"
new_home c
git clone -q "$T/data3.git" "$BKD"
git -C "$BKD" branch -q -m main data
git -C "$BKD" remote set-url origin "$OLD_SSH"
point "$T/data3.git"
csv_lines 20251003 > "$RTD/gym-stats-20251003.csv"
{ csv_lines 20251004; printf '2025-10-04 11:00:00,+0300,3,T1,error,401,"%s"\n' "$FAKE_TOKEN"; } > "$RTD/gym-stats-20251004.csv"
head_before=$(remote_head "$T/data3.git")
run_backup
check "stops" [ "$RC" -ne 0 ]
check "  pushes nothing" [ "$(remote_head "$T/data3.git")" = "$head_before" ]
check "  the old flat file is back at the top level" [ -f "$BKD/gym-stats-20251003.csv" ]
check "  nothing tracked in year folders" [ -z "$(git -C "$BKD" ls-files 2025)" ]
check "  working copy clean" [ -z "$(git -C "$BKD" status --porcelain)" ]
csv_lines 20251004 > "$RTD/gym-stats-20251004.csv"
run_backup
check "once the secret is gone, the move goes through" [ "$RC" -eq 0 ]
check "  in the new layout" [ "$(remote_files "$T/data3.git")" = "2025/gym-stats-20251003.csv 2025/gym-stats-20251004.csv " ]
H="$T/a"; RTD="$H/Library/Application Support/ronimis"; BKD="$RTD/.backup-data"
point "$T/data.git"

echo "  -- secrets the way the collector reads gym-config.env (source), and odd bytes"
cp "$RTD/gym-config.env" "$T/config.saved"
head_before=$(remote_head "$T/data.git")
# config line | text that must be caught in an added line
BS=$'\\' # one backslash (for the JSON escape forms below)
odd_cases=(
  'API_TOKEN="zzzSECRET9876" # primary|zzzSECRET9876'
  'API_TOKEN="esc\$aped12345"|esc$aped12345'
  "API_TOKEN='single-quoted-1234' # note|single-quoted-1234"
  'API_TOKEN=unquoted\ blank-1234|unquoted blank-1234'
  'API_TOKEN=pässwörd12345|p%C3%A4ssw%C3%B6rd12345'
  'API_TOKEN=pässwörd12345|p%c3%a4ssw%c3%b6rd12345'
  'API_TOKEN=Zq7Secret0042;|Zq7Secret0042'
  'API_TOKEN=Zq7Secret0042&|Zq7Secret0042'
  'API_TOKEN=Zq7Secret0042|cat|Zq7Secret0042'
  "API_TOKEN=\$'Zq7Secret0042'|Zq7Secret0042"
  "API_TOKEN=\$'Zq7\\tSecret0042'|Zq7"$'\t'"Secret0042"
  "API_TOKEN=Zq7Sécret0042|Zq7S${BS}u00e9cret0042"
  "API_TOKEN=Zq7Sécret0042|Zq7S${BS}u00E9cret0042"
  "API_TOKEN=Zq7€Secret0042|Zq7${BS}u20acSecret0042"
  "API_TOKEN=Zq7/S€cret0042|Zq7${BS}/S${BS}u20ACcret0042"
  "API_TOKEN=Zq7😀Secret0042|Zq7${BS}ud83d${BS}ude00Secret0042"
  # forms only `source` gets right (read in a subshell, as the collector does)
  'a=b API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'declare API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'declare -x API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'typeset API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'readonly API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'export -n API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'API_TOKEN+=Zq7Secret0042|Zq7Secret0042'
  'FOO=1; API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'export FOO=1 API_TOKEN=Zq7Secret0042|Zq7Secret0042'
  'API_TOKEN=${API_TOKEN:-Zq7Secret0042}|Zq7Secret0042'
  "API_TOKEN=Zq7Sec${BS}"$'\n'"ret0042|Zq7Secret0042"
  "API_TOKEN=\"Zq7Sec${BS}"$'\n'"ret0042\"|Zq7Secret0042"
  'declare API_TOKEN=Zq7Secret0042'$'\n''exit 3|Zq7Secret0042'
  # a CRLF file: source gives the value with a CR, a server takes it without
  'declare API_TOKEN=Zq7Secret0042'$'\r''|Zq7Secret0042'
  'a=b API_TOKEN=Zq7Secret0042'$'\r''|Zq7Secret0042'
  'readonly API_TOKEN="Zq7Secret0042 "|Zq7Secret0042'
  # source fails on a syntax error before the value: the line reading finds it
  $'(\nAPI_TOKEN=Zq7Secret0042|Zq7Secret0042'
)
# (the needle is after the last |, the config line may hold | itself)
for c in "${odd_cases[@]}"; do
  printf '%s\n' "${c%|*}" > "$RTD/gym-config.env"
  needle=${c##*|}
  cp "$T/clean.csv" "$RTD/gym-stats-20260101.csv"
  printf '2026-01-01 11:00:00,+0200,3,T1,error,401,"%s"\n' "$needle" >> "$RTD/gym-stats-20260101.csv"
  run_backup
  check "config $(printf '%s' "${c%|*}" | cut -c1-24)… → $(printf '%s' "$needle" | cut -c1-14)…: stops" [ "$RC" -ne 0 ]
  check "  and names the reason" logged "secret check"
  check "  and does not print it" no grep -q -F -e "$needle" "$T/out"
  check "  and pushes nothing" [ "$(remote_head "$T/data.git")" = "$head_before" ]
done
cp "$T/config.saved" "$RTD/gym-config.env"
for tail in "zz-$FAKE_SESSION" "zz"; do
  cp "$T/clean.csv" "$RTD/gym-stats-20260101.csv"
  printf '2026-01-01 11:00:00,+0200,3,T1,7,success,"aa\000%s"\n' "$tail" >> "$RTD/gym-stats-20260101.csv"
  run_backup
  check "a NUL byte in an added line ($tail): stops" [ "$RC" -ne 0 ]
  check "  and names the reason" logged "NUL or control byte"
  check "  and prints no secret value" no leaks
  check "  and pushes nothing" [ "$(remote_head "$T/data.git")" = "$head_before" ]
done
# Invalid UTF-8 before a secret, run in a UTF-8 locale: tools must not choke
# and echo the line.
cp "$T/clean.csv" "$RTD/gym-stats-20260101.csv"
printf '2026-01-01 11:00:00,+0200,3,T1,7,success,"\377\376%s"\n' "$FAKE_SESSION" >> "$RTD/gym-stats-20260101.csv"
export LC_ALL=en_US.UTF-8
run_backup
unset LC_ALL
check "invalid UTF-8 before a secret, UTF-8 locale: stops" [ "$RC" -ne 0 ]
check "  and names the reason" logged "secret check"
check "  and prints no secret value" no leaks
check "  and pushes nothing" [ "$(remote_head "$T/data.git")" = "$head_before" ]
cp "$T/clean.csv" "$RTD/gym-stats-20260101.csv"
# 'short' was pushed earlier; keep the file as it is on the remote.
git -C "$T/data.git" show refs/heads/main:2026/gym-stats-20260101.csv > "$RTD/gym-stats-20260101.csv"

echo "  -- every outgoing commit is checked, not only the end points"
base=$(local_head)
reset_wc() { git -C "$BKD" reset -q --hard "$base"; }
outgoing_case() { # outgoing_case <description> <expected log text>
  run_backup
  check "$1: not pushed" [ "$RC" -ne 0 ]
  check "  with a log line" logged "$2"
  check "  and prints no secret value" no leaks
  check "  and the remote is unchanged" [ "$(remote_head "$T/data.git")" = "$head_before" ]
  # Undo a wrong push, so each case stands on its own.
  git -C "$T/data.git" update-ref refs/heads/main "$head_before"
  git -C "$BKD" update-ref "refs/remotes/origin/main" "$head_before"
  reset_wc
}
# A symlink and a secret added, then taken out again: the end points look clean.
ln -s /etc/hosts "$BKD/2026/gym-stats-20260130.csv"
printf 'x,"%s"\n' "$FAKE_SESSION" >> "$BKD/2026/gym-stats-20260101.csv"
git -C "$BKD" add -A
old_script_commit "$BKD" "Backup 2026-01-30 03:30"
git -C "$BKD" rm -q 2026/gym-stats-20260130.csv
git -C "$BKD" checkout -q "$base" -- 2026/gym-stats-20260101.csv
old_script_commit "$BKD" "Backup 2026-01-30 04:30"
outgoing_case "a symlink and a secret in a commit reverted later" "not a regular file"
printf 'x,"%s"\n' "$FAKE_SESSION" >> "$BKD/2026/gym-stats-20260101.csv"
git -C "$BKD" add -A
old_script_commit "$BKD" "Backup 2026-01-30 03:30"
git -C "$BKD" checkout -q "$base" -- 2026/gym-stats-20260101.csv
old_script_commit "$BKD" "Backup 2026-01-30 04:30"
outgoing_case "a secret in a commit reverted later" "secret check"
csv_lines 20260131 > "$BKD/2026/gym-stats-20260131.csv"
git -C "$BKD" add -A
old_script_commit "$BKD" "Backup $FAKE_SESSION"
outgoing_case "a secret in a commit message" "message of commit"
csv_lines 20260131 > "$BKD/2026/gym-stats-20260131.csv"
git -C "$BKD" add -A
git -C "$BKD" commit -q -m "by hand"
outgoing_case "a commit by someone else" "not made by the backup script"
csv_lines 20260131 > "$BKD/2026/gym-stats-20260131.csv"
git -C "$BKD" add -A
GIT_AUTHOR_NAME=ronimis-backup GIT_AUTHOR_EMAIL=backup@ronimis.invalid GIT_COMMITTER_NAME=ronimis-backup GIT_COMMITTER_EMAIL=backup@ronimis.invalid \
  GIT_AUTHOR_DATE="2026-01-31T10:00:00+0200" git -C "$BKD" commit -q -m "Update gym stats"
outgoing_case "a commit with a local time zone" "non-UTC"
git -C "$BKD" checkout -q -b side
csv_lines 20260131 > "$BKD/2026/gym-stats-20260131.csv"
git -C "$BKD" add -A
old_script_commit "$BKD" "side"
git -C "$BKD" checkout -q main
git -C "$BKD" merge -q --no-ff --no-edit side 2> /dev/null
git -C "$BKD" branch -q -D side
outgoing_case "a merge commit" "single-parent"
printf 'x\n' > "$BKD/$FAKE_SESSION"
git -C "$BKD" add -A
old_script_commit "$BKD" "Backup 2026-01-31 03:30"
outgoing_case "a file named after a secret" "unexpected path"

echo "  -- an exported secret reaches no other process's arguments or environment"
cp "$RTD/gym-config.env" "$T/config.saved3"
printf 'export API_TOKEN=Zq7Exported0042\nexport -n FOO=1 API_KEY=Zq7Exported0043\n' > "$RTD/gym-config.env"
mkdir -p "$T/envbin"
for t in git grep awk tr wc cp mv mkdir rm cmp date mktemp cut sed ssh; do
  real=$(command -v "$t") || continue
  printf '#!/bin/sh\n{ /usr/bin/env; printf "ARGV %%s\\n" "$*"; } >> "$ENVLOG"\nexec %s "$@"\n' "$real" > "$T/envbin/$t"
  chmod +x "$T/envbin/$t"
done
export ENVLOG="$T/env.log"
: > "$ENVLOG"
csv_lines 20260201 > "$RTD/gym-stats-20260201.csv"
printf '2026-02-01 11:00:00,+0200,3,T1,error,401,"Zq7Exported0042"\n' >> "$RTD/gym-stats-20260201.csv"
PATH_SAVED=$PATH
PATH="$T/envbin:$PATH"
run_backup
PATH=$PATH_SAVED
check "an exported secret in the data: stops" [ "$RC" -ne 0 ]
check "  and names the reason" logged "a value from gym-config.env"
check "  the wrapped tools ran" grep -q '^ARGV .*diff --no-renames --text' "$ENVLOG"
check "  and never saw the value" no grep -q -F -e Zq7Exported0042 -e Zq7Exported0043 "$ENVLOG"
check "  and pushes nothing" [ "$(remote_head "$T/data.git")" = "$head_before" ]
rm -f "$RTD/gym-stats-20260201.csv"
cp "$T/config.saved3" "$RTD/gym-config.env"

echo "  -- token file"
csv_lines 20260102 > "$RTD/gym-stats-20260102.csv"
rm "$H/.config/ronimis/github-dispatch.header"
run_backup
check "without a token file the run succeeds" [ "$RC" -eq 0 ]
check "  and the push still happens" [ "$(remote_head "$T/data.git")" = "$(local_head)" ]
check "  and the build is skipped with a log line" logged "no token file"
check "  and curl is not called" no curl_called

csv_lines 20260103 > "$RTD/gym-stats-20260103.csv"
printf 'Authorization: Bearer FAKE-dispatch-token\n' > "$H/.config/ronimis/github-dispatch.header"
chmod 644 "$H/.config/ronimis/github-dispatch.header"
run_backup
check "a token file readable by others is refused with a log line" logged "mode 0600"
check "  and curl is not called" no curl_called
check "  and the push still happens" [ "$(remote_head "$T/data.git")" = "$(local_head)" ]
chmod 600 "$H/.config/ronimis/github-dispatch.header"

csv_lines 20260104 > "$RTD/gym-stats-20260104.csv"
CURL_CODE=401
export CURL_CODE
run_backup
unset CURL_CODE
check "a refused dispatch is logged with its HTTP code" logged "dispatch failed: HTTP 401"
check "  and does not fail the run" [ "$RC" -eq 0 ]
check "  and the push stands" [ "$(remote_head "$T/data.git")" = "$(local_head)" ]

echo "  -- failed push is retried"
printf '#!/bin/sh\n[ ! -e "%s" ] || exit 1\n' "$T/reject" > "$T/data.git/hooks/pre-receive"
chmod +x "$T/data.git/hooks/pre-receive"
touch "$T/reject"
csv_lines 20260105 > "$RTD/gym-stats-20260105.csv"
head_before=$(remote_head "$T/data.git")
run_backup
check "a refused push fails the run" [ "$RC" -ne 0 ]
check "  with a log line" logged "push failed"
check "  and keeps the local commit" [ "$(git -C "$BKD" rev-list --count "$head_before..HEAD")" -eq 1 ]
check "  and triggers no build" no curl_called
rm "$T/reject"
run_backup
check "next run succeeds" [ "$RC" -eq 0 ]
check "  and pushes the waiting commit" [ "$(remote_head "$T/data.git")" = "$(local_head)" ]
check "  says it was a retry" logged "pushed 1 commit(s) (retry)"
check "  and triggers the build" curl_called

echo "  -- diverged history"
git clone -q "$T/data.git" "$T/other"
csv_lines 20260106 > "$T/other/2026/gym-stats-20260106.csv"
git -C "$T/other" add -A
git -C "$T/other" commit -q -m "someone else"
git -C "$T/other" push -q origin HEAD:main
foreign=$(remote_head "$T/data.git")
local_before=$(local_head)
csv_lines 20260107 > "$RTD/gym-stats-20260107.csv"
run_backup
check "diverged history stops the run" [ "$RC" -ne 0 ]
check "  with a log line" logged "not an ancestor"
check "  and pushes nothing" [ "$(remote_head "$T/data.git")" = "$foreign" ]
check "  and commits nothing" [ "$(local_head)" = "$local_before" ]

echo "  -- unsafe working copy or runtime folder"
mkrepo "$T/data2.git" "100644:2025/gym-stats-20251003.csv:csv"
new_home b
point "$T/data2.git"
run_backup
check "fresh clone of the new layout succeeds" [ "$RC" -eq 0 ]
check "  and checks the files out" [ -f "$BKD/2025/gym-stats-20251003.csv" ]
mkdir "$T/elsewhere"
ln -s "$T/elsewhere" "$BKD/2027"
csv_lines 20270101 > "$RTD/gym-stats-20270101.csv"
run_backup
check "a symlinked year folder stops the run" [ "$RC" -ne 0 ]
check "  with a log line" logged "not a plain folder"
check "  and nothing is written through it" [ -z "$(ls -A "$T/elsewhere")" ]
rm "$BKD/2027" "$RTD/gym-stats-20270101.csv"
ln -s "$T/clean.csv" "$RTD/gym-stats-20251010.csv"
run_backup
check "a symlinked CSV in the runtime folder stops the run" [ "$RC" -ne 0 ]
check "  with a log line" logged "not a regular file"
rm "$RTD/gym-stats-20251010.csv"

csv_lines 20251011 > "$RTD/gym-stats-20251011.csv"
mv "$RTD/gym-config.env" "$T/config.away"
head_before=$(remote_head "$T/data2.git")
run_backup
check "without gym-config.env the run stops" [ "$RC" -ne 0 ]
check "  with a log line" logged "cannot check for secrets"
check "  and pushes nothing" [ "$(remote_head "$T/data2.git")" = "$head_before" ]
mv "$T/config.away" "$RTD/gym-config.env"

echo "  -- offline"
head_before=$(remote_head "$T/data2.git")
point "$T/unreachable.git"
run_backup
check "a failed fetch still exits cleanly" [ "$RC" -eq 0 ]
check "  with a log line" logged "fetch failed"
check "  and commits locally" [ "$(local_head)" != "$head_before" ]
check "  without pushing" [ "$(remote_head "$T/data2.git")" = "$head_before" ]
point "$T/data2.git"
run_backup
check "back online, the run succeeds" [ "$RC" -eq 0 ]
check "  and the commit is pushed" [ "$(remote_head "$T/data2.git")" = "$(local_head)" ]

echo "  -- no deploy key"
mv "$H/.ssh/ronimis_data_deploy" "$T/key.away"
csv_lines 20251012 > "$RTD/gym-stats-20251012.csv"
local_before=$(local_head)
run_backup
check "without the deploy key file the run stops" [ "$RC" -ne 0 ]
check "  with a log line" logged "deploy key"
check "  and commits nothing" [ "$(local_head)" = "$local_before" ]
mv "$T/key.away" "$H/.ssh/ronimis_data_deploy"

echo "  -- a config without long secret values"
cp "$RTD/gym-config.env" "$T/config.saved2"
printf 'XSRF_TOKEN=short\nLOCATIONS="1:Hipodroom"\n' > "$RTD/gym-config.env"
run_backup
check "a config with only short values: the run succeeds" [ "$RC" -eq 0 ]
check "  and the commit is pushed" [ "$(remote_head "$T/data2.git")" = "$(local_head)" ]
cp "$T/config.saved2" "$RTD/gym-config.env"

echo "  -- ssh uses the deploy key only (ssh -G, no connection)"
line=$(grep "^export GIT_SSH_COMMAND=" "$ROOT/backup.sh")
ssh_cmd=$(HOME="$T/sshhome" bash -c "$line; printf '%s' \"\$GIT_SSH_COMMAND\"")
# A personal default key that must never be offered.
mkdir -p "$T/sshhome/.ssh"
printf 'not a key\n' > "$T/sshhome/.ssh/id_ed25519"
for state in missing present; do
  [ "$state" = missing ] || printf 'not a key\n' > "$T/sshhome/.ssh/ronimis_data_deploy"
  HOME="$T/sshhome" sh -c "$ssh_cmd -G github.com" < /dev/null > "$T/sshcfg" 2> /dev/null
  check "deploy key $state: exactly one identity file" [ "$(grep -c '^identityfile ' "$T/sshcfg")" -eq 1 ]
  check "  and it is the deploy key" grep -q -x -F "identityfile $T/sshhome/.ssh/ronimis_data_deploy" "$T/sshcfg"
done
check "no agent" grep -q -x "identityagent none" "$T/sshcfg"
check "strict host keys" grep -q -x "stricthostkeychecking true" "$T/sshcfg"
check "no prompts" grep -q -x "batchmode yes" "$T/sshcfg"

finish
