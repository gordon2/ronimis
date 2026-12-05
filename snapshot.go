package main

// One code path turns the collected CSVs into everything the pages show: the
// local server's /generate-data-range, /busyness-data and /status handlers and
// the static snapshots (`gym-server -export`) that the public site is built from
// both call the functions below, so the two can never drift apart.
//
// The CSV directory is treated as untrusted input (on CI it comes from a public
// data repository): only flat, regular files named gym-stats-YYYYMMDD.csv are
// read, with size limits, and no symlink is ever followed.

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // identical Tallinn rules on every machine, CI included
)

// Limits on the CSV input. Variables, not constants, so tests can lower them.
var (
	maxCSVFileBytes  int64 = 20 << 20
	maxCSVTotalBytes int64 = 500 << 20
)

var csvNameRE = regexp.MustCompile(`^gym-stats-([0-9]{8})\.csv$`)

const isoLayout = "2006-01-02T15:04:05Z07:00"

var tallinnLoc = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Tallinn")
	if err != nil {
		return time.FixedZone("EET", 2*3600)
	}
	return loc
}()

// reading is one successful counter value. sec is the instant (Unix seconds);
// it is always shown in Tallinn time. loc indexes csvStore.names.
type reading struct {
	sec   int64
	count int
	loc   int32
}

// parsedCSV is one CSV file after a single parse.
type parsedCSV struct {
	name string // gym-stats-YYYYMMDD.csv
	date time.Time
	// busyOK: header readable and timestamp/location_name/user_count/status
	// present. The heatmap and /status read such a file; others are skipped.
	busyOK bool
	// chartErr is why the chart path refuses the file (it also needs the
	// timezone column); a chart range that includes it fails as a whole.
	chartErr error
	rows     []reading
	size     int64
	modTime  time.Time
}

// dataset is an immutable view of every CSV in the directory.
type dataset struct {
	files []*parsedCSV // sorted by name, i.e. by date
	names []string     // location names by index
	// all holds the rows of every busyOK file, sorted by instant (stable).
	all    []reading
	months []string // Tallinn months that have readings, sorted
}

func (ds *dataset) local(sec int64) time.Time { return time.Unix(sec, 0).In(tallinnLoc) }

// csvStore lists and parses a CSV directory, re-parsing only files whose size
// or modification time changed since the previous call.
type csvStore struct {
	dir string

	mu      sync.Mutex
	cache   map[string]*parsedCSV
	intern  map[string]int32
	names   []string
	last    *dataset
	lastSig string
}

func newCSVStore(dir string) *csvStore {
	return &csvStore{dir: dir, cache: map[string]*parsedCSV{}, intern: map[string]int32{}}
}

type csvEntry struct {
	name    string
	date    time.Time
	size    int64
	modTime time.Time
	info    os.FileInfo
}

// listCSV returns the gym-stats-YYYYMMDD.csv files of dir, sorted by name.
// Anything else with such a name (symlink, directory, device) is an error, as
// is a file over the size limits. Other names are ignored.
func listCSV(dir string) ([]csvEntry, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read CSV directory: %w", err)
	}
	var out []csvEntry
	var total int64
	for _, de := range des {
		m := csvNameRE.FindStringSubmatch(de.Name())
		if m == nil {
			continue
		}
		d, err := time.Parse("20060102", m[1])
		if err != nil {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, de.Name()))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", de.Name(), err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: not a regular file", de.Name())
		}
		if info.Size() > maxCSVFileBytes {
			return nil, fmt.Errorf("%s: larger than %d bytes", de.Name(), maxCSVFileBytes)
		}
		total += info.Size()
		if total > maxCSVTotalBytes {
			return nil, fmt.Errorf("CSV files together larger than %d bytes", maxCSVTotalBytes)
		}
		out = append(out, csvEntry{name: de.Name(), date: d, size: info.Size(), modTime: info.ModTime(), info: info})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// openCSV opens a listed file without following a symlink and checks that it
