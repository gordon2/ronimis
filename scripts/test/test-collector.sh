#!/usr/bin/env bash
# gym-stats-collector.sh must not write an API error body into the published
# CSV. Runs one collection round against a stand-in curl that fails, then a
# stand-in sleep ends the loop.
. "$(dirname "$0")/lib.sh"

mkdir -p "$T/bin" "$T/run"
cat > "$T/bin/curl" << 'EOF'
#!/bin/sh
printf '%s' 'echoed-request-details-FAKE HTTPSTATUS:500'
EOF
cat > "$T/bin/sleep" << 'EOF'
#!/bin/sh
kill -TERM "$PPID"
EOF
chmod +x "$T/bin/curl" "$T/bin/sleep"
# No API_TOKEN: the run goes straight to the per-location fallback.
printf 'PHPSESSID=FAKE-session\nXSRF_TOKEN=FAKE-xsrf\nLARAVEL_SESSION=FAKE-laravel\n' > "$T/run/gym-config.env"

(cd "$T/run" && CONFIG_FILE="$T/run/gym-config.env" PATH="$T/bin:$PATH" "$ROOT/gym-stats-collector.sh" > "$T/out" 2>&1) 2> /dev/null

csv=$(ls "$T/run"/gym-stats-*.csv 2> /dev/null | head -n 1)
check "a CSV was written" [ -n "$csv" ]
rows=$(tail -n +2 "$csv" | wc -l | tr -d ' ')
check "one error row per location" [ "$rows" -eq 4 ]
check "every error row has an empty response" [ "$(tail -n +2 "$csv" | grep -c ',error,500,""$')" -eq 4 ]
check "the error body is not in the CSV" eval '! grep -q "echoed-request-details" "$csv"'

finish
