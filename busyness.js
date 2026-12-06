'use strict';

// ---------------------------------------------------------------------------
// Typical busyness: weekday x hour heatmap per gym, from the busyness
// snapshots (data/busyness/{all,year/YYYY,month/YYYY-MM}.json, contract K1).
// Identical in public and local mode — nothing here needs the local server.
// ---------------------------------------------------------------------------

const RAMP = ['#cde2fb', '#b7d3f6', '#9ec5f4', '#86b6ef', '#6da7ec', '#5598e7', '#3987e5', '#2a78d6', '#256abf', '#1c5cab', '#184f95', '#104281', '#0d366b'];
const DAY_FULL = { Mon: 'Monday', Tue: 'Tuesday', Wed: 'Wednesday', Thu: 'Thursday', Fri: 'Friday', Sat: 'Saturday', Sun: 'Sunday' };
const RE_MONTH = /^\d{4}-\d{2}$/;
const RE_YEAR = /^\d{4}$/;

const $ = id => document.getElementById(id);

let payload = null;
let indexMonths = [];
let selected = 0;
let period = { mode: 'all', year: null, month: null };
let mode = 'board';   // 'board' = raw counter, 'occ' = estimated people inside
let dwell = 1.5;      // assumed session length in hours (see deconvolution note)
let loadSeq = 0;      // guards against overlapping load() calls racing each other

function el(tag, className, text) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  if (text != null) e.textContent = text;
  return e;
}

function activeRamp() { return GymTheme.isDark() ? [...RAMP].slice().reverse() : RAMP; }

function hexToRgb(h) {
  return { r: parseInt(h.slice(1, 3), 16), g: parseInt(h.slice(3, 5), 16), b: parseInt(h.slice(5, 7), 16) };
}
function clamp(x, a, b) { return Math.max(a, Math.min(b, x)); }
function rampColor(t, stops) {
  t = clamp(t, 0, 1);
  const n = stops.length - 1, x = t * n, i = Math.floor(x);
  if (i >= n) return hexToRgb(stops[n]);
  const f = x - i, a = hexToRgb(stops[i]), b = hexToRgb(stops[i + 1]);
  return { r: Math.round(a.r + (b.r - a.r) * f), g: Math.round(a.g + (b.g - a.g) * f), b: Math.round(a.b + (b.b - a.b) * f) };
}
function textOn(rgb) {
  const l = (0.2126 * rgb.r + 0.7152 * rgb.g + 0.0722 * rgb.b) / 255;
  return l < 0.55 ? '#ffffff' : '#0b0b0b';
}

function monthLong(ym) {
  const [y, m] = ym.split('-').map(Number);
  return new Date(y, m - 1, 1).toLocaleString('en-US', { month: 'long', year: 'numeric' });
}
function monthShort(ym) {
  const m = Number(ym.split('-')[1]);
  return new Date(2000, m - 1, 1).toLocaleString('en-US', { month: 'short' });
}

function pbtn(label, active, onclick) {
  const b = el('button', 'pbtn' + (active ? ' active' : ''), label);
  b.type = 'button';
  b.addEventListener('click', onclick);
  return b;
}

// ---- estimated occupancy -------------------------------------------------
// The gyms count arrivals and never exits: a visitor leaves the counter
// exactly 3h after arriving (measured — 180 min at all four gyms). So a cell
// is "arrivals in the last 3h". To get people actually inside we first undo
// that rolling sum to recover arrivals per hour, then re-add only the last
// DWELL hours of them.
//
// Undoing it is an ill-conditioned deconvolution, so it is solved as a
// regularised non-negative least squares problem: minimise |A·a - C|^2 plus
// a roughness penalty, with a >= 0. On 24 hourly unknowns the normal
// equations are tiny, so they are solved exactly (Gauss elimination +
// active set) rather than iteratively.
const WINDOW_H = 3;     // measured counter window, hours
const ANCHOR_H = 4;     // rotate the day to start at 04:00, where C is reliably 0
// Roughness weight. Measured trade-off over λ = 0.25..8: the peak estimate
// moves only ~10% (T1: 25.8 -> 22.4) so conclusions barely depend on it,
// while the fit error grows 4x. λ=1 keeps max reconstruction error ~3-5% of
// peak without letting the recovered arrivals get jagged.
const LAMBDA = 1.0;