// is still the very file listCSV inspected.
func openCSV(dir string, e csvEntry) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, e.name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", e.name, err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, e.info) {
		f.Close()
		return nil, fmt.Errorf("%s: changed while being read", e.name)
	}
	return f, nil
}

// load returns the current dataset, re-parsing only changed files.
func (s *csvStore) load() (*dataset, error) {
	entries, err := listCSV(s.dir)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var sig strings.Builder
	files := make([]*parsedCSV, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		seen[e.name] = true
		p := s.cache[e.name]
		if p == nil || p.size != e.size || !p.modTime.Equal(e.modTime) {
			p, err = s.parse(e)
			if err != nil {
				return nil, err
			}
			s.cache[e.name] = p
		}
		files = append(files, p)
		fmt.Fprintf(&sig, "%s|%d|%d\n", e.name, e.size, e.modTime.UnixNano())
	}
	for name := range s.cache {
		if !seen[name] {
			delete(s.cache, name)
		}
	}
	if s.last != nil && s.lastSig == sig.String() {
		return s.last, nil
	}

	ds := &dataset{files: files, names: append([]string(nil), s.names...)}
	months := map[string]bool{}
	for _, f := range files {
		if !f.busyOK {
			continue
		}
		ds.all = append(ds.all, f.rows...)
	}
	sort.SliceStable(ds.all, func(i, j int) bool { return ds.all[i].sec < ds.all[j].sec })
	prev := ""
	for _, r := range ds.all {
		m := ds.local(r.sec).Format("2006-01")
		if m != prev {
			months[m] = true
			prev = m
		}
	}
	for m := range months {
		ds.months = append(ds.months, m)
	}
	sort.Strings(ds.months)
	s.last, s.lastSig = ds, sig.String()
	return ds, nil
}

func (s *csvStore) internName(name string) int32 {
	if i, ok := s.intern[name]; ok {
		return i
	}
	i := int32(len(s.names))
	s.names = append(s.names, name)
	s.intern[name] = i
	return i
}

// parse reads one file. Row rules are exactly those of the original chart,
// heatmap and status code: only status "success" rows with an integer count and
// a parseable timestamp count; malformed rows are skipped.
func (s *csvStore) parse(e csvEntry) (*parsedCSV, error) {
	f, err := openCSV(s.dir, e)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	lr := &io.LimitedReader{R: f, N: maxCSVFileBytes + 1}
	p := &parsedCSV{name: e.name, date: e.date, size: e.size, modTime: e.modTime}

	reader := csv.NewReader(lr)
	reader.LazyQuotes = true
	reader.FieldsPerRecord = -1
	tooBig := func() error { return fmt.Errorf("%s: larger than %d bytes", e.name, maxCSVFileBytes) }

	headers, err := reader.Read()
	if err != nil {
		var pe *csv.ParseError
		if err != io.EOF && !errors.As(err, &pe) {
			return nil, fmt.Errorf("%s: %w", e.name, err)
		}
		if lr.N <= 0 {
			return nil, tooBig()
		}
		p.chartErr = fmt.Errorf("failed to read CSV headers: %v", err)
		return p, nil
	}
	tsIdx, tzIdx, locIdx, cntIdx, stIdx := -1, -1, -1, -1, -1
	for i, h := range headers {
		switch h {
		case "timestamp":
			tsIdx = i
		case "timezone":
			tzIdx = i
		case "location_name":
			locIdx = i
		case "user_count":
			cntIdx = i
		case "status":
			stIdx = i
		}
	}
	if tsIdx == -1 || locIdx == -1 || cntIdx == -1 || stIdx == -1 {
		p.chartErr = fmt.Errorf("missing required columns in CSV")
		return p, nil
	}
	p.busyOK = true
	if tzIdx == -1 {
		p.chartErr = fmt.Errorf("missing required columns in CSV")
	}
	maxIdx := max2(max2(max2(tsIdx, tzIdx), max2(locIdx, cntIdx)), stIdx)

	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			var pe *csv.ParseError
			if !errors.As(err, &pe) {
				return nil, fmt.Errorf("%s: %w", e.name, err)
			}
			continue
		}
		if len(record) <= maxIdx || record[stIdx] != "success" {
			continue
		}
		count, err := strconv.Atoi(record[cntIdx])
		if err != nil {
			continue
		}
		tzVal := ""
		if tzIdx != -1 {
			tzVal = record[tzIdx]
		}
		local, ok := busynessLocalTime(record[tsIdx], tzVal, tallinnLoc)
		if !ok {
			continue
		}
		p.rows = append(p.rows, reading{sec: local.Unix(), count: count, loc: s.internName(record[locIdx])})
	}
	if lr.N <= 0 {
		return nil, tooBig()
	}
	return p, nil
}

