'use strict';

// ---------------------------------------------------------------------------
// Dashboard: occupancy over time. One code base for two modes:
//   public mode (static site):  day / month / year / all, read from data/*.json
//   local mode (Mac server):    the same, plus a custom From/To range and the
//                               CSV download, via the local server's own endpoints
// The mode comes from data/mode.json ({"public": bool}). Every address is
// relative so the page works from "/" and from a sub-path alike.
// ---------------------------------------------------------------------------

const TZ = 'Europe/Tallinn';
const DAY_FULL = { Mon: 'Monday', Tue: 'Tuesday', Wed: 'Wednesday', Thu: 'Thursday', Fri: 'Friday', Sat: 'Saturday', Sun: 'Sunday' };
const WEEKDAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
const GYM_COLORS = { 'Hipodroom': '#36A2EB', 'Mustika': '#FF6384', 'T1': '#FF9F40', 'Suur-Paala': '#4BC0C0' };
const FALLBACK = ['#9966FF', '#FFCD56', '#C9CBCF', '#8DD17E'];
function colorFor(name, i) { return GYM_COLORS[name] || FALLBACK[i % FALLBACK.length]; }

// Freshness thresholds, seconds: [live below, delayed below] — beyond that, stalled.
const FRESH_PUBLIC = [90 * 60, 3 * 3600];
const FRESH_LOCAL = [5 * 60, 30 * 60];
// A latest reading older than this is shown, but muted and marked stale.
const STALE_READING_S = 3 * 3600;

const RE_DAY = /^\d{4}-\d{2}-\d{2}$/;
const RE_MONTH = /^\d{4}-\d{2}$/;
const RE_YEAR = /^\d{4}$/;

// Annotation plugin registration (UMD global name differs between builds).
(function () {
  const plugin = window['chartjs-plugin-annotation'] || window.ChartAnnotation;
  if (plugin) Chart.register(plugin);
})();

const $ = id => document.getElementById(id);
const ctx = $('chart');

let isPublic = true; // safest default until data/mode.json says otherwise
let datasets = [];
let chart;
let meta = { today: '', dataStart: '', dataEnd: '', days: [], months: [], years: [] };
let period = { mode: 'all' }; // all | year | month | day | custom (custom: local only)
let applySeq = 0; // guards against overlapping apply() calls racing each other
let typical = null; // { days:[...], byName: { gym: avg[7][24] } } — for "latest vs usual"
let curDay = ''; // day-stepper cursor; persists across mode switches so stepping resumes
let lastStatus = null; // latest data/status.json payload, so the gyms row can re-render
let hiddenGyms = new Set();
try {
  const arr = JSON.parse(localStorage.hiddenGyms || '[]');
  if (Array.isArray(arr)) hiddenGyms = new Set(arr.filter(x => typeof x === 'string'));
} catch (e) { /* storage unavailable or malformed: show every gym */ }

// ---- small helpers ----
function el(tag, className, text) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  if (text != null) e.textContent = text;
  return e;
}
function dot(color) {
  const d = el('span', 'dot');
  d.style.background = color;
  return d;
}
function pad(n) { return String(n).padStart(2, '0'); }
function lastDay(y, m) { return new Date(y, m, 0).getDate(); }
function monthShort(ym) { return new Date(2000, Number(ym.split('-')[1]) - 1, 1).toLocaleString('en-US', { month: 'short' }); }
function monthLong(ym) { const [y, m] = ym.split('-').map(Number); return new Date(y, m - 1, 1).toLocaleString('en-US', { month: 'long', year: 'numeric' }); }
function addDays(dayStr, delta) { const [y, m, d] = dayStr.split('-').map(Number); const dt = new Date(y, m - 1, d + delta); return dt.getFullYear() + '-' + pad(dt.getMonth() + 1) + '-' + pad(dt.getDate()); }
function dayLabelText(dayStr) { const [y, m, d] = dayStr.split('-').map(Number); return new Date(y, m - 1, d).toLocaleDateString('en-US', { weekday: 'short', month: 'short', day: 'numeric', year: 'numeric' }); }
// "Today" is the Tallinn date published in index.json; the browser clock is only a fallback.
function todayStr() {
  if (meta.today) return meta.today;
  const t = new Date();
  return t.getFullYear() + '-' + pad(t.getMonth() + 1) + '-' + pad(t.getDate());
}
function strArray(x) { return Array.isArray(x) ? x.filter(v => typeof v === 'string') : []; }

