package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type DataPoint struct {
	X string  `json:"x"`
	Y float64 `json:"y"`
}

type Dataset struct {
	Label string      `json:"label"`
	Data  []DataPoint `json:"data"`
}

type GenerateResponse struct {
	Success  bool      `json:"success"`
	Message  string    `json:"message"`
	Output   string    `json:"output,omitempty"`
	Error    string    `json:"error,omitempty"`
	Datasets []Dataset `json:"datasets,omitempty"`
}

type DateRangeRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type busyCell struct {
	sum   float64
	count int
}

type BusynessLocation struct {
	Name    string      `json:"name"`
	Avg     [][]float64 `json:"avg"`
	Samples [][]int     `json:"samples"`
	Max     float64     `json:"max"`
}

type BusynessResponse struct {
	Days        []string           `json:"days"`
	Hours       []int              `json:"hours"`
	Locations   []BusynessLocation `json:"locations"`
	GlobalMax   float64            `json:"globalMax"`
	GeneratedAt string             `json:"generatedAt"`
	DataStart   string             `json:"dataStart"`
	DataEnd     string             `json:"dataEnd"`
	Months      []string           `json:"months"`
	From        string             `json:"from"`
	To          string             `json:"to"`
	Readings    int                `json:"readings"`
}

// pickBucketMinutes chooses an aggregation interval so a wide range stays readable
// (~1200 points per series) while short ranges keep raw 2-minute detail.
func pickBucketMinutes(from, to time.Time) int {
	spanMinutes := to.Sub(from).Minutes()
	if spanMinutes <= 0 {
		return 2
	}
	target := spanMinutes / 1200.0
	ladder := []int{2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440}
	for _, step := range ladder {
		if float64(step) >= target {
			return step
		}
	}
	return ladder[len(ladder)-1]
}

// downsampleDatasets averages each series into fixed buckets aligned to Tallinn
// midnight. Empty buckets are dropped so gaps are preserved. bucketMinutes <= 2
// returns the data unchanged (raw 2-minute readings).
//
// Points are parsed in Tallinn, never in time.Local: time.Parse keeps an offset
// in the machine's zone only when that zone uses it, and gives a fixed zone
// otherwise. On a machine outside Tallinn the readings either side of a
// summer/winter switch then carried +03:00 and +02:00 fixed zones, and the
// bucket that starts at midnight split into two keys.
func downsampleDatasets(datasets []Dataset, bucketMinutes int) []Dataset {
	if bucketMinutes <= 2 {
		return datasets
	}

	out := make([]Dataset, 0, len(datasets))
	for _, ds := range datasets {
		type agg struct {
			sum   float64
			count int
			order int
		}
		buckets := make(map[string]*agg)
		var keys []string

		for _, p := range ds.Data {
			t, err := time.ParseInLocation("2006-01-02T15:04:05Z07:00", p.X, tallinnLoc)
			if err != nil {
				continue
			}
			minuteOfDay := t.Hour()*60 + t.Minute()
			floored := (minuteOfDay / bucketMinutes) * bucketMinutes
			bucketStart := time.Date(t.Year(), t.Month(), t.Day(), floored/60, floored%60, 0, 0, t.Location())
			key := bucketStart.Format("2006-01-02T15:04:05Z07:00")

			b := buckets[key]
			if b == nil {
				b = &agg{order: len(keys)}
				buckets[key] = b
				keys = append(keys, key)
			}
			b.sum += p.Y
			b.count++
		}

		points := make([]DataPoint, 0, len(keys))
		for _, key := range keys {
			b := buckets[key]
			points = append(points, DataPoint{
				X: key,
				Y: math.Round((b.sum/float64(b.count))*10) / 10,
			})
		}
		out = append(out, Dataset{Label: ds.Label, Data: points})
	}
	return out
}

