# Gym Occupancy Dashboard

A complete gym occupancy monitoring system with data collection, web dashboard, and interactive visualization using Chart.js.

## Quick Start

1. Create `gym-config.env` with authentication tokens:
   - `API_TOKEN` — bearer token for the primary API (`/api/v01/openair/climbers_in_all`, all locations in one request)
   - `PHPSESSID` / `XSRF_TOKEN` / `LARAVEL_SESSION` — cookies for the legacy per-location API, used as fallback when the primary API fails (the fallback keeps the pass-type breakdown in the `response` column)

2. Collect gym occupancy data (loops, appending to daily CSVs):

```bash
./gym-stats-collector.sh
```

3. Build and start the web server:
```bash
go build -o gym-server .
./gym-server            # listens on 127.0.0.1:8822; -addr to change, loopback only
```

**Local dashboard.** `gym-server` listens on this machine only: the address
comes from the `-addr` flag (default `127.0.0.1:8822`), and the server refuses
any address outside loopback. Other websites open in the browser can neither
read the dashboard's data nor start a recalculation: there is no CORS, the
server checks the `Host` header, rejects cross-origin requests and sends
security headers (CSP and others). `deploy-local.sh` installs the config file
with mode 600 and runs the data upload at login and every hour.

**Snapshots.** `gym-server -export <dir> -csv-dir <csv dir>` writes the
ready-made JSON files the pages read (`index.json`, `status.json`, `chart/…`,
`busyness/…` — per day, month, year and for all time) and exits. The local
server keeps the same files up to date in `./snapshots` (at start, and every 2
minutes when new data has arrived) and serves them under `/data/`. The export
reads only regular `gym-stats-YYYYMMDD.csv` files — no symlinks, at most 20 MB
per file and 500 MB in total.

### Linux server (systemd)
Place the files from directory `services` to `/etc/systemd/system/`

```
sudo systemctl daemon-reload
sudo systemctl restart gym.service gym-stats-collector.service
```

Quick deploy — uploads relevant source files and restarts services:
```
SERVER_IP=<00.00.000.000> SERVER_USER=<username> ./deploy.sh
```

### Always-on on macOS (launchd)
Runs the collector and dashboard as background services that start at login and
auto-restart on crash. macOS blocks launchd from `~/Documents` (TCC protection),
so the running copy lives in a runtime folder outside Documents
(`~/Library/Application Support/ronimis`); this repo stays the source of truth.

Install — or update after editing the repo:
```bash
./deploy-local.sh
```
It builds the server, copies code + config into the runtime folder (data CSVs
there are left untouched), writes the LaunchAgents (collector, dashboard server,
hourly data upload), and (re)loads them.
Dashboard: http://localhost:8822/dashboard.html

Manage:
```bash
# stop (KeepAlive respawns a plain kill — use bootout)
launchctl bootout gui/$(id -u)/com.ronimis.gym-stats-collector
launchctl bootout gui/$(id -u)/com.ronimis.gym-server
launchctl bootout gui/$(id -u)/com.ronimis.gym-backup
# start / reload
./deploy-local.sh
```
Logs: `~/Library/Logs/ronimis-gym-collector.log`, `ronimis-gym-server.log`, `ronimis-gym-backup.log`

**Keeping it awake:** the agents run while you're logged in and survive screen lock
and app crashes, but full system sleep — idle sleep, or **closing a laptop lid** —
pauses collection (the process is frozen and resumes on wake, leaving a gap in the
data for that window). A logout also stops the agents until the next login. To
collect gap-free on a laptop, keep the Mac awake with something like **Amphetamine**.

### Data upload
The CSVs are uploaded to a separate public repository,
[gordon2/ronimis-data](https://github.com/gordon2/ronimis-data) (branch `main`,
one folder per year: `2026/gym-stats-20261205.csv`; the runtime folder stays
flat). `backup.sh` does it; the `com.ronimis.gym-backup` LaunchAgent (installed
by `deploy-local.sh`) runs it at load and every hour. Each run:

- commits only when something changed, with a neutral author, UTC times and a
  fixed message;
- refuses to commit or push if the new lines contain a value from
  `gym-config.env` (read the way the collector reads it, with `source` in a
  throwaway subshell, and line by line as well) or credential-looking text (the log names only the pattern
  and the file) — the uploads then stay stopped until someone looks;
- before a push, checks every outgoing commit on its own: a single parent, made
  by the upload script, only regular CSV files in the expected places, and no
  such text in its new lines or its message;
- pushes with its own deploy key only (`~/.ssh/ronimis_data_deploy`, never a
  personal key, never `--force`), and retries a failed push on the next run;
- stops if the data repository's history is not an ancestor of the local one;
- after a successful push, asks GitHub to rebuild the public site (see below).