function gauss(M, b) {
  const n = b.length, A = M.map((row, i) => row.concat([b[i]]));
  for (let col = 0; col < n; col++) {
    let p = col;
    for (let r = col + 1; r < n; r++) if (Math.abs(A[r][col]) > Math.abs(A[p][col])) p = r;
    [A[col], A[p]] = [A[p], A[col]];
    if (Math.abs(A[col][col]) < 1e-12) continue;
    for (let r = col + 1; r < n; r++) {
      const f = A[r][col] / A[col][col];
      if (f) for (let c = col; c <= n; c++) A[r][c] -= f * A[col][c];
    }
  }
  const x = new Array(n).fill(0);
  for (let r = n - 1; r >= 0; r--) {
    if (Math.abs(A[r][r]) < 1e-12) continue;
    let s = A[r][n];
    for (let c = r + 1; c < n; c++) s -= A[r][c] * x[c];
    x[r] = s / A[r][r];
  }
  return x;
}

// C: 24 counter averages by hour (missing as 0) -> arrivals per hour, same indexing
function deconvolveDay(C) {
  const n = 24, L = WINDOW_H;
  const rot = i => (i + ANCHOR_H) % n;                       // solve on an anchored day
  const c = Array.from({ length: n }, (_, i) => Math.max(0, C[rot(i)] || 0));
  const AtA = Array.from({ length: n }, () => new Array(n).fill(0));
  const Atc = new Array(n).fill(0);
  for (let i = 0; i < n; i++) {
    const js = [];
    for (let j = Math.max(0, i - L + 1); j <= i; j++) js.push(j);
    for (const j of js) {
      Atc[j] += c[i];
      for (const k of js) AtA[j][k] += 1;
    }
  }
  for (let i = 1; i < n - 1; i++) {                          // second-difference penalty
    const w = [[i - 1, 1], [i, -2], [i + 1, 1]];
    for (const [j, wj] of w) for (const [k, wk] of w) AtA[j][k] += LAMBDA * wj * wk;
  }
  let free = Array.from({ length: n }, (_, i) => i), x = [];
  for (let pass = 0; pass < 12; pass++) {                     // active set for a >= 0
    x = gauss(free.map(j => free.map(k => AtA[j][k])), free.map(j => Atc[j]));
    const neg = free.filter((j, i) => x[i] < 0);
    if (!neg.length) break;
    free = free.filter(j => !neg.includes(j));
    if (!free.length) return new Array(n).fill(0);
  }
  const aRot = new Array(n).fill(0);
  free.forEach((j, i) => { aRot[j] = Math.max(0, x[i]); });
  const a = new Array(n).fill(0);
  for (let i = 0; i < n; i++) a[rot(i)] = aRot[i];           // rotate back
  return a;
}

// People inside = arrivals over the last DWELL hours (fractional hours allowed).
function occupancyFromArrivals(a, dwellH) {
  const n = 24, whole = Math.floor(dwellH), frac = dwellH - whole;
  return Array.from({ length: n }, (_, h) => {
    let s = 0;
    for (let k = 0; k < whole; k++) s += a[(h - k + n) % n];
    if (frac > 0) s += frac * a[(h - whole + n) % n];
    return s;
  });
}

// Grid actually rendered: either the raw counter or the occupancy estimate.
function displayGrid(loc) {
  // At a 3h session the estimate is the counter itself, exactly — show it
  // straight rather than round-tripping it through the deconvolution.
  if (mode === 'board' || dwell >= WINDOW_H) return loc.avg;
  return loc.avg.map(row => {
    const a = deconvolveDay(row.map(v => (v < 0 ? 0 : v)));
    const occ = occupancyFromArrivals(a, dwell);
    return row.map((v, h) => (v < 0 ? -1 : occ[h]));   // keep "no data" cells blank
  });
}