func max2(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// busynessLocalTime converts a logged (timestamp, timezone) pair to Tallinn local
// time. Historic rows are logged in UTC; recent ones carry EEST/EET, which are
// Tallinn's own summer/winter zones, so their wall-clock is already local.
// zoneOffsets gives the real UTC offset for the zone abbreviations that appear
// in the logs. We cannot let time.Parse do this: with an "MST" layout Go only
// resolves an abbreviation when it matches the machine's OWN zone and silently
// assigns a ZERO offset otherwise. That made parsing depend on where the laptop
// happened to be — the same archive read in Tallinn and read abroad came out
// hours apart, and a mere restart abroad would have shifted a year of history.
// The collector now stamps a numeric offset, which needs no table at all; this
// map only has to cover rows already written.
// warnedZones keeps the unknown-timezone warning to one line per distinct label
// instead of one per CSV row.
var warnedZones sync.Map

var zoneOffsets = map[string]int{
	"UTC": 0, "GMT": 0, "Z": 0,
	"WET": 0, "WEST": 1 * 3600,
	"CET": 1 * 3600, "CEST": 2 * 3600, // continental Europe, incl. Tirane
	"EET": 2 * 3600, "EEST": 3 * 3600, // Tallinn
	"MSK": 3 * 3600,
}

// numericOffset parses "+0300", "-0530", "+03:00" or "Z" into seconds east of
// UTC. This is the unambiguous form and the one the collector writes, so any
// future timezone works without extending the table above.
func numericOffset(s string) (int, bool) {
	if s == "Z" {
		return 0, true
	}
	if len(s) < 3 || (s[0] != '+' && s[0] != '-') {
		return 0, false
	}
	digits := strings.ReplaceAll(s[1:], ":", "")
	if len(digits) != 4 {
		return 0, false
	}
	h, err1 := strconv.Atoi(digits[:2])
	m, err2 := strconv.Atoi(digits[2:])
	if err1 != nil || err2 != nil || h > 14 || m > 59 {
		return 0, false
	}
	off := h*3600 + m*60
	if s[0] == '-' {
		off = -off
	}
	return off, true
}

// busynessLocalTime converts a logged (timestamp, timezone) pair into Tallinn
// local time. The result depends only on the file contents, never on the
// machine's own timezone, so the same CSV reads identically anywhere.
func busynessLocalTime(tsStr, tzStr string, tallinn *time.Location) (time.Time, bool) {
	t, err := time.Parse("2006-01-02 15:04:05", tsStr)
	if err != nil {
		return time.Time{}, false
	}
	key := strings.ToUpper(strings.TrimSpace(tzStr))
	if key == "" {
		// Legacy rows predating the timezone column were logged in UTC.
		src := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
		return src.In(tallinn), true
	}

	if off, ok := numericOffset(key); ok {
		src := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0,
			time.FixedZone(key, off))
		return src.In(tallinn), true
	}
	if off, ok := zoneOffsets[key]; ok {
		src := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0,
			time.FixedZone(key, off))
		return src.In(tallinn), true
	}
	// Unknown label: assume the reading was written in Tallinn wall-clock time,
	// which is what a collector running at home produced. Say so once per label
	// rather than silently skewing a whole trip's worth of data the way the
	// previous silent fallback did.
	if _, seen := warnedZones.LoadOrStore(key, true); !seen {
		log.Printf("warning: unrecognised timezone %q in CSV; assuming Tallinn wall-clock. "+
			"Add it to zoneOffsets if readings look shifted.", key)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, tallinn), true
}

type StatusLocation struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	At    string `json:"at"`
}

type StatusResponse struct {
	Latest     string           `json:"latest"`
	AgeSeconds int64            `json:"ageSeconds"`
	Locations  []StatusLocation `json:"locations"`
}

// ---- local server ----

// app holds the local server's state. Every handler reads the CSVs through the
// same store and the same functions as the snapshot export (snapshot.go).
type app struct {
	store     *csvStore
	snapshots string
	now       func() time.Time

	rangeMu    sync.Mutex
	rangeCache map[string][]Dataset
}

func newApp(csvDir, snapshots string) *app {
	return &app{store: newCSVStore(csvDir), snapshots: snapshots, now: time.Now, rangeCache: map[string][]Dataset{}}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	json.NewEncoder(w).Encode(v)
}

// maxRequestBody bounds the only request body the server accepts (a date range).
const maxRequestBody = 1 << 10

