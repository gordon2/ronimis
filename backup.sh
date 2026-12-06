#!/bin/bash
# Upload the collected CSVs to the public data repository and ask GitHub to
# rebuild the public site.
#
# Run hourly by the com.ronimis.gym-backup LaunchAgent (installed by
# deploy-local.sh); safe to run by hand and repeatedly. Each run:
#   1. keeps a git working copy of gordon2/ronimis-data (branch main) in the
#      runtime folder; a working copy of the old 'data' branch is switched over
#      in place, and a fresh clone is only checked out after its tree passed
#      the same check the site build uses;
#   2. copies the runtime folder's flat gym-stats-YYYYMMDD.csv files into
#      YYYY/gym-stats-YYYYMMDD.csv (moving any files still at the top level),
#      as one commit and only when something changed;
#   3. refuses the commit and the push if the added lines contain a secret value
#      from gym-config.env or a credential-looking pattern (nothing is printed
#      but the pattern name and the file); before a push, every outgoing
#      commit is checked on its own (author, tree, added lines, message);
#   4. pushes with its own deploy key only, never with a personal key and never
#      with --force, also re-trying a push that failed earlier;
#   5. after a successful push, triggers the site build (workflow_dispatch)
#      with the token in $HOME/.config/ronimis/github-dispatch.header.
# gym-config.env itself is never copied.
set -euo pipefail

RT="$HOME/Library/Application Support/ronimis"
BK="$RT/.backup-data"
CONFIG="$RT/gym-config.env"
REMOTE="ssh://git@github.com/gordon2/ronimis-data.git"
BRANCH="main"
DISPATCH_HEADER="$HOME/.config/ronimis/github-dispatch.header"
DISPATCH_URL="https://api.github.com/repos/gordon2/ronimis/actions/workflows/pages.yml/dispatches"
COMMIT_MESSAGE="Update gym stats"
MAX_FILE=$((20 * 1024 * 1024))
MAX_TOTAL=$((500 * 1024 * 1024))
# Never true in a CSV of counts: any hit stops the push.
PATTERNS=(Authorization Bearer Cookie PHPSESSID laravel_session XSRF API_KEY 'token=')
SECRET_KEYS=" API_TOKEN API_KEY PHPSESSID XSRF_TOKEN LARAVEL_SESSION "

# UTC and a fixed message: commits do not reveal the machine's time zone.
export TZ=UTC
# Byte semantics everywhere: in a UTF-8 locale awk dies on invalid bytes and
# prints the offending line (with whatever secret is in it), and grep skips
# such lines.
export LC_ALL=C
# No user or system git config, no prompts, a neutral identity.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 GIT_LITERAL_PATHSPECS=1
export GIT_AUTHOR_NAME=ronimis-backup GIT_AUTHOR_EMAIL=backup@ronimis.invalid
export GIT_COMMITTER_NAME=ronimis-backup GIT_COMMITTER_EMAIL=backup@ronimis.invalid
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
# Only the deploy key: -F /dev/null keeps ~/.ssh/config (and the personal key
# it names) out, and no agent is asked. IdentityFile is given with -o, not -i:
# ssh silently drops a missing -i file and falls back to the default keys
# (~/.ssh/id_ed25519 and so on), while -o IdentityFile stays the only one.
# git runs this through sh, which expands $HOME there.
DEPLOY_KEY="$HOME/.ssh/ronimis_data_deploy"
export GIT_SSH_COMMAND='ssh -F /dev/null -o IdentityFile="$HOME/.ssh/ronimis_data_deploy" -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$HOME/.ssh/known_hosts"'

log() { echo "backup $(date -u '+%Y-%m-%dT%H:%M:%SZ'): $*"; }
die() { log "ERROR: $*"; exit 1; }
g() { git -c core.symlinks=false -c core.hooksPath=/dev/null -C "$BK" "$@"; }
safe() {
  local s=${1:0:200}
  printf '%s' "${s//[^A-Za-z0-9._\/-]/?}"
}
# shown <path>: the path for the log if it has the shape of a data file name;
# any other name is not printed (a file committed by hand could be named after
# a secret).
shown() {
  if [[ $1 =~ ^(20[0-9][0-9]/)?gym-stats-20[0-9]{6}\.csv$ ]]; then
    printf '%s' "$1"
  else
    printf '(a name that is not shown)'
  fi
}

