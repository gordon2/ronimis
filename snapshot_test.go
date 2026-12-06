package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata/snapshots from testdata/csv")

const (
	testCSVDir      = "testdata/csv"
	testSnapshotDir = "testdata/snapshots"
	testGoldenDir   = "testdata/golden-handlers"
)

// testNow is the fixed "now" of the samples: the afternoon of the last sample day.
var testNow = time.Date(2026, 12, 5, 15, 0, 0, 0, tallinnLoc)

func readTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func exportTo(t *testing.T, csvDir string) string {
	t.Helper()
	out := t.TempDir()
	if err := exportSnapshots(csvDir, out, testNow); err != nil {
		t.Fatalf("export: %v", err)
	}
	return out
}

// TestExportGolden: exporting testdata/csv gives exactly testdata/snapshots.
// With a fixed "now" every byte is deterministic, generatedAt included.
// Regenerate after an intended change with: go test -run TestExportGolden -update
func TestExportGolden(t *testing.T) {
	if *update {
		os.RemoveAll(testSnapshotDir)
		if err := exportSnapshots(testCSVDir, testSnapshotDir, testNow); err != nil {
			t.Fatal(err)
		}
	}
	checkExportGolden(t)
}

func checkExportGolden(t *testing.T) {
	t.Helper()
	got := readTree(t, exportTo(t, testCSVDir))
	want := readTree(t, testSnapshotDir)
	for rel, b := range want {
		if g, ok := got[rel]; !ok {
			t.Errorf("missing %s", rel)
		} else if !bytes.Equal(g, b) {
			t.Errorf("%s differs from the golden file", rel)
		}
	}
	for rel := range got {
		if _, ok := want[rel]; !ok {
			t.Errorf("unexpected %s", rel)
		}
	}
	for rel := range got {
		if !snapshotPathRE.MatchString(rel) {
			t.Errorf("%s does not match the K1 path patterns", rel)
		}
	}
}

// ---- regression reference: the handlers as they were on main ----

var (
	reGeneratedAt = regexp.MustCompile(`"generatedAt":"[^"]*"`)
	reAgeSeconds  = regexp.MustCompile(`"ageSeconds":-?[0-9]+`)
	reOutput      = regexp.MustCompile(`"output":"[^"]*"`)
)

// normalizeHandler blanks the fields that depend on the wall clock (the
// reference was captured without a fixed clock) and, as a declared change, the
// human-readable "output" text of /generate-data-range: it used to say
// "Successfully generated gym-data.json …", and that file is no longer written.
func normalizeHandler(b []byte) []byte {
	b = reGeneratedAt.ReplaceAll(b, []byte(`"generatedAt":""`))
	b = reAgeSeconds.ReplaceAll(b, []byte(`"ageSeconds":0`))
	return reOutput.ReplaceAll(b, []byte(`"output":""`))
}

func newTestApp(t *testing.T, csvDir string) *app {
	t.Helper()
	a := newApp(csvDir, t.TempDir())
	a.now = func() time.Time { return testNow }
	return a
}

type reqOpt func(*http.Request)

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func withHost(h string) reqOpt      { return func(r *http.Request) { r.Host = h } }