// ---- chart (the data behind /generate-data-range) ----

// filesInRange returns the files whose name date lies in [from, to] (inclusive
// days, YYYY-MM-DD). Like the original handler it selects by file name.
func (ds *dataset) filesInRange(fromDate, toDate string) ([]*parsedCSV, error) {
	from, err := time.Parse("2006-01-02", fromDate)
	if err != nil {
		return nil, fmt.Errorf("invalid from date format: %v", err)
	}
	to, err := time.Parse("2006-01-02", toDate)
	if err != nil {
		return nil, fmt.Errorf("invalid to date format: %v", err)
	}
	var out []*parsedCSV
	for _, f := range ds.files {
		if !f.date.Before(from) && f.date.Before(to.AddDate(0, 0, 1)) {
			out = append(out, f)
		}
	}
	return out, nil
}

// chartDatasets builds one series per gym from the given files: every reading
// in Tallinn time rounded down to 2 minutes, then averaged into wider buckets
// for long ranges (see pickBucketMinutes). Points with equal timestamps keep
// file order (stable sort).
func (ds *dataset) chartDatasets(files []*parsedCSV, fromDate, toDate string) ([]Dataset, error) {
	byLoc := map[int32][]DataPoint{}
	for _, f := range files {
		if f.chartErr != nil {
			return nil, fmt.Errorf("failed to process %s: %v", f.name, f.chartErr)
		}
		for _, r := range f.rows {
			t := ds.local(r.sec)
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), (t.Minute()/2)*2, 0, 0, tallinnLoc)
			byLoc[r.loc] = append(byLoc[r.loc], DataPoint{X: t.Format(isoLayout), Y: float64(r.count)})
		}
	}
	var datasets []Dataset
	for loc, pts := range byLoc {
		sort.SliceStable(pts, func(i, j int) bool { return pts[i].X < pts[j].X })
		datasets = append(datasets, Dataset{Label: ds.names[loc], Data: pts})
	}
	sort.Slice(datasets, func(i, j int) bool { return datasets[i].Label < datasets[j].Label })

	fromT, fromErr := time.Parse("2006-01-02", fromDate)
	toT, toErr := time.Parse("2006-01-02", toDate)
	if fromErr == nil && toErr == nil {
		datasets = downsampleDatasets(datasets, pickBucketMinutes(fromT, toT.AddDate(0, 0, 1)))
	}
	return datasets, nil
}

// chartRange is the whole chart computation for one inclusive date range.
func (ds *dataset) chartRange(fromDate, toDate string) ([]Dataset, error) {
	files, err := ds.filesInRange(fromDate, toDate)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return []Dataset{}, nil
	}
	return ds.chartDatasets(files, fromDate, toDate)
}

// ---- heatmap (the data behind /busyness-data) ----