function renderModeRow() {
  const mr = $('modeRow');
  mr.replaceChildren(el('span', 'lbl', 'Show'));
  mr.appendChild(pbtn('Counter (arrivals, 3h)', mode === 'board',
    () => { mode = 'board'; renderModeRow(); render(); }));
  mr.appendChild(pbtn('Est. people inside', mode === 'occ',
    () => { mode = 'occ'; renderModeRow(); render(); }));

  const dr = $('dwellRow');
  dr.replaceChildren();
  if (mode !== 'occ') return;
  dr.appendChild(el('span', 'lbl', 'Session'));
  [[1, '1h'], [1.5, '1½h'], [2, '2h'], [2.5, '2½h'], [3, '3h']].forEach(([v, t]) => {
    dr.appendChild(pbtn(t, dwell === v, () => { dwell = v; renderModeRow(); render(); }));
  });
  const note = el('span', 'lbl note-inline', dwell === 3
    ? '— at 3h this equals the counter, by definition'
    : 'assumed — exits are not tracked, so it cannot be measured');
  dr.appendChild(note);
}

function availableMonths() {
  if (indexMonths.length) return indexMonths;
  return (payload && Array.isArray(payload.months) ? payload.months : []).filter(m => typeof m === 'string' && RE_MONTH.test(m));
}

function renderPeriod() {
  const months = availableMonths();
  const years = [...new Set(months.map(m => m.slice(0, 4)))].sort();

  const yr = $('yearRow');
  yr.replaceChildren(el('span', 'lbl', 'Period'));
  yr.appendChild(pbtn('All data', period.mode === 'all', () => {
    period = { mode: 'all', year: null, month: null };
    load();
  }));
  years.forEach(y => {
    yr.appendChild(pbtn(y, period.year === y, () => {
      period = { mode: 'year', year: y, month: null };
      load();
    }));
  });

  const mr = $('monthRow');
  mr.replaceChildren();
  if (period.year) {
    months.filter(m => m.slice(0, 4) === period.year).forEach(m => {
      mr.appendChild(pbtn(monthShort(m), period.month === m, () => {
        period = { mode: 'month', year: period.year, month: m };
        load();
      }));
    });
  }
}

// Snapshot path for the current period (contract K1); only validated digits reach it.
function snapshotPath() {
  if (period.mode === 'month' && RE_MONTH.test(period.month)) return 'data/busyness/month/' + period.month + '.json';
  if (period.mode === 'year' && RE_YEAR.test(period.year)) return 'data/busyness/year/' + period.year + '.json';
  return 'data/busyness/all.json';
}

function hasData(p) {
  return p && Array.isArray(p.locations) && p.locations.length > 0 && Array.isArray(p.days);
}

function showingText() {
  if (!hasData(payload) || !payload.readings) return 'No data for this period';
  const n = (payload.readings || 0).toLocaleString();
  if (period.mode === 'month') return 'Showing ' + monthLong(period.month) + ' · ' + n + ' readings';
  if (period.mode === 'year') return 'Showing ' + period.year + ' · ' + n + ' readings';
  return 'All data (' + payload.from + ' → ' + payload.to + ') · ' + n + ' readings';
}

async function fetchSnapshot(path) {
  const res = await fetch(path);
  if (res.status === 404) return null;
  if (!res.ok) throw new Error('HTTP ' + res.status);
  return res.json();
}

async function load() {
  const seq = ++loadSeq;
  let p = null;
  try { p = await fetchSnapshot(snapshotPath()); } catch (e) { p = null; }
  if (seq !== loadSeq) return; // a newer selection superseded this one
  payload = p || { locations: [], days: [], hours: [], readings: 0 };
  if (selected >= payload.locations.length) selected = 0;
  renderPeriod();
  renderModeRow();
  $('showing').textContent = showingText();
  renderTabs();
  render();
}