To restore: `git clone https://github.com/gordon2/ronimis-data.git`.

## Public site

A read-only copy of the dashboard is published at
**https://gordon2.github.io/ronimis/**, for anyone with the link (no password).
It is refreshed about once an hour.

```
Mac: collector → CSVs → local dashboard (127.0.0.1 only)
 └ backup.sh, hourly
     ├ git fetch; git push only with something new (deploy key)
     │                          ────→ gordon2/ronimis-data (raw CSVs, YYYY/...)
     └ after a push: workflow_dispatch (token)
                                ────→ gordon2/ronimis: .github/workflows/pages.yml
                                       tests → server binary → fetch + check data
                                       → JSON snapshots → check site → GitHub Pages
```

- Nothing on the internet connects to the Mac. It only calls out: once an hour
  a `git fetch` from the data repository (SSH, deploy key); when there is
  something to push (new data, or a push that failed last time), also the push
  and one request that starts the site build. The very first run clones the
  data repository before that fetch.
- This repository holds no key or token that can write to it. The build reads
  the data repository anonymously.
- The data repository is untrusted input. `scripts/fetch-data.sh` never checks
  it out: it accepts only regular files named `YYYY/gym-stats-YYYYMMDD.csv` in
  their own year's folder, within size limits, and extracts them into a flat
  folder. `scripts/build-site.sh` publishes an exact list of files and fails on
  anything else or on forbidden strings, so a bad build leaves the previous site
  up. The tests for both are in `scripts/test/` and run in the workflow before
  any data is fetched.
- Only the current tip of `main` is published; the workflow uses only GitHub's
  own actions, pinned to commit SHAs, with minimal permissions.

**Pages.** `dashboard.html` and `busyness.html` are static and use only relative
addresses, so the same files work at `http://localhost:8822/` and under a
sub-path such as `https://gordon2.github.io/ronimis/`. At start each page reads
`data/mode.json`: `{"public": true}` on the published site (day / month / year /
all, a link to the raw data repository, freshness in the header) and
`{"public": false}` from the local server (additionally a custom From/To range
and CSV download). All numbers come from the JSON files under `data/`. Chart.js
and its two plugins are vendored in `vendor/` at fixed versions (checksums in
`vendor/CHECKSUMS`), and a Content-Security-Policy meta tag allows scripts only
from the site itself.

**One-time setup on the Mac.**
- Deploy key: `ssh-keygen -t ed25519 -f ~/.ssh/ronimis_data_deploy -N '' -C ronimis-data-deploy`
  (no passphrase: the LaunchAgent runs unattended); its public part is added to
  `gordon2/ronimis-data` as a deploy key with write access. `github.com` must be
  in `~/.ssh/known_hosts` (host keys are checked strictly).
- Build token: a fine-grained token for `gordon2/ronimis` only, with
  "Actions: Read and write", saved as the single line
  `Authorization: Bearer <token>` in `~/.config/ronimis/github-dispatch.header`
  (mode 0600, folder 0700). Without that file the upload still works; the site is
  just not rebuilt. An expired token shows up in the upload log as
  `dispatch failed: HTTP 401`, and on the site as growing data age.

**Turning it off.**
- Site: repository settings → Pages → Unpublish, or disable the "Publish site"
  workflow — the site is gone within minutes.
- Uploads: `launchctl bootout gui/$(id -u)/com.ronimis.gym-backup`.
- Access: delete the deploy key in `gordon2/ronimis-data` and revoke the token —
  the Mac can then no longer change anything on GitHub.

## Maintenance

What may need attention, and when.

- **Build token.** It was created with a 366-day expiry. When it expires, the
  upload log shows `dispatch failed: HTTP 401` and the data age on the site keeps
  growing. Renew it: a new token with the same permissions, saved to the same
  file (see *One-time setup*).
- **Data size limits.** One CSV may be at most 20 MiB and all CSVs together at
  most 500 MiB, set in three places: `MAX_FILE` / `MAX_TOTAL` in
  `scripts/fetch-data.sh` and in `backup.sh`, and `maxCSVFileBytes` /
  `maxCSVTotalBytes` in `snapshot.go`. The data is now about 72 MiB and grows by
  about 110 MB a year, so the total limit is reached in roughly 4 years. At the
  limit the hourly upload, the site build and the local dashboard's snapshot
  refresh all stop. Raise the limits ahead of time, in all three places.
- **GitHub Actions.** The actions in `.github/workflows/pages.yml` are pinned to
  commit SHAs (the repository requires it) and never update themselves. Update
  them when GitHub warns that a runtime is deprecated (warnings in a run, or a
  failure e-mail). Dependabot cannot help: the repository rules forbid creating
  branches for everyone but the admin. Update by editing the workflow with the
  new SHAs, and check that the actions nested inside them are pinned too.