func serve(h http.Handler, method, target, body string, opts ...reqOpt) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.Host = "localhost:8822"
	for _, o := range opts {
		o(r)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func rangeBody(from, to string) string {
	return fmt.Sprintf(`{"from":%q,"to":%q}`, from, to)
}

func lastDayOfMonth(m string) string {
	y, _ := strconv.Atoi(m[:4])
	mo, _ := strconv.Atoi(m[5:])
	return fmt.Sprintf("%s-%02d", m, time.Date(y, time.Month(mo)+1, 0, 0, 0, 0, 0, time.UTC).Day())
}

// handlerRequestFor maps a reference file to the request that produced it on main.
func handlerRequestFor(t *testing.T, rel string, meta BusynessResponse) (method, target, body string) {
	t.Helper()
	parts := strings.Split(strings.TrimSuffix(rel, ".json"), "/")
	switch {
	case rel == "status.json":
		return "GET", "/status", ""
	case rel == "busyness/all.json":
		return "GET", "/busyness-data", ""
	case rel == "chart/all.json":
		return "POST", "/generate-data-range", rangeBody(meta.DataStart, meta.DataEnd)
	case len(parts) != 3:
		t.Fatalf("unexpected reference file %s", rel)
	}
	kind, p := parts[1], parts[2]
	if parts[0] == "busyness" {
		switch kind {
		case "year":
			return "GET", "/busyness-data?from=" + p + "-01-01&to=" + p + "-12-31", ""
		case "month":
			return "GET", "/busyness-data?month=" + p, ""
		case "day":
			return "GET", "/busyness-data?from=" + p + "&to=" + p, ""
		}
	}
	switch kind {
	case "year":
		return "POST", "/generate-data-range", rangeBody(p+"-01-01", p+"-12-31")
	case "month":
		return "POST", "/generate-data-range", rangeBody(p+"-01", lastDayOfMonth(p))
	case "day":
		return "POST", "/generate-data-range", rangeBody(p, p)
	}
	t.Fatalf("unexpected reference file %s", rel)
	return
}

// TestHandlersMatchMainReference: after the move to the shared core, every
// response of /generate-data-range, /busyness-data and /status over
// testdata/csv equals, byte for byte, what the handlers on main returned
// (testdata/golden-handlers, captured before the refactor with file mtimes in
// name order). Excluded: the wall-clock fields and the "output" text (see
// normalizeHandler). The two declared behaviour changes are covered by
// TestStatusPicksNewestFileByName and TestChartKeepsFileOrderForEqualTimestamps.
func TestHandlersMatchMainReference(t *testing.T) {
	checkHandlersMatchMainReference(t)
}

func checkHandlersMatchMainReference(t *testing.T) {
	t.Helper()
	h := newTestApp(t, testCSVDir).routes()
	ref := readTree(t, testGoldenDir)
	var meta BusynessResponse
	if err := json.Unmarshal(ref["busyness/all.json"], &meta); err != nil {
		t.Fatal(err)
	}
	if len(ref) < 30 {
		t.Fatalf("reference has only %d files", len(ref))
	}
	for rel, want := range ref {
		method, target, body := handlerRequestFor(t, rel, meta)
		rec := serve(h, method, target, body)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %s %s → %d", rel, method, target, rec.Code)
			continue
		}
		if got := normalizeHandler(rec.Body.Bytes()); !bytes.Equal(got, normalizeHandler(want)) {
			t.Errorf("%s: response differs from main's handler", rel)
		}
	}
}