function renderTabs() {
  const tabs = $('tabs');
  tabs.replaceChildren();
  payload.locations.forEach((loc, i) => {
    const b = el('button', 'tab' + (i === selected ? ' active' : ''), String(loc.name));
    b.type = 'button';
    b.addEventListener('click', () => { selected = i; renderTabs(); render(); });
    tabs.appendChild(b);
  });
}

function setPeak(peak) {
  const peakEl = $('peak');
  if (!(peak.v > 0)) { peakEl.textContent = 'Not enough data collected for this location yet.'; return; }
  const n = Math.round(peak.v);
  peakEl.replaceChildren(
    document.createTextNode('Busiest: '),
    el('b', null, (DAY_FULL[peak.d] || peak.d) + ' ' + String(peak.h).padStart(2, '0') + ':00'),
    document.createTextNode(' — ')
  );
  if (mode === 'occ') {
    peakEl.append('about ', el('b', null, String(n)),
      ' ' + (n === 1 ? 'person' : 'people') + ' inside (assuming a ' + (dwell === 1.5 ? '1½' : dwell) + 'h session).');
  } else {
    peakEl.append('on average ', el('b', null, String(n)),
      ' ' + (n === 1 ? 'arrival' : 'arrivals') + ' in the preceding 3h.');
  }
}

function render() {
  const heat = $('heat');
  if (!hasData(payload)) {
    heat.replaceChildren();
    $('peak').textContent = 'No data for this period';
    $('legendBar').style.background = '';
    $('legendMax').textContent = '';
    return;
  }
  const loc = payload.locations[selected];
  const days = payload.days, hours = payload.hours;
  const stops = activeRamp();
  const grid = displayGrid(loc);

  // peak
  let peak = { v: -1, d: null, h: 0 };
  for (let d = 0; d < days.length; d++)
    for (let h = 0; h < 24; h++)
      if (grid[d][h] > peak.v) peak = { v: grid[d][h], d: days[d], h };
  // Colour is scaled to this gym's own busiest slot in the current mode.
  const scale = peak.v > 0 ? peak.v : 1;
  setPeak(peak);

  // table
  heat.replaceChildren();
  const thead = document.createElement('thead');
  const hr = document.createElement('tr');
  hr.appendChild(document.createElement('th'));
  hours.forEach(h => hr.appendChild(el('th', null, String(h).padStart(2, '0'))));
  thead.appendChild(hr);
  heat.appendChild(thead);

  const tb = document.createElement('tbody');
  days.forEach((day, d) => {
    const tr = document.createElement('tr');
    tr.appendChild(el('th', 'day', day));
    for (let h = 0; h < 24; h++) {
      const td = document.createElement('td');
      const v = grid[d][h], s = loc.samples[d][h];
      const when = (DAY_FULL[day] || day) + ' ' + String(h).padStart(2, '0') + ':00';
      if (v < 0 || s === 0) {
        td.className = 'empty';
        td.textContent = '·';
        td.dataset.tipTitle = when;
        td.dataset.tipBody = 'no data';
      } else {
        const rgb = rampColor(v / scale, stops);
        td.style.background = 'rgb(' + rgb.r + ',' + rgb.g + ',' + rgb.b + ')';
        td.style.color = textOn(rgb);
        td.textContent = Math.round(v);
        td.dataset.tipTitle = when;
        td.dataset.tipBody = (mode === 'occ'
          ? '≈ ' + v.toFixed(1) + ' inside\ncounter read ' + loc.avg[d][h]
          : 'avg ' + v + ' ' + (v === 1 ? 'arrival' : 'arrivals') + ' in the last 3h') +
          '\n' + s + ' reading' + (s === 1 ? '' : 's');
      }
      tr.appendChild(td);
    }
    tb.appendChild(tr);
  });
  heat.appendChild(tb);

  // legend
  const g = stops.map((c, i) => c + ' ' + Math.round(i / (stops.length - 1) * 100) + '%').join(', ');
  $('legendBar').style.background = 'linear-gradient(90deg, ' + g + ')';
  $('legendMax').textContent = peak.v > 0 ? ('peak ≈ ' + Math.round(peak.v)) : '';
}