func (a *app) generateDataRangeHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, GenerateResponse{Success: false, Error: "Method not allowed"})
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, GenerateResponse{Success: false, Error: "Content-Type must be application/json"})
		return
	}
	var dateRange DateRangeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody)).Decode(&dateRange); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, http.StatusRequestEntityTooLarge, GenerateResponse{Success: false, Error: "Request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, GenerateResponse{Success: false, Error: "Invalid request body"})
		return
	}

	ds, err := a.store.load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, GenerateResponse{Success: false, Error: err.Error()})
		return
	}
	if len(ds.files) == 0 {
		writeJSON(w, http.StatusInternalServerError, GenerateResponse{Success: false, Error: "no CSV files found matching gym-stats-*.csv"})
		return
	}
	csvFiles, err := ds.filesInRange(dateRange.From, dateRange.To)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, GenerateResponse{Success: false, Error: err.Error()})
		return
	}
	if len(csvFiles) == 0 {
		// An empty range is a normal outcome (e.g. stepping to a day before
		// collection started), not an error — return an empty result.
		writeJSON(w, http.StatusOK, GenerateResponse{
			Success:  true,
			Message:  fmt.Sprintf("No data for %s to %s", dateRange.From, dateRange.To),
			Datasets: []Dataset{},
		})
		return
	}

	// The newest modification time across the in-range files is part of the
	// cache key, so today's still-growing file invalidates its entries.
	var maxMtime int64
	for _, f := range csvFiles {
		if m := f.modTime.Unix(); m > maxMtime {
			maxMtime = m
		}
	}
	key := dateRange.From + "|" + dateRange.To + "|" + strconv.FormatInt(maxMtime, 10)

	bucketMinutes := 2
	fromDate, fromErr := time.Parse("2006-01-02", dateRange.From)
	toDate, toErr := time.Parse("2006-01-02", dateRange.To)
	if fromErr == nil && toErr == nil {
		bucketMinutes = pickBucketMinutes(fromDate, toDate.AddDate(0, 0, 1))
	}

	a.rangeMu.Lock()
	defer a.rangeMu.Unlock()

	if cached, ok := a.rangeCache[key]; ok {
		writeJSON(w, http.StatusOK, GenerateResponse{
			Success: true,
			Message: "Date range data generated successfully",
			Output: fmt.Sprintf("Served %d files (%s to %s) from cache\nFound %d locations with data (bucket: %d min)",
				len(csvFiles), dateRange.From, dateRange.To, len(cached), bucketMinutes),
			Datasets: cached,
		})
		return
	}

	datasets, err := ds.chartDatasets(csvFiles, dateRange.From, dateRange.To)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, GenerateResponse{Success: false, Error: fmt.Sprintf("Failed to convert CSV files: %v", err)})
		return
	}
	// Bound growth with a simple reset since keys accumulate across ranges and
	// data mutations.
	if len(a.rangeCache) > 64 {
		a.rangeCache = map[string][]Dataset{}
	}
	a.rangeCache[key] = datasets

	writeJSON(w, http.StatusOK, GenerateResponse{
		Success: true,
		Message: "Date range data generated successfully",
		Output: fmt.Sprintf("Built from %d files (%s to %s)\nFound %d locations with data (bucket: %d min)",
			len(csvFiles), dateRange.From, dateRange.To, len(datasets), bucketMinutes),
		Datasets: datasets,
	})
}

func (a *app) busynessDataHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ds, err := a.store.load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	q := r.URL.Query()
	from, to := busynessQuery(strings.TrimSpace(q.Get("month")), strings.TrimSpace(q.Get("from")), strings.TrimSpace(q.Get("to")))
	writeJSON(w, http.StatusOK, ds.busyness(from, to, a.now()))
}