// busyness averages every reading in [from, to) (nil = open) by weekday and
// hour, per gym. dataStart/dataEnd/months always describe all the data.
func (ds *dataset) busyness(from, to *time.Time, now time.Time) BusynessResponse {
	lo, hi := 0, len(ds.all)
	if from != nil {
		f := from.Unix()
		lo = sort.Search(len(ds.all), func(i int) bool { return ds.all[i].sec >= f })
	}
	if to != nil {
		t := to.Unix()
		hi = sort.Search(len(ds.all), func(i int) bool { return ds.all[i].sec >= t })
	}
	acc := map[int32]*[7][24]busyCell{}
	for _, r := range ds.all[lo:max2(lo, hi)] {
		local := ds.local(r.sec)
		grid := acc[r.loc]
		if grid == nil {
			grid = &[7][24]busyCell{}
			acc[r.loc] = grid
		}
		d := (int(local.Weekday()) + 6) % 7 // Mon=0 ... Sun=6
		grid[d][local.Hour()].sum += float64(r.count)
		grid[d][local.Hour()].count++
	}

	type named struct {
		name string
		grid *[7][24]busyCell
	}
	list := make([]named, 0, len(acc))
	for loc, g := range acc {
		list = append(list, named{ds.names[loc], g})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].name < list[j].name })

	globalMax := 0.0
	readings := 0
	locations := make([]BusynessLocation, 0, len(list))
	for _, n := range list {
		avg := make([][]float64, 7)
		samples := make([][]int, 7)
		locMax := 0.0
		for d := 0; d < 7; d++ {
			avg[d] = make([]float64, 24)
			samples[d] = make([]int, 24)
			for h := 0; h < 24; h++ {
				c := n.grid[d][h]
				samples[d][h] = c.count
				readings += c.count
				if c.count > 0 {
					v := math.Round((c.sum/float64(c.count))*10) / 10
					avg[d][h] = v
					if v > locMax {
						locMax = v
					}
				} else {
					avg[d][h] = -1
				}
			}
		}
		if locMax > globalMax {
			globalMax = locMax
		}
		locations = append(locations, BusynessLocation{Name: n.name, Avg: avg, Samples: samples, Max: locMax})
	}

	hours := make([]int, 24)
	for i := range hours {
		hours[i] = i
	}
	dataStart, dataEnd := ds.span()
	effFrom, effTo := dataStart, dataEnd
	if from != nil {
		effFrom = from.Format("2006-01-02")
	}
	if to != nil {
		effTo = to.AddDate(0, 0, -1).Format("2006-01-02")
	}
	months := ds.months
	if months == nil {
		months = []string{}
	}
	return BusynessResponse{
		Days:        []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"},
		Hours:       hours,
		Locations:   locations,
		GlobalMax:   globalMax,
		GeneratedAt: now.In(tallinnLoc).Format("2006-01-02 15:04:05 MST"),
		DataStart:   dataStart,
		DataEnd:     dataEnd,
		Months:      months,
		From:        effFrom,
		To:          effTo,
		Readings:    readings,
	}
}

// span returns the Tallinn dates of the first and last reading ("" if none).
func (ds *dataset) span() (string, string) {
	if len(ds.all) == 0 {
		return "", ""
	}
	// ds.all is sorted by instant.
	return ds.local(ds.all[0].sec).Format("2006-01-02"), ds.local(ds.all[len(ds.all)-1].sec).Format("2006-01-02")
}

// busynessQuery turns the handler's query parameters into a range, exactly as
// the original handler did: month=YYYY-MM wins; otherwise from/to (inclusive).
func busynessQuery(monthStr, fromStr, toStr string) (from, to *time.Time) {
	if t, err := time.ParseInLocation("2006-01", monthStr, tallinnLoc); err == nil {
		end := t.AddDate(0, 1, 0)
		return &t, &end
	}
	if t, err := time.ParseInLocation("2006-01-02", fromStr, tallinnLoc); err == nil {
		from = &t
	}
	if t, err := time.ParseInLocation("2006-01-02", toStr, tallinnLoc); err == nil {
		end := t.AddDate(0, 0, 1)
		to = &end
	}
	return from, to
}

// ---- latest reading (the data behind /status) ----