tmpd=""
newclone=""
dirty=0
on_exit() {
  local rc=$1
  if [ "$rc" -ne 0 ] && [ "$dirty" = 1 ]; then
    g reset -q --hard HEAD || true
    log "working copy reset to the last commit"
  fi
  [ -z "$tmpd" ] || rm -rf "$tmpd"
  [ -z "$newclone" ] || rm -rf "$newclone"
}
trap 'on_exit $?' EXIT
tmpd=$(mktemp -d "${TMPDIR:-/tmp}/ronimis-backup.XXXXXX")

# check_tree <ls-tree -r -l -z output> <allow-flat 0|1>
# The same rules as scripts/fetch-data.sh: regular files only (100644), named
# YYYY/gym-stats-YYYYMMDD.csv in their own year's folder, at most 20 MiB each
# and 500 MiB together. With allow-flat, top-level gym-stats-YYYYMMDD.csv (the
# old layout) are accepted too.
check_tree() {
  local tree=$1 flat=$2 rec meta path mode type obj size extra year date name total=0 count=0 seen=" "
  local re_path='^(20[0-9][0-9])/(gym-stats-(20[0-9]{6})\.csv)$'
  local re_flat='^(gym-stats-(20[0-9]{6})\.csv)$'
  local re_obj='^[0-9a-f]{40}([0-9a-f]{24})?$'
  while IFS= read -r -d '' rec; do
    meta=${rec%%$'\t'*}
    path=${rec#*$'\t'}
    [ "$meta" != "$rec" ] || die "malformed tree entry"
    read -r mode type obj size extra <<< "$meta"
    [ "$mode" = 100644 ] && [ "$type" = blob ] ||
      die "not a regular file: $(shown "$path") ($(safe "$mode $type"))"
    [[ $obj =~ $re_obj ]] || die "bad object id for $(shown "$path")"
    [[ $size =~ ^[0-9]+$ ]] || die "unknown size for $(shown "$path")"
    [ -z "$extra" ] || die "malformed tree entry for $(shown "$path")"
    if [[ $path =~ $re_path ]]; then
      year=${BASH_REMATCH[1]} name=${BASH_REMATCH[2]} date=${BASH_REMATCH[3]}
      [ "$year" = "${date:0:4}" ] || die "file is not in its year's folder: $(shown "$path")"
    elif [ "$flat" = 1 ] && [[ $path =~ $re_flat ]]; then
      name=${BASH_REMATCH[1]}
    else
      die "unexpected path: $(shown "$path")"
    fi
    case $seen in *" $name "*) die "file present twice: $(shown "$name")" ;; esac
    seen="$seen$name "
    [ "$size" -le "$MAX_FILE" ] || die "file over 20 MiB: $(shown "$path")"
    total=$((total + size))
    [ "$total" -le "$MAX_TOTAL" ] || die "data over 500 MiB in total"
    count=$((count + 1))
  done < "$tree"
  [ "$count" -gt 0 ] || die "no data files in the tree"
}

# shell_word <text>: the value the shell gives an assignment's right-hand side
# (the collector reads gym-config.env with `source`): quotes ('', "", $'',
# $"") removed, backslash escapes applied, cut at the first unquoted blank or
# shell operator (; & | < > ( ), so a comment or a following command cannot
# hide the value). Variable expansion is not emulated. Result in WORD.
shell_word() {
  local s=$1 q="" c n i=0
  WORD=""
  while [ "$i" -lt "${#s}" ]; do
    c=${s:i:1}
    if [ -z "$q" ]; then
      case $c in
        [[:space:]] | ';' | '&' | '|' | '<' | '>' | '(' | ')') break ;;
        \' | \") q=$c ;;
        \$) n=${s:i+1:1}
            case $n in
              \') q=A; i=$((i + 1)) ;;
              \") q=\"; i=$((i + 1)) ;;
              *) WORD+=$c ;;
            esac ;;
        \\) i=$((i + 1)); WORD+=${s:i:1} ;;
        *) WORD+=$c ;;
      esac
    elif [ "$q" = "'" ]; then
      if [ "$c" = "'" ]; then q=""; else WORD+=$c; fi
    elif [ "$q" = A ]; then
      case $c in
        \') q="" ;;
        \\) i=$((i + 1)); n=${s:i:1}
            case $n in
              n) WORD+=$'\n' ;;
              t) WORD+=$'\t' ;;
              r) WORD+=$'\r' ;;
              *) WORD+=$n ;;
            esac ;;
        *) WORD+=$c ;;
      esac
    else
      case $c in
        \") q="" ;;
        \\) n=${s:i+1:1}
            case $n in
              \" | \\ | \$ | \`) i=$((i + 1)); WORD+=$n ;;
              *) WORD+=$c ;;
            esac ;;
        *) WORD+=$c ;;
      esac
    fi
    i=$((i + 1))
  done
}