// statusHandler reports the most recent reading and its age, from the newest
// CSV file by the date in its name, for the "data freshness" indicator.
func (a *app) statusHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	resp := StatusResponse{AgeSeconds: -1, Locations: []StatusLocation{}}
	if ds, err := a.store.load(); err == nil {
		if latest, locs, ok := ds.latestReadings(); ok {
			resp = StatusResponse{
				Latest:     latest.Format(isoLayout),
				AgeSeconds: int64(a.now().Sub(latest).Seconds()),
				Locations:  locs,
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *app) downloadCSVsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	entries, err := listCSV(a.store.dir)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("Error finding CSV files"))
		return
	}
	if len(entries) == 0 {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("No CSV files found"))
		return
	}

	// File name like "gym-stats-1-sep-2025_00-00-00.zip", in Tallinn time.
	now := a.now().In(tallinnLoc)
	filename := fmt.Sprintf("gym-stats-%d-%s-%d_%02d-%02d-%02d.zip",
		now.Day(), strings.ToLower(now.Month().String()[:3]), now.Year(), now.Hour(), now.Minute(), now.Second())
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))

	zipWriter := zip.NewWriter(w)
	defer zipWriter.Close()
	for _, e := range entries {
		if r.Context().Err() != nil {
			log.Printf("CSV download cancelled by the client")
			return // the browser went away: stop reading files
		}
		if err := a.addFileToZip(zipWriter, e); err != nil {
			log.Printf("Error adding file %s to zip: %v", e.name, err)
		}
	}
}

func (a *app) addFileToZip(zipWriter *zip.Writer, e csvEntry) error {
	file, err := openCSV(a.store.dir, e)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = e.name
	header.Method = zip.Deflate
	// The entry's MS-DOS date and time are written in Modified's zone: Tallinn,
	// not the machine's.
	header.Modified = info.ModTime().In(tallinnLoc)
	writer, err := zipWriter.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(writer, io.LimitReader(file, maxCSVFileBytes))
	return err
}

// ---- /data: snapshots (K1) and the mode file (K3) ----

var snapshotDayRE = regexp.MustCompile(`^(chart|busyness)/day/([0-9]{4}-[0-9]{2}-[0-9]{2})\.json$`)

func (a *app) dataHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/data/")
	if rel == "mode.json" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte("{\"public\":false}\n"))
		return
	}
	if !snapshotPathRE.MatchString(rel) {
		http.NotFound(w, r)
		return
	}
	f, err := openSnapshot(a.snapshots, rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}

	cache := "max-age=60"
	if rel == "status.json" {
		cache = "no-cache"
	} else if m := snapshotDayRE.FindStringSubmatch(rel); m != nil {
		yesterday := a.now().In(tallinnLoc).AddDate(0, 0, -1).Format("2006-01-02")
		if m[2] < yesterday {
			cache = "max-age=86400" // a finished day no longer changes
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", cache)
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// openSnapshot opens root/rel (rel already matched snapshotPathRE) without
// following a symlink at any level below root.
func openSnapshot(root, rel string) (*os.File, error) {
	parts := strings.Split(rel, "/")
	dir := root
	for _, p := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, p)
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s: not a directory", rel)
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, parts[len(parts)-1]), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s: not a regular file", rel)
	}
	return f, nil
}

// refreshSnapshots re-exports the snapshots when the CSVs or the Tallinn date
// changed since the last successful export. A failure is logged and the
// previous snapshots stay in place.
func (a *app) refreshSnapshots(last **dataset, lastDay *string) {
	ds, err := a.store.load()
	if err != nil {
		log.Printf("snapshots: %v", err)
		return
	}
	now := a.now()
	day := now.In(tallinnLoc).Format("2006-01-02")
	if ds == *last && day == *lastDay {
		return
	}
	if err := writeSnapshots(ds, a.snapshots, now); err != nil {
		log.Printf("snapshots: %v", err)
		return
	}
	*last, *lastDay = ds, day
}

const snapshotInterval = 2 * time.Minute

func (a *app) snapshotLoop() {
	var last *dataset
	var lastDay string
	a.refreshSnapshots(&last, &lastDay)
	t := time.NewTicker(snapshotInterval)
	defer t.Stop()
	for range t.C {
		a.refreshSnapshots(&last, &lastDay)
	}
}

// ---- static files ----