// latestReadings reports, from the newest file by name, the last reading of
// each gym and the newest instant overall. ok is false when there is none.
func (ds *dataset) latestReadings() (latest time.Time, locs []StatusLocation, ok bool) {
	locs = []StatusLocation{}
	if len(ds.files) == 0 {
		return time.Time{}, locs, false
	}
	f := ds.files[len(ds.files)-1]
	if !f.busyOK {
		return time.Time{}, locs, false
	}
	type last struct {
		count int
		sec   int64
	}
	byLoc := map[int32]last{}
	var maxSec int64
	have := false
	for _, r := range f.rows {
		if cur, exists := byLoc[r.loc]; !exists || r.sec > cur.sec {
			byLoc[r.loc] = last{r.count, r.sec}
		}
		if !have || r.sec > maxSec {
			maxSec, have = r.sec, true
		}
	}
	if !have {
		return time.Time{}, locs, false
	}
	for loc, l := range byLoc {
		locs = append(locs, StatusLocation{Name: ds.names[loc], Count: l.count, At: ds.local(l.sec).Format(isoLayout)})
	}
	sort.Slice(locs, func(i, j int) bool { return locs[i].Name < locs[j].Name })
	return ds.local(maxSec), locs, true
}

// ---- snapshots (contract K1) ----

type SnapshotIndex struct {
	Today       string   `json:"today"`
	DataStart   string   `json:"dataStart"`
	DataEnd     string   `json:"dataEnd"`
	Days        []string `json:"days"`
	Months      []string `json:"months"`
	Years       []string `json:"years"`
	GeneratedAt string   `json:"generatedAt"`
}

type SnapshotStatus struct {
	Latest    string           `json:"latest"`
	Locations []StatusLocation `json:"locations"`
}

type SnapshotChart struct {
	Datasets []Dataset `json:"datasets"`
}

// snapshotPathRE matches every file the export writes, relative to its output
// directory. The server serves /data/<path> only for these names.
var snapshotPathRE = regexp.MustCompile(`^(index\.json|status\.json|(chart|busyness)/(all|day/[0-9]{4}-[0-9]{2}-[0-9]{2}|month/[0-9]{4}-[0-9]{2}|year/[0-9]{4})\.json)$`)

func encodeJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := json.NewEncoder(&b).Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// buildSnapshots computes every K1 file for the dataset, keyed by path
// relative to the output directory.
func buildSnapshots(ds *dataset, now time.Time) (map[string][]byte, error) {
	out := map[string][]byte{}
	put := func(rel string, v any) error {
		b, err := encodeJSON(v)
		if err != nil {
			return err
		}
		out[rel] = b
		return nil
	}
	chart := func(rel, from, to string) error {
		d, err := ds.chartRange(from, to)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if d == nil {
			d = []Dataset{}
		}
		return put(rel, SnapshotChart{Datasets: d})
	}

	dataStart, dataEnd := ds.span()
	days := []string{}
	for _, f := range ds.files {
		days = append(days, f.date.Format("2006-01-02"))
	}
	years := []string{}
	for _, m := range ds.months {
		if len(years) == 0 || years[len(years)-1] != m[:4] {
			years = append(years, m[:4])
		}
	}

	if err := put("busyness/all.json", ds.busyness(nil, nil, now)); err != nil {
		return nil, err
	}
	if dataStart == "" {
		if err := put("chart/all.json", SnapshotChart{Datasets: []Dataset{}}); err != nil {
			return nil, err
		}
	} else if err := chart("chart/all.json", dataStart, dataEnd); err != nil {
		return nil, err
	}
	for _, y := range years {
		from, to := busynessQuery("", y+"-01-01", y+"-12-31")
		if err := put("busyness/year/"+y+".json", ds.busyness(from, to, now)); err != nil {
			return nil, err
		}
		if err := chart("chart/year/"+y+".json", y+"-01-01", y+"-12-31"); err != nil {
			return nil, err
		}
	}
	for _, m := range ds.months {
		from, to := busynessQuery(m, "", "")
		if err := put("busyness/month/"+m+".json", ds.busyness(from, to, now)); err != nil {
			return nil, err
		}
		last := from.AddDate(0, 1, -1).Format("2006-01-02")
		if err := chart("chart/month/"+m+".json", m+"-01", last); err != nil {
			return nil, err
		}
	}
	for _, d := range days {
		from, to := busynessQuery("", d, d)
		if err := put("busyness/day/"+d+".json", ds.busyness(from, to, now)); err != nil {
			return nil, err
		}
		if err := chart("chart/day/"+d+".json", d, d); err != nil {
			return nil, err
		}
	}

	st := SnapshotStatus{Locations: []StatusLocation{}}
	if latest, locs, ok := ds.latestReadings(); ok {
		st = SnapshotStatus{Latest: latest.Format(isoLayout), Locations: locs}
	}
	if err := put("status.json", st); err != nil {
		return nil, err
	}
	return out, put("index.json", SnapshotIndex{
		Today:       now.In(tallinnLoc).Format("2006-01-02"),
		DataStart:   dataStart,
		DataEnd:     dataEnd,
		Days:        days,
		Months:      append([]string{}, ds.months...),
		Years:       years,
		GeneratedAt: now.In(tallinnLoc).Format(isoLayout),
	})
}