# json_u <value> <hex format %04x|%04X>: the JSON string body with every
# non-ASCII character as \uXXXX (surrogate pairs above U+FFFF), the way PHP's
# json_encode writes it by default. Result in JU.
json_u() {
  local val=$1 fmt=$2 i=0 k j b c cp h LC_ALL=C
  JU=""
  while [ "$i" -lt "${#val}" ]; do
    printf -v b '%d' "'${val:i:1}"
    b=$(((b + 256) % 256))
    if [ "$b" -lt 128 ]; then
      c=${val:i:1}
      case $c in
        \\ | \") JU+="\\$c" ;;
        *) JU+=$c ;;
      esac
      i=$((i + 1))
      continue
    fi
    if [ "$b" -ge 240 ]; then cp=$((b & 7)) k=3
    elif [ "$b" -ge 224 ]; then cp=$((b & 15)) k=2
    elif [ "$b" -ge 192 ]; then cp=$((b & 31)) k=1
    else cp=$b k=0
    fi
    for ((j = 1; j <= k; j++)); do
      printf -v c '%d' "'${val:i+j:1}"
      cp=$(((cp << 6) | (((c + 256) % 256) & 63)))
    done
    if [ "$cp" -gt 65535 ]; then
      cp=$((cp - 65536))
      printf -v h "\\\\u$fmt\\\\u$fmt" $((55296 + (cp >> 10))) $((56320 + (cp & 1023)))
    else
      printf -v h "\\\\u$fmt" "$cp"
    fi
    JU+=$h
    i=$((i + 1 + k))
  done
}

