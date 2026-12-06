#!/usr/bin/env bash
# Fetch the published CSVs for the site build: scripts/fetch-data.sh <out-dir>
#
# The data repository is untrusted input. It is cloned anonymously over HTTPS
# without a working tree, its whole tree is checked before a single byte is
# used, and only then are the files extracted with `git cat-file` into one flat
# directory. No checkout ever happens, so no symlink, hook or other special file
# from the repository can appear on disk.
#
# Accepted tree: only regular files (mode 100644) named
# YYYY/gym-stats-YYYYMMDD.csv whose folder is the year of the file's date,
# each at most 20 MiB, together at most 500 MiB. Anything else fails the build
# without printing file contents.
#
# backup.sh carries the same tree check (it is deployed on its own); the tests
# in scripts/test/ hold both to the same cases.
set -euo pipefail
umask 022

DATA_URL="https://github.com/gordon2/ronimis-data.git"
DATA_BRANCH="main"
MAX_FILE=$((20 * 1024 * 1024))
MAX_TOTAL=$((500 * 1024 * 1024))

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 GIT_NO_LAZY_FETCH=1
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

die() { echo "fetch-data: $*" >&2; exit 1; }

# Paths come from the untrusted tree: print them only with harmless characters,
# so a crafted name cannot inject a workflow command or escape sequence into
# the build log.
safe() {
  local s=${1:0:200}
  printf '%s' "${s//[^A-Za-z0-9._\/-]/?}"
}

[ $# -eq 1 ] || die "usage: fetch-data.sh <out-dir>"
out=$1
if [ -L "$out" ]; then die "output is a symlink"; fi
if [ -e "$out" ]; then
  [ -d "$out" ] || die "output exists and is not a directory"
  [ -z "$(ls -A "$out")" ] || die "output directory is not empty"
else
  mkdir -p "$out"
fi

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/fetch-data.XXXXXX")
trap 'rm -rf "$work"' EXIT
repo="$work/data-repo"

git clone --quiet --no-checkout --depth 1 --single-branch --branch "$DATA_BRANCH" --no-tags \
  --filter=blob:limit=20m "$DATA_URL" "$repo"

head=$(git -C "$repo" rev-parse --verify HEAD^{commit})
echo "data commit: $head"

git -C "$repo" ls-tree -r -l -z --full-tree HEAD > "$work/tree" ||
  die "cannot list the data tree (a blob over the size limit?)"

# check_tree <ls-tree -r -l -z output> <list-out>: dies on the first entry that
# breaks the rules; writes "<object> <file name>" lines for accepted entries.
check_tree() {
  local tree=$1 list=$2 rec meta path mode type obj size extra year date total=0 count=0
  local re_path='^(20[0-9][0-9])/(gym-stats-(20[0-9]{6})\.csv)$'
  local re_obj='^[0-9a-f]{40}([0-9a-f]{24})?$'
  : > "$list"
  while IFS= read -r -d '' rec; do
    meta=${rec%%$'\t'*}
    path=${rec#*$'\t'}
    [ "$meta" != "$rec" ] || die "malformed tree entry"
    read -r mode type obj size extra <<< "$meta"
    [ "$mode" = 100644 ] && [ "$type" = blob ] ||
      die "not a regular file: $(safe "$path") ($(safe "$mode $type"))"
    [[ $obj =~ $re_obj ]] || die "bad object id for $(safe "$path")"
    [[ $size =~ ^[0-9]+$ ]] || die "unknown size for $(safe "$path")"
    [ -z "$extra" ] || die "malformed tree entry for $(safe "$path")"
    [[ $path =~ $re_path ]] || die "unexpected path: $(safe "$path")"
    year=${BASH_REMATCH[1]}
    date=${BASH_REMATCH[3]}
    [ "$year" = "${date:0:4}" ] || die "file is not in its year's folder: $(safe "$path")"
    [ "$size" -le "$MAX_FILE" ] || die "file over 20 MiB: $(safe "$path")"
    total=$((total + size))
    [ "$total" -le "$MAX_TOTAL" ] || die "data over 500 MiB in total"
    printf '%s %s\n' "$obj" "${BASH_REMATCH[2]}" >> "$list"
    count=$((count + 1))
  done < "$tree"
  [ "$count" -gt 0 ] || die "no data files in the tree"
  echo "data files: $count, $total bytes"
}

check_tree "$work/tree" "$work/list"

while read -r obj name; do
  git -C "$repo" cat-file blob "$obj" > "$out/$name"
done < "$work/list"