// GET a JSON file relative to the page. 404 → null (no such snapshot, a normal
// outcome); any other failure throws.
async function getJSON(path, opts) {
  const res = await fetch(path, opts);
  if (res.status === 404) return null;
  if (!res.ok) throw new Error('HTTP ' + res.status);
  return res.json();
}

// ---- chart ----
// Typical spacing between consecutive points (= the bucket size). Used to set a
// gap threshold relative to the data's resolution, so only real collector
// outages break the line — not the normal step between buckets.
function typicalSpacingMs(data) {
  let best = null;
  data.forEach(ds => { if (!best || ds.data.length > best.data.length) best = ds; });
  if (!best || best.data.length < 2) return null;
  const deltas = [];
  for (let i = 1; i < best.data.length; i++) {
    const d = new Date(best.data[i].x).getTime() - new Date(best.data[i - 1].x).getTime();
    if (d > 0) deltas.push(d);
  }
  if (!deltas.length) return null;
  deltas.sort((a, b) => a - b);
  return deltas[Math.floor(deltas.length / 2)]; // median
}

// Chart.js auto-picks the axis unit from range + canvas width, and on a wide
// canvas a short (~1-2 week) range gets 'hour' ticks. Pick the unit ourselves.
function pickTimeUnit() {
  let min = Infinity, max = -Infinity;
  datasets.forEach(ds => ds.data.forEach(p => {
    const t = new Date(p.x).getTime();
    if (t < min) min = t;
    if (t > max) max = t;
  }));
  if (!isFinite(min) || !isFinite(max)) return 'day';
  const days = (max - min) / 86400000;
  if (days <= 2.5) return 'hour';
  if (days <= 120) return 'day';
  return 'month';
}

function renderDatasets(data) {
  data = Array.isArray(data) ? data : [];
  let total = 0;
  data.forEach(ds => total += ds.data.length);
  const showPoints = total <= 1500;
  const med = typicalSpacingMs(data);
  const spanGapsMs = med ? med * 3 : 3 * 60 * 60 * 1000;
  datasets = data.map((ds, i) => ({
    ...ds,
    data: ds.data.map(point => ({ ...point, x: String(point.x).replace(/[+-]\d{2}:\d{2}$/, '') })),
    parsing: { xAxisKey: 'x', yAxisKey: 'y' },
    spanGaps: spanGapsMs, // break the line only across real gaps (> 3x the bucket step)
    pointRadius: showPoints ? 2 : 0,
    borderWidth: 2,
    borderColor: colorFor(ds.label, i),
    backgroundColor: colorFor(ds.label, i),
    pointBackgroundColor: colorFor(ds.label, i),
    hidden: hiddenGyms.has(ds.label)
  }));
  updateChart();
  renderGymsRow();
}

function toggleGym(name) {
  if (hiddenGyms.has(name)) hiddenGyms.delete(name); else hiddenGyms.add(name);
  try { localStorage.hiddenGyms = JSON.stringify([...hiddenGyms]); } catch (e) { /* ignore */ }
  datasets.forEach(ds => { ds.hidden = hiddenGyms.has(ds.label); });
  if (chart) chart.update('none');
  renderGymsRow();
}

function chartColors() {
  return GymTheme.isDark()
    ? { text: '#c9c9c9', grid: 'rgba(255,255,255,0.08)', sep: 'rgba(255,255,255,0.22)' }
    : { text: '#666666', grid: 'rgba(0,0,0,0.06)', sep: 'rgba(0,0,0,0.35)' };
}

function getDaySeparators() {
  const uniqueDays = new Set();
  datasets.forEach(dataset => dataset.data.forEach(point => {
    const d = new Date(point.x);
    uniqueDays.add(d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()));
  }));
  // Skip per-day lines on wide ranges — they turn into unreadable clutter
  if (uniqueDays.size > 40) return {};
  const separators = {};
  Array.from(uniqueDays).sort().forEach((dayKey, index) => {
    separators['day' + index] = {
      type: 'line', xMin: dayKey + ' 00:00', xMax: dayKey + ' 00:00',
      borderColor: chartColors().sep, borderWidth: 1, borderDash: [5, 5]
    };
  });
  return separators;
}

