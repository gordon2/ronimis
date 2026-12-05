#!/usr/bin/env bash
# Assemble the public site: scripts/build-site.sh <gym-server> <csv-dir> <site-dir>
#
# Writes the JSON snapshots with the already-built server binary (no go run or
# go build here), copies the static files from the repository, marks the site
# as public, and then checks the result: the site must hold exactly the
# allowed files (contract K5) and none of the forbidden strings. Any surprise
# fails the build, so the previously published site stays up.
set -euo pipefail
umask 022

root=$(cd "$(dirname "$0")/.." && pwd)

die() { echo "build-site: $*" >&2; exit 1; }
safe() {
  local s=${1:0:200}
  printf '%s' "${s//[^A-Za-z0-9._\/-]/?}"
}

# Static files of the site (contract K4). vendor/CHECKSUMS stays out on purpose.
STATIC=(
  dashboard.html busyness.html manifest.json
  icon.svg icon-192.png icon-512.png
  theme.js dashboard.js busyness.js
  vendor/chart.umd.min.js
  vendor/chartjs-adapter-date-fns.bundle.min.js
  vendor/chartjs-plugin-annotation.min.js
)
# Files that must exist besides the static ones.
REQUIRED=(index.html data/mode.json data/index.json data/status.json data/chart/all.json data/busyness/all.json)
# Snapshot paths (contract K1).
D='[0-9]{4}-[0-9]{2}-[0-9]{2}'
M='[0-9]{4}-[0-9]{2}'
Y='[0-9]{4}'
RE_DATA="^data/((index|status|mode)\\.json|(chart|busyness)/(all|day/$D|month/$M|year/$Y)\\.json)\$"
FORBIDDEN='API_TOKEN|PHPSESSID|XSRF|LARAVEL|Bearer|tskey-|/Users/|/home/|\.ts\.net'

[ $# -eq 3 ] || die "usage: build-site.sh <gym-server> <csv-dir> <site-dir>"
bin=$1 csv=$2 site=$3
[ -x "$bin" ] || die "server binary not found or not executable"
[ -d "$csv" ] || die "csv directory not found"
if [ -L "$site" ]; then die "site is a symlink"; fi
if [ -e "$site" ]; then
  [ -d "$site" ] || die "site exists and is not a directory"
  [ -z "$(ls -A "$site")" ] || die "site directory is not empty"
fi
mkdir -p "$site"

"$bin" -export "$site/data" -csv-dir "$csv"

for f in "${STATIC[@]}"; do
  src="$root/$f"
  [ -f "$src" ] && [ ! -L "$src" ] || die "missing static file: $f"
  mkdir -p "$site/$(dirname "$f")"
  cp "$src" "$site/$f"
done
cp "$root/dashboard.html" "$site/index.html"
printf '{"public":true}\n' > "$site/data/mode.json"

# --- Check the result -------------------------------------------------------

# Only regular files and directories: the Pages upload follows symlinks.
odd=$(find "$site" -mindepth 1 ! -type f ! -type d -print -quit)
[ -z "$odd" ] || die "not a regular file: $(safe "${odd#"$site"/}")"

is_static() {
  local f
  for f in "${STATIC[@]}" index.html; do [ "$1" = "$f" ] && return 0; done
  return 1
}

count=0
while IFS= read -r -d '' p; do
  rel=${p#"$site"/}
  if is_static "$rel" || [[ $rel =~ $RE_DATA ]]; then
    count=$((count + 1))
  else
    die "file outside the allowed list: $(safe "$rel")"
  fi
done < <(find "$site" -type f -print0)

for f in "${STATIC[@]}" "${REQUIRED[@]}"; do
  [ -f "$site/$f" ] || die "missing from the site: $f"
done

set +e
hits=$(grep -r -l -E "$FORBIDDEN" "$site")
rc=$?
set -e
case $rc in
  1) ;;
  0) while IFS= read -r h; do echo "build-site: forbidden string in $(safe "${h#"$site"/}")" >&2; done <<< "$hits"
     die "forbidden strings found" ;;
  *) die "string check failed (grep exit $rc)" ;;
esac

if command -v sha256sum > /dev/null; then sum=(sha256sum); else sum=(shasum -a 256); fi
echo "site files: $count"
(cd "$site" && find . -type f | LC_ALL=C sort | while IFS= read -r f; do "${sum[@]}" "${f#./}"; done)