// tooltip
const tip = $('tip');
function fillTip(td) {
  tip.replaceChildren(el('span', 'big', td.dataset.tipTitle));
  td.dataset.tipBody.split('\n').forEach(line => {
    tip.appendChild(document.createElement('br'));
    tip.appendChild(document.createTextNode(line));
  });
}
document.addEventListener('mouseover', e => {
  const td = e.target.closest && e.target.closest('td');
  if (!td || !td.dataset.tipTitle) { tip.style.opacity = 0; return; }
  fillTip(td);
  tip.style.opacity = 1;
});
document.addEventListener('mousemove', e => {
  if (tip.style.opacity === '0') return;
  const pad = 14;
  let x = e.clientX + pad, y = e.clientY + pad;
  const r = tip.getBoundingClientRect();
  if (x + r.width > window.innerWidth) x = e.clientX - r.width - pad;
  if (y + r.height > window.innerHeight) y = e.clientY - r.height - pad;
  tip.style.left = x + 'px'; tip.style.top = y + 'px';
});
document.addEventListener('mouseout', e => {
  if (e.target.closest && e.target.closest('td')) tip.style.opacity = 0;
});

GymTheme.onChange(() => { if (payload) render(); });

// ---- data freshness (same note and badge as the dashboard header) ----
const TZ = 'Europe/Tallinn';
// Freshness thresholds, seconds: [live below, delayed below] — beyond that, stalled.
const FRESH_PUBLIC = [90 * 60, 3 * 3600];
const FRESH_LOCAL = [5 * 60, 30 * 60];
let isPublic = true; // safest default until data/mode.json says otherwise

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
// Hour:minute of an instant on the Tallinn wall clock, independent of the browser's zone.
function tallinnHHMM(ms) {
  const o = {};
  tallinnFmt.formatToParts(new Date(ms)).forEach(p => { o[p.type] = p.value; });
  return o.hour + ':' + o.minute;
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

function setFreshness(cls, label, title) {
  const f = $('freshness');
  f.className = 'fresh ' + cls;
  f.replaceChildren(el('span', 'dot'), document.createTextNode(label));
  f.title = title || '';
}

async function getFresh(path) {
  const res = await fetch(path, { cache: 'no-store' });
  if (res.status === 404) return null;
  if (!res.ok) throw new Error('HTTP ' + res.status);
  return res.json();
}

async function loadMode() {
  try {
    const m = await getFresh('data/mode.json');
    isPublic = !(m && m.public === false);
  } catch (e) { isPublic = true; }
}

async function pollStatus() {
  const asof = $('asof');
  try {
    const s = await getFresh('data/status.json');
    const age = statusAgeSeconds(s);
    if (age == null) {
      setFreshness('fresh-stale', 'No data collected', '');
      asof.textContent = '';
    } else {
      const [liveBelow, delayedBelow] = isPublic ? FRESH_PUBLIC : FRESH_LOCAL;
      let cls, label;
      if (age < liveBelow) { cls = 'fresh-live'; label = 'Live'; }
      else if (age < delayedBelow) { cls = 'fresh-delayed'; label = 'Delayed'; }
      else { cls = 'fresh-stale'; label = 'Collection stalled'; }
      setFreshness(cls, label, (s.locations || []).map(l => l.name + ': ' + l.count).join('   ·   '));
      asof.textContent = 'Data as of ' + tallinnHHMM(latestMs(s)) + ' (Tallinn) · ' + formatAgeMinutes(age);
    }
  } catch (e) {
    setFreshness('fresh-stale', 'status unavailable', '');
    asof.textContent = '';
  }
}

async function init() {
  try {
    const idx = await fetchSnapshot('data/index.json');
    if (idx && Array.isArray(idx.months)) indexMonths = idx.months.filter(m => typeof m === 'string' && RE_MONTH.test(m));
  } catch (e) { /* months fall back to the payload's own list */ }
  await load();
}
init();
loadMode().then(pollStatus);
// Local data moves every couple of minutes; the published copy about hourly.
setInterval(pollStatus, 60000);