function updateChart() {
  const unit = pickTimeUnit();
  const tc = chartColors();
  if (chart) {
    chart.data.datasets = datasets;
    chart.options.scales.x.time.unit = unit;
    chart.options.scales.x.ticks.color = tc.text;
    chart.options.scales.y.ticks.color = tc.text;
    chart.options.scales.x.grid.color = tc.grid;
    chart.options.scales.y.grid.color = tc.grid;
    chart.options.scales.y.title.color = tc.text;
    chart.options.plugins.annotation.annotations = getDaySeparators();
    chart.update();
    return;
  }
  chart = new Chart(ctx, {
    type: 'line',
    data: { datasets },
    options: {
      normalized: true,
      maintainAspectRatio: false,
      interaction: { mode: 'nearest', intersect: false },
      animation: false,
      scales: {
        x: {
          type: 'time',
          time: {
            unit: unit,
            tooltipFormat: 'yyyy-MM-dd HH:mm',
            displayFormats: { hour: 'HH:mm', day: 'MMM dd', week: 'MMM dd', month: 'MMM yyyy' }
          },
          ticks: { autoSkip: true, maxRotation: 0, color: tc.text },
          grid: { color: tc.grid }
        },
        y: { beginAtZero: true, title: { display: true, text: 'Entries (last 3h)', color: tc.text }, ticks: { color: tc.text }, grid: { color: tc.grid } }
      },
      plugins: {
        annotation: { annotations: getDaySeparators() },
        legend: { display: false },
        tooltip: {
          callbacks: {
            title: (items) => new Date(items[0].raw.x).toLocaleString('en-US', {
              weekday: 'short', year: 'numeric', month: 'short', day: 'numeric',
              hour: '2-digit', minute: '2-digit', hour12: false
            }),
            label: (item) => item.dataset.label + ': ' + Math.round(item.raw.y),
            // Named once per tooltip rather than on every series line.
            footer: () => 'entries in the last 3h, not people inside'
          }
        }
      },
      elements: { line: { tension: 0.2 } }
    }
  });
}

// ---- period model ----
function periodRange() {
  if (period.mode === 'all') return { from: meta.dataStart, to: meta.dataEnd };
  if (period.mode === 'year') return { from: period.year + '-01-01', to: period.year + '-12-31' };
  if (period.mode === 'month') { const [y, m] = period.month.split('-').map(Number); return { from: period.month + '-01', to: period.month + '-' + pad(lastDay(y, m)) }; }
  if (period.mode === 'day') return { from: period.day, to: period.day };
  return { from: $('fromDate').value, to: $('toDate').value };
}
function periodLabel() {
  if (period.mode === 'all') return 'all data';
  if (period.mode === 'year') return period.year;
  if (period.mode === 'month') return monthLong(period.month);
  if (period.mode === 'day') return dayLabelText(period.day);
  const r = periodRange(); return r.from + ' → ' + r.to;
}
// Snapshot paths (contract K1). Only validated digits ever reach a path.
function snapshotKey(p) {
  if (p.mode === 'all') return 'all';
  if (p.mode === 'year') return 'year/' + p.year;
  if (p.mode === 'month') return 'month/' + p.month;
  if (p.mode === 'day') return 'day/' + p.day;
  return null;
}
function chartPath(p) { const k = snapshotKey(p); return k && ('data/chart/' + k + '.json'); }
function busynessPath(p) { const k = snapshotKey(p); return k && ('data/busyness/' + k + '.json'); }