# emit_forms <value>: the value with its JSON- and URL-escaped forms, one per
# line, if it is at least 8 characters long.
emit_forms() {
  local val=$1 v i c d h u="" l="" fmt LC_ALL=C
  [ ${#val} -ge 8 ] || return 0
  printf '%s\n' "$val"
  v=${val//\\/\\\\}
  v=${v//\"/\\\"}
  printf '%s\n' "$v"
  printf '%s\n' "${v//\//\\/}"
  case $val in
    *[![:print:][:space:]]*)
      for fmt in %04x %04X; do
        json_u "$val" "$fmt"
        printf '%s\n%s\n' "$JU" "${JU//\//\\/}"
      done ;;
  esac
  for ((i = 0; i < ${#val}; i++)); do
    c=${val:i:1}
    case $c in
      [A-Za-z0-9._~-]) u+=$c l+=$c ;;
      *) printf -v d '%d' "'$c"
         d=$(((d + 256) % 256)) # bash 3.2 gives bytes over 0x7f as negative numbers
         printf -v h '%%%02X' "$d"; u+=$h
         printf -v h '%%%02x' "$d"; l+=$h ;;
    esac
  done
  printf '%s\n%s\n' "$u" "$l"
}

# sourced_values: the forms of the values the collector really gets. It reads
# gym-config.env with `source` at the top level of its script, so the same is
# done here, in a separate /bin/bash (inside a function, `declare` would make
# the file's variables local): stdin from /dev/null, the file's own output and
# errors discarded, the five keys unset first. After the source only bash
# builtins run in that shell (the EXIT trap, so an `exit` in the file still
# reports), so nothing the file exports reaches another process; the forms
# leave only through fd 3, the pipe. A value with CR or blanks at its ends (a
# CRLF file) is also given trimmed: that is what a server takes as the
# credential.
SOURCE_CHILD='
exec 3>&1
set +eu +o pipefail
unset API_TOKEN API_KEY PHPSESSID XSRF_TOKEN LARAVEL_SESSION
report() {
  local k v t
  set +eu
  unset IFS
  for k in API_TOKEN API_KEY PHPSESSID XSRF_TOKEN LARAVEL_SESSION; do
    v=${!k-}
    emit_forms "$v" >&3
    t=${v#"${v%%[![:space:]]*}"}
    t=${t%"${t##*[![:space:]]}"}
    [ "$t" = "$v" ] || emit_forms "$t" >&3
  done
}
trap report EXIT
cd "$2" 2> /dev/null
. "$1" < /dev/null > /dev/null 2>&1
'
sourced_values() {
  [ -f "$CONFIG" ] || return 0
  BASH_ENV="" ENV="" /bin/bash -c "$(declare -f json_u emit_forms)$SOURCE_CHILD" sourced "$CONFIG" "$RT" 2> /dev/null || true
}

# The secret values of gym-config.env, one per line, with their JSON- and
# URL-escaped forms: the sourced values above, plus a line-by-line reading of
# KEY=value lines (each value taken both literally — trimmed, outer quotes
# removed — and as the shell reads it), which still works when the source
# fails or yields nothing. Only bash builtins touch the values: they never
# appear in a process's arguments or environment, and they leave this
# function only through a pipe.
secret_values() {
  sourced_values
  local line key val LC_ALL=C
  [ -f "$CONFIG" ] || return 0
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$'\r'}
    line=${line#"${line%%[![:space:]]*}"}
    case $line in export[[:space:]]*) line=${line#export}; line=${line#"${line%%[![:space:]]*}"} ;; esac
    case $line in *=*) ;; *) continue ;; esac
    key=${line%%=*}
    key=${key//[[:space:]]/}
    case $SECRET_KEYS in *" $key "*) ;; *) continue ;; esac
    val=${line#*=}
    shell_word "$val"
    emit_forms "$WORD"
    val=${val#"${val%%[![:space:]]*}"}
    val=${val%"${val##*[![:space:]]}"}
    if [ ${#val} -ge 2 ]; then
      case $val in \"*\" | \'*\') val=${val:1:${#val}-2} ;; esac
    fi
    [ "$val" = "$WORD" ] || emit_forms "$val"
  done < "$CONFIG"
}

# secret_values without empty lines: an empty pattern would match every line.
secret_patterns() { secret_values | { grep -v -x -e '' || true; }; }

# scan_text <file> <label>: count (in HITS) and log what in <file> looks like
# a secret: NUL or \001 bytes, a value from gym-config.env, a credential
# pattern. Logs only the label and the pattern name, never the content.
HITS=0
NVALS=0
scan_text() {
  local file=$1 label=$2 p
  if grep -q "$(printf '\001')" "$file" 2> /dev/null; then
    log "secret check: NUL or control byte in $label"
    HITS=$((HITS + 1))
  fi
  if [ "$NVALS" -gt 0 ] && grep -q -F -f <(secret_patterns) "$file" 2> /dev/null; then
    log "secret check: a value from gym-config.env in $label"
    HITS=$((HITS + 1))
  fi
  for p in "${PATTERNS[@]}"; do
    if grep -q -i -F -e "$p" "$file" 2> /dev/null; then
      log "secret check: pattern '$p' in $label"
      HITS=$((HITS + 1))
    fi
  done
}

# scan_diff <diff selector...>: scan the added lines of `git diff <selector>`,
# file by file.
scan_diff() {
  local f
  g diff --no-renames --name-only -z "$@" > "$tmpd/files"
  while IFS= read -r -d '' f; do
    # awk would cut a line at a NUL byte and hide the rest of it: NUL becomes
    # \001 first, and scan_text stops on either byte (a CSV of counts never
    # holds one).
    g diff --no-renames --text -U0 "$@" -- "$f" | tr '\000' '\001' |
      awk '/^@@/ { h = 1; next } h && /^\+/ { print substr($0, 2) }' > "$tmpd/added" 2> /dev/null
    scan_text "$tmpd/added" "$(shown "$f")"
  done < "$tmpd/files"
}

secret_check_start() {
  [ -f "$CONFIG" ] || die "gym-config.env not found: cannot check for secrets, not pushing"
  NVALS=$(secret_patterns | wc -l | tr -d ' ')
  HITS=0
}
secret_check_end() {
  [ "$HITS" -eq 0 ] || die "secret check failed: nothing is pushed until the owner has looked"
}

# check_outgoing: every commit about to be pushed (origin/main..HEAD), one by
# one, not just the end points: a single parent; an author and committer that
# are this script (UTC dates) or the older backup script whose history is
# already public; a tree that passes check_tree; added lines and the commit
# message free of secrets. HEAD's tree must be in the year layout.
check_outgoing() {
  local c n ident ad cd
  g rev-list --reverse "refs/remotes/origin/$BRANCH..HEAD" > "$tmpd/outgoing"
  secret_check_start
  while read -r c; do
    n=$(g rev-list --parents -n 1 "$c" | wc -w | tr -d ' ')
    [ "$n" -eq 2 ] || die "commit ${c:0:12} is not a plain single-parent commit: not pushing"
    ident=$(g log -1 --format='%an <%ae>|%cn <%ce>' "$c")
    ad=$(g log -1 --format='%ad|%cd' --date=format:%z "$c")
    case $ident in
      "ronimis-backup <backup@ronimis.invalid>|ronimis-backup <backup@ronimis.invalid>")
        [ "$ad" = "+0000|+0000" ] || die "commit ${c:0:12} has non-UTC dates: not pushing" ;;
      "gym-backup <gym-backup@ronimis.local>|gym-backup <gym-backup@ronimis.local>") ;;
      *) die "commit ${c:0:12} was not made by the backup script: not pushing" ;;
    esac
    g ls-tree -r -l -z --full-tree "$c" > "$tmpd/tree"
    check_tree "$tmpd/tree" 1
    scan_diff "$c^" "$c"
    g log -1 --format=%B "$c" | tr '\000' '\001' > "$tmpd/message"
    scan_text "$tmpd/message" "the message of commit ${c:0:12}"
  done < "$tmpd/outgoing"
  secret_check_end
  g ls-tree -r -l -z --full-tree HEAD > "$tmpd/tree"
  check_tree "$tmpd/tree" 0
}

dispatch() {
  local perm code
  if [ ! -f "$DISPATCH_HEADER" ] || [ -L "$DISPATCH_HEADER" ]; then
    log "site build not triggered: no token file"
    return 0
  fi
  perm=$(ls -ln "$DISPATCH_HEADER" | cut -c2-10)
  if [ ! -O "$DISPATCH_HEADER" ] || { [ "$perm" != "rw-------" ] && [ "$perm" != "r--------" ]; }; then
    log "site build not triggered: the token file must be owned by you with mode 0600"
    return 0
  fi
  code=$(curl -q -sS --proto =https --max-time 30 -o /dev/null -w '%{http_code}' -X POST \
    -H @"$DISPATCH_HEADER" -H 'Accept: application/vnd.github+json' \
    -d '{"ref":"main"}' "$DISPATCH_URL") || true
  if [ "$code" = 204 ]; then
    log "site build triggered"
  else
    log "dispatch failed: HTTP ${code:-000}"
  fi
}

[ -d "$RT" ] || die "runtime folder not found"
if [ -L "$BK" ]; then die "working copy path is a symlink"; fi
[ -f "$DEPLOY_KEY" ] && [ ! -L "$DEPLOY_KEY" ] || die "deploy key ~/.ssh/ronimis_data_deploy not found: nothing done"

# --- 1. Working copy ----------------------------------------------------------

if [ ! -d "$BK/.git" ]; then
  [ ! -e "$BK" ] || die "the working copy folder exists but is not a git working copy"
  newclone=$(mktemp -d "$RT/.backup-data.XXXXXX")
  git -c core.symlinks=false -c core.hooksPath=/dev/null clone --quiet --no-checkout \
    --single-branch --branch "$BRANCH" --no-tags "$REMOTE" "$newclone/wc"
  git -C "$newclone/wc" ls-tree -r -l -z --full-tree HEAD > "$tmpd/tree"
  check_tree "$tmpd/tree" 1
  git -c core.symlinks=false -c core.hooksPath=/dev/null -C "$newclone/wc" read-tree --reset -u HEAD
  mv "$newclone/wc" "$BK"
  rm -rf "$newclone"
  newclone=""
  log "cloned the data repository"
fi

# The configured value itself (get-url would expand url.*.insteadOf).
url=$(g config --get remote.origin.url || true)
if [ -z "$url" ]; then
  g remote add origin "$REMOTE"
elif [ "$url" != "$REMOTE" ]; then
  g remote set-url origin "$REMOTE"
  log "switched the working copy to the data repository"
fi
current=$(g symbolic-ref --quiet --short HEAD) || die "working copy is not on a branch"
if [ "$current" != "$BRANCH" ]; then
  if g rev-parse --verify --quiet "refs/heads/$BRANCH" > /dev/null; then
    die "both '$current' and '$BRANCH' exist locally; not guessing which to keep"
  fi
  g branch -m "$current" "$BRANCH"
  g branch --unset-upstream 2> /dev/null || true
  log "renamed the local branch '$current' to '$BRANCH'"
fi

fetched=0
if g fetch --quiet --no-tags origin "+refs/heads/$BRANCH:refs/remotes/origin/$BRANCH"; then
  fetched=1
else
  log "fetch failed; committing locally, the push is retried next run"
fi
if g rev-parse --verify --quiet "refs/remotes/origin/$BRANCH" > /dev/null; then
  g merge-base --is-ancestor "refs/remotes/origin/$BRANCH" HEAD ||
    die "origin/$BRANCH is not an ancestor of the local $BRANCH: history diverged, nothing is pushed"
fi

# --- 2. Layout and fresh files -------------------------------------------------

dirty=1
re_flat='^gym-stats-(20[0-9]{6})\.csv$'

ensure_year_dir() {
  local dir="$BK/$1"
  if [ -e "$dir" ] || [ -L "$dir" ]; then
    [ -d "$dir" ] && [ ! -L "$dir" ] || die "$(safe "$1") in the working copy is not a plain folder"
  else
    mkdir "$dir"
  fi
}

# Files still at the top level (old layout) move into their year's folder.
moved=0
g ls-files -z > "$tmpd/tracked"
while IFS= read -r -d '' f; do
  case $f in */*) continue ;; esac
  [[ $f =~ $re_flat ]] || continue
  year=${BASH_REMATCH[1]:0:4}
  [ -f "$BK/$f" ] && [ ! -L "$BK/$f" ] || die "$(shown "$f") in the working copy is not a regular file"
  ensure_year_dir "$year"
  if [ -e "$BK/$year/$f" ] || [ -L "$BK/$year/$f" ]; then
    die "$(shown "$f") exists both at the top level and in $year/"
  fi
  g mv -- "$f" "$year/$f"
  moved=$((moved + 1))
done < "$tmpd/tracked"
[ "$moved" -eq 0 ] || log "moved $moved files into year folders"

# Fresh files from the runtime folder.
added=()
for src in "$RT"/gym-stats-*.csv; do
  name=${src##*/}
  [[ $name =~ $re_flat ]] || continue
  [ -f "$src" ] && [ ! -L "$src" ] || die "$(shown "$name") in the runtime folder is not a regular file"
  year=${BASH_REMATCH[1]:0:4}
  ensure_year_dir "$year"
  dest="$BK/$year/$name"
  if [ -e "$dest" ] || [ -L "$dest" ]; then
    [ -f "$dest" ] && [ ! -L "$dest" ] || die "$year/$(shown "$name") in the working copy is not a regular file"
  fi
  cmp -s "$src" "$dest" || cp "$src" "$dest"
  added+=("$year/$name")
done
[ "${#added[@]}" -eq 0 ] || g add -- "${added[@]}"

newcommit=0
if g diff --cached --quiet; then
  log "no changes"
else
  g ls-tree -r -l -z --full-tree "$(g write-tree)" > "$tmpd/tree"
  check_tree "$tmpd/tree" 0
  secret_check_start
  scan_diff --cached
  secret_check_end
  g commit --quiet --no-verify -m "$COMMIT_MESSAGE"
  newcommit=1
  log "committed"
fi
dirty=0

# --- 3. Push and trigger the site build ---------------------------------------

if [ "$fetched" != 1 ]; then
  exit 0
fi
ahead=$(g rev-list --count "refs/remotes/origin/$BRANCH..HEAD")
if [ "$ahead" -eq 0 ]; then
  exit 0
fi
# Everything that is about to become public, commit by commit, including
# commits made before these checks existed or outside this script.
check_outgoing
g push --quiet origin "HEAD:refs/heads/$BRANCH" || die "push failed; retried next run"
log "pushed $ahead commit(s)$([ "$newcommit" = 1 ] || echo ' (retry)')"
dispatch