// exportSnapshots writes all K1 snapshots for the CSVs in csvDir into outDir.
func exportSnapshots(csvDir, outDir string, now time.Time) error {
	ds, err := newCSVStore(csvDir).load()
	if err != nil {
		return err
	}
	return writeSnapshots(ds, outDir, now)
}

// writeSnapshots writes the snapshot files atomically (temp file + rename;
// directories 0755, files 0644), the data files first and index.json/status.json
// last, then removes snapshot files that are no longer produced.
func writeSnapshots(ds *dataset, outDir string, now time.Time) error {
	files, err := buildSnapshots(ds, now)
	if err != nil {
		return err
	}
	if err := ensureRealDir(outDir); err != nil {
		return err
	}
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Slice(rels, func(i, j int) bool {
		li, lj := strings.Contains(rels[i], "/"), strings.Contains(rels[j], "/")
		if li != lj {
			return li // nested data files before the top-level index/status
		}
		return rels[i] < rels[j]
	})
	for _, rel := range rels {
		dir := outDir
		for _, part := range strings.Split(filepath.Dir(rel), "/") {
			if part == "." {
				continue
			}
			dir = filepath.Join(dir, part)
			if err := ensureRealDir(dir); err != nil {
				return err
			}
		}
		if err := writeFileAtomic(dir, filepath.Base(rel), files[rel]); err != nil {
			return err
		}
	}
	return removeStale(outDir, files)
}

// ensureRealDir creates dir (0755) or checks that it is a real directory, not
// a symlink.
func ensureRealDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		return os.Chmod(dir, 0o755)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s: not a directory", dir)
	}
	return nil
}

func writeFileAtomic(dir, name string, data []byte) error {
	path := filepath.Join(dir, name)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file", path)
		}
		if info.Mode().Perm() == 0o644 && info.Size() == int64(len(data)) {
			if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
				return nil // unchanged: keep the file and its modification time
			}
		}
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// removeStale deletes, inside outDir/chart and outDir/busyness, regular snapshot
// files that the current export did not produce, plus leftover temp files.
func removeStale(outDir string, keep map[string][]byte) error {
	for _, top := range []string{"chart", "busyness"} {
		for _, sub := range []string{"", "day", "month", "year"} {
			rel := filepath.ToSlash(filepath.Join(top, sub))
			des, err := os.ReadDir(filepath.Join(outDir, rel))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			for _, de := range des {
				if !de.Type().IsRegular() {
					continue
				}
				p := rel + "/" + de.Name()
				stale := strings.HasPrefix(de.Name(), ".tmp-") || (snapshotPathRE.MatchString(p) && keep[p] == nil)
				if stale {
					if err := os.Remove(filepath.Join(outDir, p)); err != nil {
						return err
					}
				}
			}
		}
	}
	des, err := os.ReadDir(outDir)
	if err != nil {
		return err
	}
	for _, de := range des {
		if de.Type().IsRegular() && strings.HasPrefix(de.Name(), ".tmp-") {
			os.Remove(filepath.Join(outDir, de.Name()))
		}
	}
	return nil
}