function mkBtn(label, active, onclick) {
  const b = el('button', 'pbtn' + (active ? ' active' : ''), label);
  b.type = 'button';
  b.addEventListener('click', onclick);
  return b;
}
function renderPeriod() {
  const yr = $('yearRow');
  yr.replaceChildren(el('span', 'lbl', 'Period'));
  yr.appendChild(mkBtn('All data', period.mode === 'all', () => { period = { mode: 'all' }; apply(); }));
  meta.years.forEach(y => yr.appendChild(mkBtn(y, period.mode !== 'all' && period.year === y, () => { period = { mode: 'year', year: y }; apply(); })));

  const mr = $('monthRow');
  mr.replaceChildren();
  if (period.year) {
    meta.months.filter(m => m.slice(0, 4) === period.year).forEach(m => {
      mr.appendChild(mkBtn(monthShort(m), period.mode === 'month' && period.month === m, () => { period = { mode: 'month', year: period.year, month: m }; apply(); }));
    });
  }
}

// ---- insights ----
function setCardsMessage(text) {
  $('cards').replaceChildren(el('p', 'none', text));
}
function renderInsightsData(d) {
  const cards = $('cards');
  if (!d || !Array.isArray(d.locations) || !d.locations.length) { setCardsMessage('No data for this period.'); return; }
  cards.replaceChildren();
  d.locations.forEach((loc, i) => cards.appendChild(insightCard(loc, d.days, i)));
}

function insightCard(loc, days, idx) {
  // daily total over open hours; weekly hourly average
  const dayTotal = days.map((_, dd) => { let s = 0, has = false; for (let h = 0; h < 24; h++) if (loc.samples[dd][h] > 0) { s += loc.avg[dd][h]; has = true; } return has ? s : null; });
  let bD = null, qD = null;
  days.forEach((_, dd) => { if (dayTotal[dd] == null) return; if (bD == null || dayTotal[dd] > dayTotal[bD]) bD = dd; if (qD == null || dayTotal[dd] < dayTotal[qD]) qD = dd; });

  const hourAvg = [];
  for (let h = 0; h < 24; h++) { let s = 0, c = 0; for (let dd = 0; dd < 7; dd++) if (loc.samples[dd][h] > 0) { s += loc.avg[dd][h]; c++; } hourAvg[h] = c ? s / c : null; }
  let bH = null;
  hourAvg.forEach((v, h) => { if (v == null) return; if (bH == null || v > hourAvg[bH]) bH = h; });
  // Best time to go = quietest hour still within the gym's active window
  // (typical use >= 25% of the peak hour), so it never returns dead-of-night hours.
  let best = null;
  if (bH != null && hourAvg[bH] > 0) {
    const activeThreshold = hourAvg[bH] * 0.25;
    hourAvg.forEach((v, h) => {
      if (v == null || v < activeThreshold) return;
      if (best == null || v < hourAvg[best]) best = h;
    });
  }

  let peak = { v: -1, d: 0, h: 0 };
  for (let dd = 0; dd < 7; dd++) for (let h = 0; h < 24; h++) if (loc.avg[dd][h] > peak.v) peak = { v: loc.avg[dd][h], d: dd, h };

  const card = el('div', 'card');
  const hh = h => pad(h) + ':00';
  const rows = [];
  if (bD != null) rows.push(['Busiest day', DAY_FULL[days[bD]] || days[bD]]);
  if (qD != null) rows.push(['Quietest day', DAY_FULL[days[qD]] || days[qD]]);
  if (bH != null) rows.push(['Busiest time', hh(bH)]);
  if (best != null) rows.push(['Best time to go', hh(best)]);
  if (peak.v >= 0) rows.push(['Typical peak', Math.round(peak.v) + ' · ' + days[peak.d] + ' ' + hh(peak.h)]);

  const h3 = el('h3');
  h3.appendChild(dot(colorFor(loc.name, idx)));
  h3.appendChild(document.createTextNode(String(loc.name)));
  card.appendChild(h3);
  if (rows.length) {
    rows.forEach(r => {
      const row = el('div', 'r');
      row.appendChild(el('span', 'k', r[0]));
      row.appendChild(el('span', 'v', r[1]));
      card.appendChild(row);
    });
  } else {
    card.appendChild(el('div', 'none', 'Not enough data.'));
  }
  return card;
}

// ---- apply / actions ----
function showLoader() { $('chartLoader').hidden = false; }
function hideLoader() { $('chartLoader').hidden = true; }