- **Vendored Chart.js and plugins.** Update the files in `vendor/` together with
  `vendor/CHECKSUMS`.
- **After any change in the repository,** update the local copy with
  `./deploy-local.sh`. Every run triggers one extra, out-of-schedule upload
  (the upload agent runs at load); this is harmless.
- **Failures.** GitHub e-mails about failed builds if Actions notifications are
  enabled in the account settings. The freshness badge on the site shows when
  collection has stopped.

## Components

- **Data Collection**: `gym-stats-collector.sh` - Polls the four gym locations every 2 minutes (primary `climbers_in_all` API, with a legacy per-location fallback) into daily CSVs
- **Web Server**: `server.go` - Serves the pages and the JSON/data endpoints
- **Dashboard**: `dashboard.html` (`/dashboard.html`) - Occupancy-over-time chart with:
  - a month/year switcher and a day stepper (◀ / ▶ with the date shown, plus Today); manual From/To and CSV download exist in local mode only
  - adaptive downsampling so wide ranges stay readable and fast
  - a **data-freshness badge** (Live / Delayed / Collection stalled, by age; the same badge is on the busyness page)
  - a **"Gyms" chip row** doing double duty: each chip shows that gym's live count and how it compares to its typical level for the current weekday+hour, and clicking it shows/hides that gym's line on the chart (remembered; hidden gyms keep their live count legible). It replaces the chart legend, so there is nothing to scroll to
  - a **loading overlay** on the chart while a range is fetched
  - an **Insights panel** per gym (busiest/quietest day, busiest hour, best time to go, typical peak)
  - shareable URLs (`?month=YYYY-MM`, `?year=YYYY`, `?day=YYYY-MM-DD`, `?from=YYYY-MM-DD&to=YYYY-MM-DD`, `?period=all`) with browser Back/Forward support
- **Busyness**: `busyness.html` (`/busyness.html`) - Typical-busyness heatmap by weekday × hour, per location, with an All-data / year / month switcher. Averages readings in the selected period into one "typical week". In both modes the page reads the snapshots `data/busyness/{all,year/YYYY,month/YYYY-MM}.json`, not `GET /busyness-data`. The header shows the same freshness badge as the dashboard and a "Data as of HH:MM (Tallinn) · N min ago" note, from `data/status.json`. Has a **Counter / Est. people inside** toggle — see *What the counter measures* below
- **Linux deploy**: `deploy.sh` - Uploads source and restarts the systemd services on the remote server
- **macOS always-on**: `deploy-local.sh` - Installs/updates the collector + dashboard as launchd services running from a runtime folder outside `~/Documents`
- **Data upload**: `backup.sh` - Uploads the collected CSVs to `gordon2/ronimis-data` and triggers the site build (run hourly by a launchd agent)
- **Public site**: `.github/workflows/pages.yml`, `scripts/fetch-data.sh`, `scripts/build-site.sh` - Build the static copy from the data repository and publish it to GitHub Pages

Both pages are **theme-aware** (a 🌙/☀️ toggle, remembered across pages and following the OS by default) and **responsive + installable as a PWA** (`manifest.json` + `icon.svg`/`icon-192.png`/`icon-512.png`).

Generates CSV files in format: `gym-stats-YYYYMMDD.csv`

## CSV Format

Expected CSV columns:
- `timestamp` - Date and time (YYYY-MM-DD HH:MM:SS), **Tallinn wall-clock**
- `timezone` - UTC offset of the timestamp, e.g. `+0300`
- `location_id` - Gym location ID
- `location_name` - Human readable gym name
- `user_count` - Current occupancy count
- `status` - API response status (success/error)
- `response` - Raw JSON response; empty on errors (an error body could echo request details, and the CSVs are public)

## Timezones (read before touching timestamps)

The gyms are in Tallinn, so **every reading is stamped in Tallinn wall-clock time
plus its numeric UTC offset**, no matter where the collecting laptop is. The
collector forces `TZ=Europe/Tallinn`, which also keeps the daily file boundary at
Tallinn midnight.

This matters because it went wrong: the collector used to log the *machine's*
local time and zone abbreviation. Carrying the laptop abroad (Albania, Sep 2026)
silently shifted every reading by an hour. Worse, the reader called
`time.Parse` with an `MST` layout — Go resolves a zone abbreviation **only** when
it matches the machine's own zone and quietly substitutes a **zero** offset
otherwise. The running server had cached Tallinn at startup, so the archive still
looked right; the first restart abroad would have shifted a year of history by
three hours.