// setMachineZone makes name the machine's zone (time.Local) for the rest of
// the test.
func setMachineZone(t *testing.T, name string) {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

// machineZones are zones other than Tallinn's, on both sides of it and at
// the date line, so the outcome does not depend on where the test runs.
var machineZones = []string{"UTC", "America/New_York", "Asia/Tokyo", "Pacific/Kiritimati"}

// TestOutputIgnoresMachineZone: the snapshots and the handler responses are
// the same bytes whatever the machine's zone is. The samples include both
// summer/winter switch days, where the year and all-time charts once split the
// bucket that starts at midnight in two on machines outside Tallinn.
func TestOutputIgnoresMachineZone(t *testing.T) {
	for _, zone := range machineZones {
		t.Run(zone, func(t *testing.T) {
			setMachineZone(t, zone)
			checkExportGolden(t)
			checkHandlersMatchMainReference(t)
		})
	}
}

// TestSnapshotsMatchHandlers: each snapshot equals the live handler's answer
// for the same period on the same CSVs (without wrappers and ageSeconds).
func TestSnapshotsMatchHandlers(t *testing.T) {
	h := newTestApp(t, testCSVDir).routes()
	snaps := readTree(t, exportTo(t, testCSVDir))
	var meta BusynessResponse
	if err := json.Unmarshal(snaps["busyness/all.json"], &meta); err != nil {
		t.Fatal(err)
	}
	for rel, snap := range snaps {
		if rel == "index.json" {
			continue
		}
		method, target, body := handlerRequestFor(t, rel, meta)
		rec := serve(h, method, target, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", rel, rec.Code)
		}
		switch {
		case strings.HasPrefix(rel, "busyness/"):
			if !bytes.Equal(rec.Body.Bytes(), snap) {
				t.Errorf("%s differs from /busyness-data", rel)
			}
		case strings.HasPrefix(rel, "chart/"):
			var live, s struct {
				Datasets json.RawMessage `json:"datasets"`
			}
			json.Unmarshal(rec.Body.Bytes(), &live)
			json.Unmarshal(snap, &s)
			if !bytes.Equal(live.Datasets, s.Datasets) {
				t.Errorf("%s differs from /generate-data-range", rel)
			}
		case rel == "status.json":
			var live StatusResponse
			var s SnapshotStatus
			json.Unmarshal(rec.Body.Bytes(), &live)
			json.Unmarshal(snap, &s)
			lb, _ := json.Marshal(SnapshotStatus{Latest: live.Latest, Locations: live.Locations})
			sb, _ := json.Marshal(s)
			if !bytes.Equal(lb, sb) {
				t.Errorf("status.json differs from /status")
			}
			if strings.Contains(string(snap), "ageSeconds") {
				t.Errorf("status.json must not carry ageSeconds")
			}
		}
	}
}

func TestIndexSnapshot(t *testing.T) {
	var idx SnapshotIndex
	b, err := os.ReadFile(filepath.Join(exportTo(t, testCSVDir), "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		t.Fatal(err)
	}
	if idx.Today != "2026-12-05" || idx.DataStart != "2025-10-25" || idx.DataEnd != "2026-12-05" {
		t.Errorf("index = %+v", idx)
	}
	if strings.Join(idx.Years, ",") != "2025,2026" || len(idx.Days) != 9 || idx.Months[0] != "2025-10" {
		t.Errorf("index lists = %+v", idx)
	}
	if _, err := time.Parse(isoLayout, idx.GeneratedAt); err != nil {
		t.Errorf("generatedAt %q: %v", idx.GeneratedAt, err)
	}
}

// Declared change 1: /status (and status.json) read the newest file by the
// date in its name. main picked the most recently modified file, which on CI
// (all files fetched at once) is arbitrary.
func TestStatusPicksNewestFileByName(t *testing.T) {
	dir := t.TempDir()
	old := "timestamp,timezone,location_id,location_name,user_count,status,response\n2026-12-04 10:00:00,+0200,1,Gym,4,success,\"\"\n"
	cur := "timestamp,timezone,location_id,location_name,user_count,status,response\n2026-12-05 10:00:00,+0200,1,Gym,7,success,\"\"\n"
	os.WriteFile(filepath.Join(dir, "gym-stats-20261204.csv"), []byte(old), 0o644)
	os.WriteFile(filepath.Join(dir, "gym-stats-20261205.csv"), []byte(cur), 0o644)
	// The older day was modified last.
	os.Chtimes(filepath.Join(dir, "gym-stats-20261205.csv"), testNow.Add(-2*time.Hour), testNow.Add(-2*time.Hour))
	os.Chtimes(filepath.Join(dir, "gym-stats-20261204.csv"), testNow, testNow)

	rec := serve(newTestApp(t, dir).routes(), "GET", "/status", "")
	var s StatusResponse
	json.Unmarshal(rec.Body.Bytes(), &s)
	if s.Latest != "2026-12-05T10:00:00+02:00" || len(s.Locations) != 1 || s.Locations[0].Count != 7 {
		t.Errorf("status = %+v, want the reading from gym-stats-20261205.csv", s)
	}
}

// Declared change 2: points with the same (2-minute rounded) timestamp keep
// the order in which they appear in the files. main used an unstable sort, so
// their order could change from one request to the next.
func TestChartKeepsFileOrderForEqualTimestamps(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("timestamp,timezone,location_id,location_name,user_count,status,response\n")
	const n = 60
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "2026-12-05 10:00:%02d,+0200,1,Gym,%d,success,\"\"\n", i%60, i)
		fmt.Fprintf(&b, "2026-12-05 09:%02d:00,+0200,1,Gym,%d,success,\"\"\n", i%60, 1000+i)
	}
	os.WriteFile(filepath.Join(dir, "gym-stats-20261205.csv"), []byte(b.String()), 0o644)
	ds, err := newCSVStore(dir).load()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ds.chartRange("2026-12-05", "2026-12-05")
	if err != nil {
		t.Fatal(err)
	}
	var tenOClock []float64
	for _, p := range got[0].Data {
		if p.X == "2026-12-05T10:00:00+02:00" {
			tenOClock = append(tenOClock, p.Y)
		}
	}
	if len(tenOClock) != n {
		t.Fatalf("got %d points at 10:00, want %d", len(tenOClock), n)
	}
	for i, y := range tenOClock {
		if y != float64(i) {
			t.Fatalf("point %d at 10:00 has y=%v, want %d (file order)", i, y, i)
		}
	}
}