// Load chart + insights for the current period. Public mode and the standard
// local periods read the snapshots; a local custom range asks the server.
async function loadPeriod(p, range) {
  if (p.mode === 'custom') {
    const gen = await fetch('generate-data-range', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(range) });
    const r = await gen.json();
    if (!gen.ok || !r.success) throw new Error(r.error || 'failed');
    const bres = await fetch('busyness-data?from=' + encodeURIComponent(range.from) + '&to=' + encodeURIComponent(range.to));
    return { chart: r.datasets, busyness: bres.ok ? await bres.json() : null };
  }
  // index.json lists the days that have a snapshot; asking for any other day
  // would only produce a 404, so it is answered as "no data" without a request.
  if (p.mode === 'day' && meta.days.length && !meta.days.includes(p.day)) return { chart: [], busyness: null };
  const [c, b] = await Promise.all([getJSON(chartPath(p)), getJSON(busynessPath(p))]);
  return { chart: c && c.datasets, busyness: b };
}

async function apply(urlMode) {
  const seq = ++applySeq;
  const status = $('status');
  renderPeriod();
  updateDayNav();
  writeURL(urlMode || 'push');
  const range = periodRange();
  if (!range.from || !range.to) { status.textContent = '✗ Pick both dates'; setTimeout(() => status.textContent = '', 3000); return; }
  $('insightsTitle').textContent = 'Insights · ' + periodLabel();
  showLoader();
  $('chartEmpty').hidden = true;
  let result;
  try {
    result = await loadPeriod(period, range);
  } catch (e) {
    if (seq !== applySeq) return;
    // A failed range request is treated like an empty one; the page stays usable.
    renderDatasets([]);
    hideLoader();
    $('chartEmpty').hidden = false;
    setCardsMessage('Could not load insights.');
    return;
  }
  if (seq !== applySeq) return; // a newer selection superseded this one
  renderDatasets(result.chart);
  hideLoader();
  $('chartEmpty').hidden = datasets.length > 0 && datasets.some(d => d.data.length);
  renderInsightsData(result.busyness);
}

function refreshDataRange() { period = { mode: 'custom' }; apply(); }
function showToday() { curDay = todayStr(); period = { mode: 'day', day: curDay }; apply(); }
function stepDay(delta) { curDay = addDays(curDay, delta); period = { mode: 'day', day: curDay }; apply(); }
function goDay() { period = { mode: 'day', day: curDay }; apply(); } // click the date label to view that day
function updateDayNav() {
  const label = $('dayLabel');
  // Keep the day cursor in sync: it follows an explicit day, adopts a custom
  // single-day range, and otherwise persists so stepping resumes where it left off.
  if (period.mode === 'day') curDay = period.day;
  else if (period.mode === 'custom') {
    const f = $('fromDate').value, t = $('toDate').value;
    if (f && t && f === t) curDay = f;
  }
  label.textContent = dayLabelText(curDay);
  label.classList.toggle('active', period.mode === 'day' && period.day === curDay);
  $('dayNext').disabled = curDay >= todayStr();
  // In public mode stepping back stops at the first day that has data.
  $('dayPrev').disabled = isPublic && !!meta.dataStart && curDay <= meta.dataStart;
}

function downloadAllCSVs() {
  const link = document.createElement('a');
  link.href = 'download-csvs'; link.download = 'gym-stats-data.zip';
  document.body.appendChild(link); link.click(); document.body.removeChild(link);
}

// ---- shareable URL (?month=YYYY-MM | ?year=YYYY | ?day=YYYY-MM-DD | ?period=all|today; local also ?from=&to=) ----
function buildQuery() {
  const p = new URLSearchParams();
  if (period.mode === 'all') p.set('period', 'all');
  else if (period.mode === 'day') p.set('day', period.day);
  else if (period.mode === 'year') p.set('year', period.year);
  else if (period.mode === 'month') p.set('month', period.month);
  else if (period.mode === 'custom') { const r = periodRange(); if (r.from) p.set('from', r.from); if (r.to) p.set('to', r.to); }
  return p.toString();
}