So: never resolve a zone abbreviation via `time.Parse`. `busynessLocalTime` is
the single conversion used by every read path — it takes a numeric offset when
present (any country, no table), falls back to a small table of abbreviations for
rows already written, and logs a warning for anything it does not recognise
rather than guessing silently. Its tests assert absolute instants and pass under
any `TZ`.

**Second lesson: chart times.** The year and all-time charts parsed each point's
time with `time.Parse` (RFC 3339). Go keeps an offset as the machine's zone only
when that zone uses the same offset at that instant, and otherwise substitutes a
fixed zone. On a machine outside Tallinn, readings either side of a summer/winter
switch got `+03:00` and `+02:00` fixed zones, so the bucket starting at midnight
split into two keys. The site build on GitHub (the runner is in UTC) caught it:
the golden tests failed. `downsampleDatasets` now uses `time.ParseInLocation`
with the Tallinn zone. `TestOutputIgnoresMachineZone` runs the golden files with
`time.Local` replaced by several zones.

Rule for future changes: do not parse timestamps that carry an offset or zone
with `time.Parse`, which depends on the machine's zone; parse them in the
Tallinn zone. Test any new time-handling
code with the machine's zone replaced.

## What the counter measures (important)

The gyms count arrivals and **never exits**: a visitor drops off the counter
exactly 3 hours after arriving. So every number here — the chart, the chips, the
heatmap — is **arrivals in the preceding 3 hours**, not people currently inside.
It tracks reality closely while a gym fills up and overstates it badly once the
flow tails off (an evening reading of ~10 can mean ~3 people actually there).

The 180-minute window was measured, not assumed: an isolated burst of arrivals
produces a matching drop precisely 180 min later at all four gyms, and the
counter falls to zero a median ~180 min after the day's last arrival. Departures
are provably not observed — in the window where expiry is mathematically
impossible (the first 3 h after a genuine zero) the counter essentially never
decreases (≤0.6 % of steps, never by more than 2).

**Consequence:** the *dwell time* — how long people actually stay — is
**unidentifiable** from this data, because it never enters the signal. The
busyness page therefore offers it as an explicit assumption (`Session` 1h…3h)
rather than pretending to know it; at 3 h the estimate collapses back onto the
raw counter, which is a built-in sanity check. Comparisons of like with like
(*busier/quieter than usual*, *quietest now*) stay valid regardless, since both
sides use the same counter.

Working notes, scripts and computed profiles are in `analysis/`.

## Analysis

The **Insights panel** on the dashboard summarises the selected period per gym:
busiest and quietest weekday, busiest hour, the best time to go (the quietest hour
that is still within the gym's active window), and the typical peak. The **"Right
now"** strip compares each gym's live count to its typical count for the current
weekday+hour. Both are computed from weekday × hour averages. The Insights panel
reads the `data/busyness/…` snapshots, or `GET /busyness-data` for a custom
From/To range (local mode); "Right now" always reads `data/busyness/all.json`.
The same snapshots back the busyness heatmap.

## Endpoints

All of these exist on the local server only; the public site has just the
static files and the snapshots.

- `GET /data/...` - the snapshots (see *Snapshots* above) and `data/mode.json`
  (`{"public":false}` locally).
- `GET /busyness-data[?month=YYYY-MM | ?from=YYYY-MM-DD&to=YYYY-MM-DD]` - per-gym
  weekday × hour averages, samples, per-location peak, available months, data span.
- `GET /status` - most recent reading, its age in seconds, and current per-gym
  counts (the snapshot `data/status.json` has the same fields except the age, and is what the
  freshness badge and the "Right now" strip read; reads only the latest CSV so it
  is cheap to poll).
- `POST /generate-data-range {from,to}` - builds the time-series chart data; wide
  ranges are averaged into time buckets (adaptive, ~1200 points/series) and the
  result is cached per range + newest-CSV mtime.
- `GET /download-csvs` - all `gym-stats-*.csv` as a zip.

Static assets are served from an **allowlist** (the pages, their scripts,
`manifest.json`, the icons and `vendor/`); `/` redirects to the dashboard. Everything else in the working
directory — notably `gym-config.env` with the API token, the raw CSVs and the
binary — returns 404, and there is no directory listing. Use `/download-csvs` to
get the data. Keep this in mind if you add a new asset: it must be added to
`publicFiles` in `server.go` to be reachable.

## Tests

`go test` covers the fiddly logic: timezone conversion (UTC ↔ Europe/Tallinn),
adaptive bucket selection, and downsampling.

`scripts/test/run.sh` tests the publishing scripts (`fetch-data.sh`,
`build-site.sh`, `backup.sh`, the collector's error rows) against local
repositories and made-up configuration only — no network, no real config.
