#!/bin/bash
# Install or update the always-on macOS services (collector + dashboard).
#
# macOS blocks launchd agents from reading/running anything in ~/Documents (TCC),
# so the running copy lives in a runtime folder OUTSIDE Documents. This repo stays
# the source of truth; re-run this script any time after editing it to push the
# changes to the running copy. Data CSVs in the runtime folder are left untouched.
set -e
cd "$(dirname "$0")"

RT="$HOME/Library/Application Support/ronimis"
AGENTS="$HOME/Library/LaunchAgents"
LOGS="$HOME/Library/Logs"
PORT="8822"   # single source of truth: the server plist below and the smoke test both use it
ADDR="127.0.0.1:$PORT"   # the server only listens on this machine
# Static files the pages need (contract K4). Files that do not exist yet are skipped.
STATIC="dashboard.html busyness.html manifest.json icon.svg icon-192.png icon-512.png theme.js dashboard.js busyness.js vendor/chart.umd.min.js vendor/chartjs-adapter-date-fns.bundle.min.js vendor/chartjs-plugin-annotation.min.js"
mkdir -p "$RT" "$AGENTS" "$LOGS"

echo "Building gym-server..."
go build -o gym-server .

echo "Copying code + config to runtime ($RT)..."
# Keep the currently-deployed binary so a failed smoke test can roll back to it.
if [ -e "$RT/gym-server" ]; then cp "$RT/gym-server" "$RT/gym-server.prev"; fi
cp gym-server gym-stats-collector.sh backup.sh "$RT"/
chmod +x "$RT/gym-stats-collector.sh" "$RT/backup.sh"
# The API token: readable by this user only, also when an older install left it 644.
install -m 600 gym-config.env "$RT/gym-config.env"
mkdir -p "$RT/vendor"
for f in $STATIC; do
  if [ -f "$f" ]; then cp "$f" "$RT/$f"; else echo "  (skipping $f: not in this checkout yet)"; fi
done

# Seed existing CSVs on first install; never clobber live data on later runs.
for f in gym-stats-*.csv; do [ -e "$RT/$f" ] || cp "$f" "$RT/" 2>/dev/null || true; done

echo "Writing LaunchAgents..."
cat > "$AGENTS/com.ronimis.gym-stats-collector.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>com.ronimis.gym-stats-collector</string>
    <key>ProgramArguments</key><array><string>$RT/gym-stats-collector.sh</string></array>
    <key>WorkingDirectory</key><string>$RT</string>
    <key>EnvironmentVariables</key><dict><key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><true/>
    <key>StandardOutPath</key><string>$LOGS/ronimis-gym-collector.log</string>
    <key>StandardErrorPath</key><string>$LOGS/ronimis-gym-collector.log</string>
</dict>
</plist>
EOF

cat > "$AGENTS/com.ronimis.gym-server.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>com.ronimis.gym-server</string>
    <key>ProgramArguments</key><array><string>$RT/gym-server</string><string>-addr</string><string>$ADDR</string></array>
    <key>WorkingDirectory</key><string>$RT</string>
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><true/>
    <key>StandardOutPath</key><string>$LOGS/ronimis-gym-server.log</string>
    <key>StandardErrorPath</key><string>$LOGS/ronimis-gym-server.log</string>
</dict>
</plist>
EOF

cat > "$AGENTS/com.ronimis.gym-backup.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>com.ronimis.gym-backup</string>
    <key>ProgramArguments</key><array><string>$RT/backup.sh</string></array>
    <key>WorkingDirectory</key><string>$RT</string>
    <key>EnvironmentVariables</key><dict><key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
    <key>RunAtLoad</key><true/>
    <key>StartInterval</key><integer>3600</integer>
    <key>StandardOutPath</key><string>$LOGS/ronimis-gym-backup.log</string>
    <key>StandardErrorPath</key><string>$LOGS/ronimis-gym-backup.log</string>
</dict>
</plist>
EOF

echo "(Re)loading services..."
# bootout returns before launchd has finished tearing the job down, and
# bootstrapping into that gap fails with "Input/output error". So wait for the
# job to actually disappear, then retry the bootstrap a few times.
for L in com.ronimis.gym-stats-collector com.ronimis.gym-server com.ronimis.gym-backup; do
  launchctl bootout "gui/$(id -u)/$L" 2>/dev/null || true
  for _ in $(seq 1 20); do
    launchctl print "gui/$(id -u)/$L" >/dev/null 2>&1 || break
    sleep 0.25
  done
  loaded=""
  for _ in $(seq 1 8); do
    if launchctl bootstrap "gui/$(id -u)" "$AGENTS/$L.plist" 2>/dev/null; then loaded=yes; break; fi
    sleep 0.5
  done
  if [ -z "$loaded" ]; then
    echo "!! could not load $L — retrying once with error output:" >&2
    launchctl bootstrap "gui/$(id -u)" "$AGENTS/$L.plist" || {
      echo "!! $L failed to load; check $LOGS/" >&2; exit 1; }
  fi
done

# Smoke test: a wrong binary (e.g. one lacking these routes), a crash-loop or a
# server listening beyond this machine is caught here at deploy time instead of
# surfacing later as a dead dashboard.
BASE="http://$ADDR"
SMOKE_PATHS="/status /busyness-data /data/mode.json /data/index.json"
smoke() {
  result=""
  for p in $SMOKE_PATHS; do
    code=$(curl -s -o /dev/null -w "%{http_code}" --max-time 3 "$BASE$p" || true)
    result="$result $p=$code"
    [ "$code" = "200" ] || return 1
  done
  return 0
}
# Every listening socket on the port must be on 127.0.0.1.
only_loopback() {
  listeners=$(lsof -nP -iTCP:"$PORT" -sTCP:LISTEN -Fn 2>/dev/null | sed -n 's/^n//p')
  [ -n "$listeners" ] || return 1
  ! printf '%s\n' "$listeners" | grep -qv "^127\.0\.0\.1:$PORT\$"
}
wait_smoke() {
  for _ in $(seq 1 30); do
    if smoke; then return 0; fi
    sleep 1
  done
  return 1
}

echo "Smoke-testing $BASE ..."
if wait_smoke && only_loopback; then
  rm -f "$RT/gym-server.prev"
  echo "Smoke test passed (${result# }; listening on $ADDR only)."
  echo "Done. Dashboard: $BASE/dashboard.html"
  exit 0
fi

echo "!! SMOKE TEST FAILED (${result# }; listeners: ${listeners:-none})" >&2
if [ -e "$RT/gym-server.prev" ]; then
  cp "$RT/gym-server.prev" "$RT/gym-server"
  launchctl kickstart -k "gui/$(id -u)/com.ronimis.gym-server"
  if wait_smoke && only_loopback; then
    echo "Rolled back to the previous binary; it passes the smoke test." >&2
    exit 1
  fi
fi
# Nothing that passes: stop the server rather than leave a broken or exposed one running.
launchctl bootout "gui/$(id -u)/com.ronimis.gym-server" 2>/dev/null || true
echo "!! The dashboard server is stopped. Check $LOGS/ronimis-gym-server.log and re-run this script." >&2
exit 1