// 'push' adds a history entry (user selections → Back/Forward walks them);
// 'replace' rewrites the current entry (initial load, no phantom entry);
// 'none' leaves history untouched (rendering in response to popstate).
function writeURL(mode) {
  if (mode === 'none') return;
  const qs = buildQuery();
  if (mode === 'push' && ('?' + qs) === location.search) return; // skip duplicate entry
  const url = qs ? ('?' + qs) : location.pathname;
  if (mode === 'push') history.pushState(null, '', url);
  else history.replaceState(null, '', url);
}

// A period is accepted only if it is well-formed and — in public mode — falls
// inside what the snapshots actually cover. Anything else falls back to the default.
function validPeriod(p) {
  if (!p) return null;
  if (p.mode === 'day' && addDays(p.day, 0) !== p.day) return null; // e.g. 2026-02-30 is not a date
  if (p.mode === 'all') return p;
  if (p.mode === 'year') return (!isPublic || meta.years.includes(p.year)) ? p : null;
  if (p.mode === 'month') return (!isPublic || meta.months.includes(p.month)) ? p : null;
  if (p.mode === 'day') {
    if (isPublic && !(meta.dataStart && p.day >= meta.dataStart && p.day <= todayStr())) return null;
    return p;
  }
  return p.mode === 'custom' && !isPublic ? p : null;
}

function readURL() {
  const q = new URLSearchParams(location.search);
  const month = q.get('month');
  if (month && RE_MONTH.test(month)) return validPeriod({ mode: 'month', year: month.slice(0, 4), month });
  const year = q.get('year');
  if (year && RE_YEAR.test(year)) return validPeriod({ mode: 'year', year });
  const day = q.get('day');
  if (day && RE_DAY.test(day)) return validPeriod({ mode: 'day', day });
  const from = q.get('from'), to = q.get('to');
  if (!isPublic && from && to && RE_DAY.test(from) && RE_DAY.test(to)) {
    $('fromDate').value = from; $('toDate').value = to;
    return { mode: 'custom' };
  }
  const per = q.get('period');
  if (per === 'all') return { mode: 'all' };
  if (per === 'today') return validPeriod({ mode: 'day', day: todayStr() });
  return null;
}

function defaultPeriod() {
  if (meta.months.length) {
    const latest = meta.months[meta.months.length - 1];
    return { mode: 'month', year: latest.slice(0, 4), month: latest };
  }
  return { mode: 'all' };
}