// publicFiles is the allowlist of static assets the server will serve (K4).
// The working directory also holds gym-config.env (API token), the collected
// CSVs and the server binary, so serving the directory wholesale would expose
// the token and a full file listing. Anything not listed here 404s.
var publicFiles = map[string]string{
	"/dashboard.html":          "dashboard.html",
	"/busyness.html":           "busyness.html",
	"/manifest.json":           "manifest.json",
	"/icon.svg":                "icon.svg",
	"/icon-192.png":            "icon-192.png",
	"/icon-512.png":            "icon-512.png",
	"/theme.js":                "theme.js",
	"/dashboard.js":            "dashboard.js",
	"/busyness.js":             "busyness.js",
	"/vendor/chart.umd.min.js": "vendor/chart.umd.min.js",
	"/vendor/chartjs-adapter-date-fns.bundle.min.js": "vendor/chartjs-adapter-date-fns.bundle.min.js",
	"/vendor/chartjs-plugin-annotation.min.js":       "vendor/chartjs-plugin-annotation.min.js",
}

func staticHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/" {
		http.Redirect(w, r, "/dashboard.html", http.StatusFound)
		return
	}
	name, ok := publicFiles[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, name)
}

// ---- request hardening ----

// contentSecurityPolicy is K6 plus frame-ancestors, which only works as a header.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'none'; " +
	"frame-ancestors 'none'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// allowedHost accepts only the names a browser on this machine uses for the
// panel, so a DNS-rebinding page (Host: attacker.example) gets nothing.
func allowedHost(host string) bool {
	name := host
	if h, port, err := net.SplitHostPort(host); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
		name = h
	}
	return name == "localhost" || name == "127.0.0.1"
}

func hostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowedHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isDynamic reports the paths that read the CSVs or the snapshots.
func isDynamic(path string) bool {
	switch path {
	case "/generate-data-range", "/busyness-data", "/status", "/download-csvs":
		return true
	}
	return strings.HasPrefix(path, "/data/")
}

// fetchSiteCheck refuses data requests that a browser marks as coming from any
// other site or origin (including other local services on another port, which
// are "same-site"). Address-bar navigation ("none") and the panel's own pages
// ("same-origin") pass; non-browser clients send no header.
func fetchSiteCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isDynamic(r.URL.Path) {
			switch r.Header.Get("Sec-Fetch-Site") {
			case "", "same-origin", "none":
			default:
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", staticHandler)
	mux.HandleFunc("/generate-data-range", a.generateDataRangeHandler)
	mux.HandleFunc("/download-csvs", a.downloadCSVsHandler)
	mux.HandleFunc("/busyness-data", a.busynessDataHandler)
	mux.HandleFunc("/status", a.statusHandler)
	mux.HandleFunc("/data/", a.dataHandler)
	return securityHeaders(hostCheck(http.NewCrossOriginProtection().Handler(fetchSiteCheck(mux))))
}

// checkLoopbackAddr refuses any listen address that is not on this machine.
func checkLoopbackAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid -addr %q: %v", addr, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("invalid -addr %q: bad port", addr)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("-addr %q is not a loopback address; the server only listens on this machine (e.g. 127.0.0.1:8822)", addr)
}

func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      120 * time.Second, // the zip of every CSV is the slowest response
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8822", "listen address; loopback only")
	csvDir := flag.String("csv-dir", ".", "flat directory with gym-stats-YYYYMMDD.csv files")
	snapshots := flag.String("snapshots", "./snapshots", "directory the server keeps its snapshots in and serves as /data/")
	export := flag.String("export", "", "write all snapshots into this directory and exit (requires -csv-dir)")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q: set the listen address with -addr, e.g. -addr 127.0.0.1:8822\n", flag.Arg(0))
		os.Exit(2)
	}

	if *export != "" {
		csvSet := false
		flag.Visit(func(f *flag.Flag) { csvSet = csvSet || f.Name == "csv-dir" })
		if !csvSet {
			fmt.Fprintln(os.Stderr, "-export requires -csv-dir")
			os.Exit(2)
		}
		if err := exportSnapshots(*csvDir, *export, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "export failed:", err)
			os.Exit(1)
		}
		return
	}

	if err := checkLoopbackAddr(*addr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	a := newApp(*csvDir, *snapshots)
	go a.snapshotLoop()

	fmt.Printf("Server running at http://%s/\n", *addr)
	fmt.Printf("Dashboard: http://%s/dashboard.html\n", *addr)
	fmt.Printf("Busyness: http://%s/busyness.html\n", *addr)
	if err := newHTTPServer(*addr, a.routes()).ListenAndServe(); err != nil {
		log.Fatal("Server failed to start: ", err)
	}
}