func TestExportEmptyDir(t *testing.T) {
	got := readTree(t, exportTo(t, t.TempDir()))
	want := map[string]string{
		"index.json":        `{"today":"2026-12-05","dataStart":"","dataEnd":"","days":[],"months":[],"years":[],"generatedAt":"2026-12-05T15:00:00+02:00"}` + "\n",
		"status.json":       `{"latest":"","locations":[]}` + "\n",
		"chart/all.json":    `{"datasets":[]}` + "\n",
		"busyness/all.json": "",
	}
	if len(got) != len(want) {
		t.Errorf("files = %v", keys(got))
	}
	for rel, w := range want {
		if w != "" && string(got[rel]) != w {
			t.Errorf("%s = %s, want %s", rel, got[rel], w)
		}
	}
	var b BusynessResponse
	if err := json.Unmarshal(got["busyness/all.json"], &b); err != nil || b.Locations == nil || len(b.Locations) != 0 || b.Months == nil {
		t.Errorf("busyness/all.json = %s", got["busyness/all.json"])
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// A gym name with markup stays a plain string: JSON escaping only, no change.
func TestExportKeepsHTMLNameAsString(t *testing.T) {
	out := exportTo(t, testCSVDir)
	var c SnapshotChart
	b, _ := os.ReadFile(filepath.Join(out, "chart/day/2026-07-18.json"))
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range c.Datasets {
		found = found || d.Label == "<b>Loft</b> & Co"
	}
	if !found {
		t.Errorf("label with markup not preserved: %s", b)
	}
	if bytes.Contains(b, []byte("<b>")) {
		t.Errorf("raw markup in JSON; expected \\u003c escaping")
	}
}

func copyCSVs(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for rel, b := range readTree(t, testCSVDir) {
		if err := os.WriteFile(filepath.Join(dir, rel), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestExportRejectsNonRegularCSV(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		dir := copyCSVs(t)
		target := filepath.Join(t.TempDir(), "elsewhere.csv")
		os.WriteFile(target, []byte("timestamp,timezone,location_id,location_name,user_count,status,response\n"), 0o644)
		if err := os.Symlink(target, filepath.Join(dir, "gym-stats-20261206.csv")); err != nil {
			t.Fatal(err)
		}
		err := exportSnapshots(dir, t.TempDir(), testNow)
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("err = %v, want not a regular file", err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		dir := copyCSVs(t)
		os.Mkdir(filepath.Join(dir, "gym-stats-20261206.csv"), 0o755)
		if err := exportSnapshots(dir, t.TempDir(), testNow); err == nil {
			t.Error("export accepted a directory named like a CSV")
		}
	})
	t.Run("fifo", func(t *testing.T) {
		dir := copyCSVs(t)
		if err := syscall.Mkfifo(filepath.Join(dir, "gym-stats-20261206.csv"), 0o644); err != nil {
			t.Skip(err)
		}
		if err := exportSnapshots(dir, t.TempDir(), testNow); err == nil {
			t.Error("export accepted a FIFO named like a CSV")
		}
	})
	t.Run("other names are ignored", func(t *testing.T) {
		dir := copyCSVs(t)
		os.WriteFile(filepath.Join(dir, "gym-config.env"), []byte("API_TOKEN=x\n"), 0o600)
		os.Symlink("/nonexistent", filepath.Join(dir, "gym-stats-latest.csv"))
		if err := exportSnapshots(dir, t.TempDir(), testNow); err != nil {
			t.Errorf("export failed on unrelated names: %v", err)
		}
	})
}

func TestExportLimits(t *testing.T) {
	defer func(f, total int64) { maxCSVFileBytes, maxCSVTotalBytes = f, total }(maxCSVFileBytes, maxCSVTotalBytes)

	maxCSVFileBytes = 20000 // the year-boundary samples are ~34 KB
	if err := exportSnapshots(testCSVDir, t.TempDir(), testNow); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("per-file limit: err = %v", err)
	}
	maxCSVFileBytes = 20 << 20
	maxCSVTotalBytes = 100000
	if err := exportSnapshots(testCSVDir, t.TempDir(), testNow); err == nil || !strings.Contains(err.Error(), "together larger") {
		t.Errorf("total limit: err = %v", err)
	}
}

func TestExportFileModes(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	out := filepath.Join(t.TempDir(), "data")
	if err := exportSnapshots(testCSVDir, out, testNow); err != nil {
		t.Fatal(err)
	}
	filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		info, _ := os.Lstat(p)
		want := os.FileMode(0o644)
		if d.IsDir() {
			want = 0o755
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v", p, info.Mode().Perm(), want)
		}
		if strings.HasPrefix(d.Name(), ".tmp-") {
			t.Errorf("leftover temp file %s", p)
		}
		return nil
	})
}

func TestExportRefusesSymlinkedOutputDirs(t *testing.T) {
	out := t.TempDir()
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, filepath.Join(out, "chart"))
	if err := exportSnapshots(testCSVDir, out, testNow); err == nil {
		t.Error("export wrote through a symlinked directory")
	}
	if des, _ := os.ReadDir(elsewhere); len(des) != 0 {
		t.Errorf("files written outside the output directory: %v", des)
	}
	link := filepath.Join(t.TempDir(), "out")
	os.Symlink(t.TempDir(), link)
	if err := exportSnapshots(testCSVDir, link, testNow); err == nil {
		t.Error("export accepted a symlink as the output directory")
	}
}

func TestExportRemovesStaleSnapshots(t *testing.T) {
	out := exportTo(t, testCSVDir)
	stale := filepath.Join(out, "chart/day/2020-01-01.json")
	other := filepath.Join(out, "chart/day/notes.txt")
	os.WriteFile(stale, []byte("{}"), 0o644)
	os.WriteFile(other, []byte("keep"), 0o644)
	if err := exportSnapshots(testCSVDir, out, testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("stale day snapshot was not removed")
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("non-snapshot file was removed")
	}
}

// A CSV whose header lacks the timezone column breaks only chart ranges that
// include it (as on main), and the export reports it instead of publishing.
func TestExportFailsOnBrokenCSV(t *testing.T) {
	dir := copyCSVs(t)
	os.WriteFile(filepath.Join(dir, "gym-stats-20261206.csv"), []byte("timestamp,location_name,user_count,status\n2026-12-06 10:00:00,Gym,3,success\n"), 0o644)
	if err := exportSnapshots(dir, t.TempDir(), testNow); err == nil || !strings.Contains(err.Error(), "missing required columns") {
		t.Errorf("err = %v", err)
	}
}
