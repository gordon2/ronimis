#!/usr/bin/env bash
# build-site.sh in a scratch copy of the repository layout, with stand-in
# static files and a stand-in server binary whose export copies the sample
# snapshots (testdata/snapshots, the real export's shape). The real binary is
# exercised by the workflow itself.
. "$(dirname "$0")/lib.sh"

STATIC="dashboard.html busyness.html manifest.json icon.svg icon-192.png icon-512.png theme.js dashboard.js busyness.js vendor/chart.umd.min.js vendor/chartjs-adapter-date-fns.bundle.min.js vendor/chartjs-plugin-annotation.min.js"

R="$T/repo"
mkdir -p "$R/scripts" "$R/vendor" "$R/testdata/golden-handlers"
cp "$ROOT/scripts/build-site.sh" "$R/scripts/"
for f in $STATIC; do printf 'stand-in for %s\n' "$f" > "$R/$f"; done
# Files next to the static ones that must never reach the site.
printf 'API_TOKEN=FAKE-never-published\n' > "$R/gym-config.env"
printf 'checksums\n' > "$R/vendor/CHECKSUMS"
printf '{}\n' > "$R/testdata/golden-handlers/status.json"

cat > "$T/gym-server" << EOF
#!/bin/sh
# Stand-in: gym-server -export <out> -csv-dir <dir>
[ "\$1" = -export ] && [ "\$3" = -csv-dir ] && [ -d "\$4" ] || exit 2
mkdir -p "\$2"
cp -R "$ROOT/testdata/snapshots/." "\$2/"
case "\${STUB:-}" in
  extra) printf 'x\n' > "\$2/notes.txt" ;;
  bearer) printf '{"x":"Bearer FAKE-zzz"}\n' > "\$2/chart/day/2026-01-01.json" ;;
  link) ln -s /etc/hosts "\$2/chart/day/2030-01-01.json" ;;
  fail) exit 1 ;;
esac
EOF
chmod +x "$T/gym-server"
mkdir -p "$T/csv"

n=0
build() { # build [STUB value]; sets RC and S (the site dir)
  n=$((n + 1))
  S="$T/site$n"
  STUB=${1:-} "$R/scripts/build-site.sh" "$T/gym-server" "$T/csv" "$S" > "$T/out" 2>&1
  RC=$?
}
logged() { grep -q -F -e "$1" "$T/out"; }

build
check "builds from the sample snapshots" [ "$RC" -eq 0 ]
want=$( { for f in $STATIC index.html data/mode.json; do echo "$f"; done
          (cd "$ROOT/testdata/snapshots" && find . -type f | sed 's|^\./|data/|'); } | LC_ALL=C sort)
got=$(cd "$S" && find . -type f | sed 's|^\./||' | LC_ALL=C sort)
check "site holds exactly the static files, index.html, mode.json and the snapshots" [ "$got" = "$want" ]
check "index.html is the dashboard" cmp -s "$S/index.html" "$R/dashboard.html"
check "mode.json says public" [ "$(cat "$S/data/mode.json")" = '{"public":true}' ]
check "no gym-config.env" [ ! -e "$S/gym-config.env" ]
check "no vendor/CHECKSUMS" [ ! -e "$S/vendor/CHECKSUMS" ]
check "no testdata (golden handler answers)" [ ! -e "$S/testdata" ]
check "every file is listed with its sha256" [ "$(grep -c -E '^[0-9a-f]{64}  ' "$T/out")" -eq "$(echo "$want" | wc -l | tr -d ' ')" ]

build extra
check "an extra file fails the build" [ "$RC" -ne 0 ]
check "  naming it" logged "file outside the allowed list: data/notes.txt"

build bearer
check "a forbidden string fails the build" [ "$RC" -ne 0 ]
check "  naming the file" logged "forbidden string in data/chart/day/2026-01-01.json"
check "  without printing the line" eval '! grep -q "FAKE-zzz" "$T/out"'

build link
check "a symlink fails the build" [ "$RC" -ne 0 ]
check "  naming it" logged "not a regular file"

build fail
check "a failed export fails the build" [ "$RC" -ne 0 ]

# (assembled, so this file itself does not trip a search for machine paths)
printf 'see /%s/someone\n' home > "$R/theme.js"
build
check "a machine path in a static file fails the build" [ "$RC" -ne 0 ]
printf 'stand-in for theme.js\n' > "$R/theme.js"

mv "$R/vendor/chartjs-plugin-annotation.min.js" "$T/away.js"
build
check "a missing static file fails the build" [ "$RC" -ne 0 ]
check "  naming it" logged "missing static file: vendor/chartjs-plugin-annotation.min.js"
mv "$T/away.js" "$R/vendor/chartjs-plugin-annotation.min.js"

mkdir -p "$T/site-busy" && touch "$T/site-busy/old"
"$R/scripts/build-site.sh" "$T/gym-server" "$T/csv" "$T/site-busy" > "$T/out" 2>&1
check "a non-empty site directory is refused" [ $? -ne 0 ]

finish