// ---- time / freshness ----
function formatAge(s) {
  if (s < 60) return s + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm';
  if (s < 86400) { const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60); return h + 'h' + (m ? ' ' + m + 'm' : ''); }
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600); return d + 'd' + (h ? ' ' + h + 'h' : '');
}
function formatAgeMinutes(s) {
  if (s < 60) return 'just now';
  const m = Math.floor(s / 60);
  if (m < 120) return m + ' min ago';
  return formatAge(s) + ' ago';
}
const tallinnFmt = new Intl.DateTimeFormat('en-GB', { timeZone: TZ, weekday: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
// Weekday / hour / minute of an instant on the Tallinn wall clock, independent of the browser's zone.
function tallinnParts(ms) {
  const o = {};
  tallinnFmt.formatToParts(new Date(ms)).forEach(p => { o[p.type] = p.value; });
  return { weekday: o.weekday, hour: parseInt(o.hour, 10), hhmm: o.hour + ':' + o.minute };
}
// data/status.json carries "latest" as an RFC 3339 timestamp with an offset.
function latestMs(status) {
  if (!status || typeof status.latest !== 'string' || !status.latest) return null;
  const t = Date.parse(status.latest);
  return isNaN(t) ? null : t;
}
function statusAgeSeconds(status) {
  const t = latestMs(status);
  if (t == null) return null;
  return Math.max(0, Math.round((Date.now() - t) / 1000));
}

// One chip per gym, merging two jobs: the latest reading (count vs typical for the
// weekday + hour of that reading, on the Tallinn clock) and the chart filter (click
// to show/hide its line). Built from the union of gyms with a reading and gyms
// present in the chart, so a gym missing from either side still gets a chip.
function renderGymsRow() {
  const row = $('nowRow');
  const status = lastStatus || {};
  const live = Array.isArray(status.locations) ? status.locations : [];
  const liveByName = {};
  live.forEach(l => { liveByName[l.name] = l; });
  const inChart = new Set(datasets.map(d => d.label));

  const names = [...live.map(l => l.name), ...datasets.map(d => d.label).filter(n => !liveByName[n])];
  if (!names.length) { row.replaceChildren(); row.classList.remove('stale'); return; }

  const ms = latestMs(status);
  const age = statusAgeSeconds(status);
  // Local: counts only while the reading is fresh (30 min). Public: the latest
  // reading is always shown, but muted and marked once it is older than 3 h.
  const hasReading = ms != null;
  const showCounts = hasReading && (isPublic ? true : age < FRESH_LOCAL[1]);
  const staleReading = isPublic && hasReading && age >= STALE_READING_S;
  const parts = hasReading ? tallinnParts(ms) : null;

  let dayIdx = null, hour = null;
  if (showCounts && typical && parts) {
    const di = typical.days.indexOf(parts.weekday);
    dayIdx = di >= 0 ? di : WEEKDAYS.indexOf(parts.weekday);
    hour = parts.hour;
  }

  // "Quietest": least crowded relative to each gym's own typical peak, so bigger
  // gyms don't always win. Only over gyms with a usable reading and a peak.
  let quietest = null;
  if (showCounts && !staleReading && typical) {
    let best = Infinity;
    names.forEach(name => {
      const l = liveByName[name], grid = typical.byName[name];
      if (!l || !grid) return;
      let peak = 0;
      for (let d = 0; d < 7; d++) for (let h = 0; h < 24; h++) if (grid[d][h] > peak) peak = grid[d][h];
      if (peak < 1) return;
      const ratio = l.count / peak;
      if (ratio < best) { best = ratio; quietest = name; }
    });
  }

  row.classList.toggle('stale', staleReading);
  row.replaceChildren();
  row.appendChild(el('span', 'lbl', isPublic && parts ? 'Latest reading, ' + parts.hhmm : 'Gyms'));
  if (quietest) {
    const q = el('span', 'quietest');
    q.title = 'Least crowded relative to how busy it usually gets';
    q.appendChild(dot(colorFor(quietest, names.indexOf(quietest))));
    q.appendChild(document.createTextNode(isPublic && parts ? 'Quietest at ' + parts.hhmm + ': ' : 'Quietest now: '));
    q.appendChild(el('b', null, quietest));
    row.appendChild(q);
  }

  names.forEach((name, i) => {
    const l = liveByName[name];
    const filterable = inChart.has(name);
    const chip = el('div', 'now-chip' + (hiddenGyms.has(name) ? ' off' : '') + (filterable ? '' : ' static') + (name === quietest ? ' is-quietest' : ''));
    chip.title = filterable
      ? (hiddenGyms.has(name) ? 'Click to show on the chart' : 'Click to hide on the chart')
      : 'No data in the selected period';

    const nm = el('span', 'nm');
    nm.appendChild(dot(colorFor(name, i)));
    nm.appendChild(document.createTextNode(String(name)));
    chip.appendChild(nm);

    if (l && showCounts) {
      chip.appendChild(el('span', 'cnt', String(l.count)));
      const grid = typical && typical.byName[name];
      if (grid && dayIdx != null && dayIdx >= 0 && grid[dayIdx] && grid[dayIdx][hour] >= 0) {
        const typ = grid[dayIdx][hour];
        if (typ >= 1) {
          let cls, arrow, word;
          if (l.count > typ * 1.25) { cls = 'now-cmp-busier'; arrow = '↑'; word = 'busier than usual'; }
          else if (l.count < typ * 0.75) { cls = 'now-cmp-quieter'; arrow = '↓'; word = 'quieter than usual'; }
          else { cls = 'now-cmp-usual'; arrow = '≈'; word = 'about usual'; }
          chip.appendChild(el('span', cls, arrow + ' ' + word + ' (typ. ~' + Math.round(typ) + ')'));
        } else {
          chip.appendChild(el('span', 'now-cmp-usual', isPublic ? 'usually empty then' : 'usually empty now'));
        }
      }
    }
    if (filterable) chip.addEventListener('click', () => toggleGym(name));
    row.appendChild(chip);
  });
  if (staleReading) row.appendChild(el('span', 'lbl stale-note', 'data is stale'));
}

function setFreshness(cls, label, title) {
  const f = $('freshness');
  f.className = 'fresh ' + cls;
  f.replaceChildren(el('span', 'dot'), document.createTextNode(label));
  f.title = title || '';
}

function renderFreshness() {
  const s = lastStatus;
  const asof = $('asof');
  const age = statusAgeSeconds(s);
  if (age == null) { asof.textContent = ''; return; }
  asof.textContent = 'Data as of ' + tallinnParts(latestMs(s)).hhmm + ' (Tallinn) · ' + formatAgeMinutes(age);
}

async function pollStatus() {
  try {
    const s = await getJSON('data/status.json', { cache: 'no-store' });
    lastStatus = s;
    const age = statusAgeSeconds(s);
    if (age == null) {
      setFreshness('fresh-stale', 'No data collected', '');
      $('asof').textContent = '';
    } else {
      const [liveBelow, delayedBelow] = isPublic ? FRESH_PUBLIC : FRESH_LOCAL;
      let cls, label;
      if (age < liveBelow) { cls = 'fresh-live'; label = 'Live'; }
      else if (age < delayedBelow) { cls = 'fresh-delayed'; label = 'Delayed'; }
      else { cls = 'fresh-stale'; label = 'Collection stalled'; }
      setFreshness(cls, label, (s.locations || []).map(l => l.name + ': ' + l.count).join('   ·   '));
      renderFreshness();
    }
  } catch (e) {
    setFreshness('fresh-stale', 'status unavailable', '');
    $('asof').textContent = '';
  }
  // Always render the row: when data is stale the counts may drop off, but the
  // chart filters must stay available.
  renderGymsRow();
}

// ---- init ----
function applyMode() {
  document.querySelectorAll('.local-only').forEach(e => { e.hidden = isPublic; });
  document.querySelectorAll('.public-only').forEach(e => { e.hidden = !isPublic; });
}

async function loadMode() {
  try {
    const m = await getJSON('data/mode.json', { cache: 'no-store' });
    isPublic = !(m && m.public === false);
  } catch (e) { isPublic = true; }
  applyMode();
}

async function init() {
  await loadMode();
  try {
    const idx = await getJSON('data/index.json');
    if (idx) {
      meta = {
        today: RE_DAY.test(idx.today || '') ? idx.today : '',
        dataStart: RE_DAY.test(idx.dataStart || '') ? idx.dataStart : '',
        dataEnd: RE_DAY.test(idx.dataEnd || '') ? idx.dataEnd : '',
        days: strArray(idx.days).filter(d => RE_DAY.test(d)),
        months: strArray(idx.months).filter(m => RE_MONTH.test(m)),
        years: strArray(idx.years).filter(y => RE_YEAR.test(y))
      };
      if (!meta.years.length) meta.years = [...new Set(meta.months.map(m => m.slice(0, 4)))].sort();
    }
  } catch (e) { /* no index: fall back to "all" */ }
  try {
    const d = await getJSON('data/busyness/all.json');
    if (d) {
      typical = { days: d.days || WEEKDAYS, byName: {} };
      (d.locations || []).forEach(l => { typical.byName[l.name] = l.avg; });
    }
  } catch (e) { /* the comparison is optional */ }
  curDay = todayStr();
  period = readURL() || defaultPeriod();
  await apply('replace'); // normalize the initial entry; don't add a phantom one
}

$('dayPrev').addEventListener('click', () => stepDay(-1));
$('dayNext').addEventListener('click', () => stepDay(1));
$('dayLabel').addEventListener('click', goDay);
$('todayBtn').addEventListener('click', showToday);
$('refreshRangeBtn').addEventListener('click', refreshDataRange);
$('downloadBtn').addEventListener('click', downloadAllCSVs);

// Back/Forward: the browser has already changed the URL — re-read it and
// re-render, without writing a new history entry.
window.addEventListener('popstate', () => {
  period = readURL() || defaultPeriod();
  apply('none');
});

GymTheme.onChange(() => { if (chart) updateChart(); });

init().then(pollStatus);
// Local data moves every couple of minutes; the published copy about hourly.
setInterval(() => { pollStatus(); }, 60000);
