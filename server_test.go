package main

import (
	"archive/zip"
	"bytes"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadTallinn(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Tallinn")
	if err != nil {
		t.Skipf("Europe/Tallinn tzdata unavailable: %v", err)
	}
	return loc
}

func TestBusynessLocalTime(t *testing.T) {
	tallinn := loadTallinn(t)

	t.Run("UTC summer converts to UTC+3", func(t *testing.T) {
		got, ok := busynessLocalTime("2025-07-01 09:00:00", "UTC", tallinn)
		if !ok {
			t.Fatal("expected ok == true")
		}
		if got.Hour() != 12 {
			t.Errorf("hour = %d, want 12", got.Hour())
		}
		wantInstant := time.Date(2025, 7, 1, 9, 0, 0, 0, time.UTC)
		if !got.Equal(wantInstant) {
			t.Errorf("instant = %v, want %v", got.UTC(), wantInstant)
		}
	})

	t.Run("UTC winter converts to UTC+2", func(t *testing.T) {
		got, ok := busynessLocalTime("2025-12-01 09:00:00", "UTC", tallinn)
		if !ok {
			t.Fatal("expected ok == true")
		}
		if got.Hour() != 11 {
			t.Errorf("hour = %d, want 11", got.Hour())
		}
	})

	t.Run("EEST wall-clock preserved as local", func(t *testing.T) {
		got, ok := busynessLocalTime("2026-07-18 16:35:39", "EEST", tallinn)
		if !ok {
			t.Fatal("expected ok == true")
		}
		if got.Hour() != 16 || got.Minute() != 35 {
			t.Errorf("wall-clock = %02d:%02d, want 16:35", got.Hour(), got.Minute())
		}
		if got.Location() != tallinn {
			t.Errorf("location = %v, want Europe/Tallinn", got.Location())
		}
	})

	t.Run("EET wall-clock preserved as local", func(t *testing.T) {
		got, ok := busynessLocalTime("2025-12-01 09:00:00", "EET", tallinn)
		if !ok {
			t.Fatal("expected ok == true")
		}
		if got.Hour() != 9 {
			t.Errorf("hour = %d, want 9 (wall-clock preserved)", got.Hour())
		}
	})

	t.Run("empty tz treated as UTC", func(t *testing.T) {
		got, ok := busynessLocalTime("2025-07-01 09:00:00", "", tallinn)
		if !ok {
			t.Fatal("expected ok == true")
		}
		if got.Hour() != 12 {
			t.Errorf("hour = %d, want 12", got.Hour())
		}
	})

	t.Run("GMT and Z aliases and case-insensitivity", func(t *testing.T) {
		for _, tz := range []string{"GMT", "Z", "  utc  ", "z"} {
			got, ok := busynessLocalTime("2025-07-01 09:00:00", tz, tallinn)
			if !ok {
				t.Fatalf("tz %q: expected ok == true", tz)
			}
			if got.Hour() != 12 {
				t.Errorf("tz %q: hour = %d, want 12", tz, got.Hour())
			}
		}
	})

	t.Run("invalid timestamp returns false", func(t *testing.T) {
		got, ok := busynessLocalTime("not-a-timestamp", "UTC", tallinn)
		if ok {
			t.Errorf("expected ok == false, got %v", got)
		}
		if !got.IsZero() {
			t.Errorf("expected zero time, got %v", got)
		}
	})
}

func TestBusynessLocalTimeZoneOffsets(t *testing.T) {
	tallinn := loadTallinn(t)

	// Each case is the absolute instant the reading really happened at, so the
	// assertion cannot pass just because the test machine sits in that zone.
	cases := []struct {
		name    string
		ts, tz  string
		wantUTC time.Time
	}{
		// Tallinn's own zones: the collector's normal output, unchanged.
		{"EEST is UTC+3", "2026-09-13 17:17:49", "EEST", time.Date(2026, 9, 13, 14, 17, 49, 0, time.UTC)},
		{"EET is UTC+2", "2026-12-01 09:00:00", "EET", time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC)},
		// Written while the laptop was in Albania. Previously read as Tallinn
		// wall-clock, putting these readings an hour earlier than they happened.
		{"CEST is UTC+2", "2026-09-13 17:17:49", "CEST", time.Date(2026, 9, 13, 15, 17, 49, 0, time.UTC)},
		{"CET is UTC+1", "2026-12-01 09:00:00", "CET", time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)},
		// The numeric form the collector writes now — works for any country.
		{"numeric +0300", "2026-09-13 17:17:49", "+0300", time.Date(2026, 9, 13, 14, 17, 49, 0, time.UTC)},
		{"numeric +0900", "2026-09-13 17:17:49", "+0900", time.Date(2026, 9, 13, 8, 17, 49, 0, time.UTC)},
		{"numeric -0400", "2026-09-13 17:17:49", "-0400", time.Date(2026, 9, 13, 21, 17, 49, 0, time.UTC)},
		{"numeric with colon", "2026-09-13 17:17:49", "+05:30", time.Date(2026, 9, 13, 11, 47, 49, 0, time.UTC)},
		{"UTC label", "2026-09-13 17:17:49", "UTC", time.Date(2026, 9, 13, 17, 17, 49, 0, time.UTC)},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := busynessLocalTime(c.ts, c.tz, tallinn)
			if !ok {
				t.Fatal("expected ok == true")
			}
			if !got.Equal(c.wantUTC) {
				t.Errorf("instant = %v, want %v", got.UTC(), c.wantUTC)
			}
			if got.Location() != tallinn {
				t.Errorf("location = %v, want Europe/Tallinn", got.Location())
			}
		})
	}

	t.Run("unknown label falls back to Tallinn wall-clock", func(t *testing.T) {
		got, ok := busynessLocalTime("2026-09-13 17:17:49", "XYZT", tallinn)
		if !ok {
			t.Fatal("expected ok == true")
		}
		if got.Hour() != 17 || got.Minute() != 17 {
			t.Errorf("wall-clock = %02d:%02d, want 17:17", got.Hour(), got.Minute())
		}
	})
}

func TestNumericOffset(t *testing.T) {
	good := map[string]int{
		"+0000": 0, "Z": 0, "+0300": 3 * 3600, "-0400": -4 * 3600,
		"+05:30": 5*3600 + 30*60, "-03:30": -(3*3600 + 30*60), "+1400": 14 * 3600,
	}
	for in, want := range good {
		if got, ok := numericOffset(in); !ok || got != want {
			t.Errorf("numericOffset(%q) = %d, %v; want %d, true", in, got, ok, want)
		}
	}
	// Abbreviations and junk must not be mistaken for offsets.
	for _, in := range []string{"", "EEST", "CEST", "+03", "+0361", "+1500", "0300", "++0300", "+03:0"} {
		if got, ok := numericOffset(in); ok {
			t.Errorf("numericOffset(%q) = %d, true; want not ok", in, got)
		}
	}
}

func TestPickBucketMinutes(t *testing.T) {
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("one day span stays raw", func(t *testing.T) {
		got := pickBucketMinutes(base, base.AddDate(0, 0, 1))
		if got != 2 {
			t.Errorf("got %d, want 2", got)
		}
	})

	t.Run("31 day span picks a mid ladder value", func(t *testing.T) {
		got := pickBucketMinutes(base, base.AddDate(0, 0, 31))
		if got <= 2 || got > 120 {
			t.Errorf("got %d, want in (2, 120]", got)
		}
		if got != 60 {
			t.Errorf("got %d, want 60", got)
		}
	})

	t.Run("95 day span picks 120", func(t *testing.T) {
		got := pickBucketMinutes(base, base.AddDate(0, 0, 95))
		if got != 120 {
			t.Errorf("got %d, want 120", got)
		}
	})

	t.Run("five year span caps at 1440", func(t *testing.T) {
		got := pickBucketMinutes(base, base.AddDate(5, 0, 0))
		if got != 1440 {
			t.Errorf("got %d, want 1440", got)
		}
	})

	t.Run("negative span returns 2", func(t *testing.T) {
		got := pickBucketMinutes(base.AddDate(0, 0, 1), base)
		if got != 2 {
			t.Errorf("got %d, want 2", got)
		}
	})

	t.Run("zero span returns 2", func(t *testing.T) {
		got := pickBucketMinutes(base, base)
		if got != 2 {
			t.Errorf("got %d, want 2", got)
		}
	})
}

func TestDownsampleDatasets(t *testing.T) {
	t.Run("bucketMinutes<=2 returns input unchanged", func(t *testing.T) {
		in := []Dataset{{
			Label: "gym",
			Data: []DataPoint{
				{X: "2025-10-01T10:00:00+03:00", Y: 6},
				{X: "2025-10-01T10:20:00+03:00", Y: 9},
			},
		}}
		for _, bm := range []int{0, 1, 2} {
			out := downsampleDatasets(in, bm)
			if len(out) != len(in) {
				t.Fatalf("bm=%d: len = %d, want %d", bm, len(out), len(in))
			}
			if len(out[0].Data) != len(in[0].Data) {
				t.Errorf("bm=%d: points = %d, want %d", bm, len(out[0].Data), len(in[0].Data))
			}
		}
	})

	t.Run("60 minute buckets average and preserve order", func(t *testing.T) {
		in := []Dataset{{
			Label: "gym",
			Data: []DataPoint{
				{X: "2025-10-01T10:00:00+03:00", Y: 6},
				{X: "2025-10-01T10:20:00+03:00", Y: 9},
				{X: "2025-10-01T10:40:00+03:00", Y: 12},
				{X: "2025-10-01T11:10:00+03:00", Y: 4},
			},
		}}
		out := downsampleDatasets(in, 60)
		if len(out) != 1 {
			t.Fatalf("datasets = %d, want 1", len(out))
		}
		pts := out[0].Data
		if len(pts) != 2 {
			t.Fatalf("points = %d, want 2", len(pts))
		}

		if got, want := pts[0].X, "2025-10-01T10:00:00+03:00"; got != want {
			t.Errorf("pts[0].X = %q, want %q", got, want)
		}
		if math.Abs(pts[0].Y-9) > 1e-9 {
			t.Errorf("pts[0].Y = %v, want 9", pts[0].Y)
		}

		if got, want := pts[1].X, "2025-10-01T11:00:00+03:00"; got != want {
			t.Errorf("pts[1].X = %q, want %q", got, want)
		}
		if math.Abs(pts[1].Y-4) > 1e-9 {
			t.Errorf("pts[1].Y = %v, want 4", pts[1].Y)
		}

		if pts[0].X >= pts[1].X {
			t.Errorf("chronological order not preserved: %q then %q", pts[0].X, pts[1].X)
		}
	})

	t.Run("averages rounded to one decimal", func(t *testing.T) {
		in := []Dataset{{
			Label: "gym",
			Data: []DataPoint{
				{X: "2025-10-01T10:00:00+03:00", Y: 1},
				{X: "2025-10-01T10:30:00+03:00", Y: 2},
				{X: "2025-10-01T10:50:00+03:00", Y: 2},
			},
		}}
		out := downsampleDatasets(in, 60)
		if len(out[0].Data) != 1 {
			t.Fatalf("points = %d, want 1", len(out[0].Data))
		}
		// (1+2+2)/3 = 1.6666... rounds to 1.7
		if math.Abs(out[0].Data[0].Y-1.7) > 1e-9 {
			t.Errorf("Y = %v, want 1.7", out[0].Data[0].Y)
		}
	})

	t.Run("invalid X points are skipped", func(t *testing.T) {
		in := []Dataset{{
			Label: "gym",
			Data: []DataPoint{
				{X: "garbage", Y: 100},
				{X: "2025-10-01T10:00:00+03:00", Y: 6},
			},
		}}
		out := downsampleDatasets(in, 60)
		if len(out[0].Data) != 1 {
			t.Fatalf("points = %d, want 1", len(out[0].Data))
		}
		if math.Abs(out[0].Data[0].Y-6) > 1e-9 {
			t.Errorf("Y = %v, want 6", out[0].Data[0].Y)
		}
	})
}

// ---- local server hardening (task 1) ----

// hardenedApp is the server over the sample CSVs with its snapshots exported.
func hardenedApp(t *testing.T) (*app, http.Handler) {
	t.Helper()
	a := newTestApp(t, testCSVDir)
	ds, err := a.store.load()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSnapshots(ds, a.snapshots, testNow); err != nil {
		t.Fatal(err)
	}
	return a, a.routes()
}

func TestNoCORS(t *testing.T) {
	_, h := hardenedApp(t)
	for _, c := range []struct{ method, target, body string }{
		{"GET", "/status", ""},
		{"GET", "/busyness-data", ""},
		{"POST", "/generate-data-range", rangeBody("2026-07-18", "2026-07-18")},
		{"GET", "/data/index.json", ""},
		{"GET", "/dashboard.html", ""},
		{"OPTIONS", "/status", ""},
		{"OPTIONS", "/generate-data-range", ""},
	} {
		rec := serve(h, c.method, c.target, c.body, withHeader("Origin", "http://localhost:8822"))
		for k := range rec.Header() {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s %s sets %s", c.method, c.target, k)
			}
		}
		if c.method == "OPTIONS" && rec.Code == http.StatusOK {
			t.Errorf("OPTIONS %s answered 200 (preflight support)", c.target)
		}
	}
}

func TestHostCheck(t *testing.T) {
	_, h := hardenedApp(t)
	for host, want := range map[string]int{
		"localhost:8822":  200,
		"127.0.0.1:8822":  200,
		"localhost":       200,
		"127.0.0.1":       200,
		"localhost:9999":  200,
		"evil.example":    403,
		"evil.example:80": 403,
		"localhost.evil":  403,
		"127.0.0.1:x":     403,
		"[::1]:8822":      403,
		"":                403,
	} {
		if got := serve(h, "GET", "/status", "", withHost(host)).Code; got != want {
			t.Errorf("Host %q → %d, want %d", host, got, want)
		}
	}
}

func TestCrossOriginPostRefused(t *testing.T) {
	_, h := hardenedApp(t)
	body := rangeBody("2026-07-18", "2026-07-18")
	cases := []struct {
		name string
		opts []reqOpt
		want int
	}{
		{"same-origin", []reqOpt{withHeader("Sec-Fetch-Site", "same-origin")}, 200},
		{"no browser headers (curl)", nil, 200},
		{"cross-site", []reqOpt{withHeader("Sec-Fetch-Site", "cross-site")}, 403},
		{"same-site (other local port)", []reqOpt{withHeader("Sec-Fetch-Site", "same-site")}, 403},
		{"foreign Origin without Sec-Fetch-Site", []reqOpt{withHeader("Origin", "http://evil.example")}, 403},
		{"other localhost port Origin", []reqOpt{withHeader("Origin", "http://localhost:9999")}, 403},
	}
	for _, c := range cases {
		if got := serve(h, "POST", "/generate-data-range", body, c.opts...).Code; got != c.want {
			t.Errorf("%s → %d, want %d", c.name, got, c.want)
		}
	}
}

func TestSecFetchSiteOnDataEndpoints(t *testing.T) {
	_, h := hardenedApp(t)
	for _, target := range []string{"/status", "/busyness-data", "/download-csvs", "/data/index.json", "/data/mode.json"} {
		for site, want := range map[string]int{"cross-site": 403, "same-site": 403, "same-origin": 200, "none": 200, "": 200} {
			var opts []reqOpt
			if site != "" {
				opts = append(opts, withHeader("Sec-Fetch-Site", site))
			}
			if got := serve(h, "GET", target, "", opts...).Code; got != want {
				t.Errorf("GET %s with Sec-Fetch-Site %q → %d, want %d", target, site, got, want)
			}
		}
	}
	// A link from elsewhere may still open the page itself.
	if got := serve(h, "GET", "/dashboard.html", "", withHeader("Sec-Fetch-Site", "cross-site")).Code; got != 200 {
		t.Errorf("cross-site navigation to the page → %d, want 200", got)
	}
}

func TestPostContentTypeAndSize(t *testing.T) {
	_, h := hardenedApp(t)
	ok := rangeBody("2026-07-18", "2026-07-18")
	if got := serve(h, "POST", "/generate-data-range", ok, withHeader("Content-Type", "text/plain")).Code; got != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain → %d, want 415", got)
	}
	if got := serve(h, "POST", "/generate-data-range", ok, withHeader("Content-Type", "application/x-www-form-urlencoded")).Code; got != http.StatusUnsupportedMediaType {
		t.Errorf("form → %d, want 415", got)
	}
	if got := serve(h, "POST", "/generate-data-range", ok, withHeader("Content-Type", "application/json; charset=utf-8")).Code; got != 200 {
		t.Errorf("application/json; charset=utf-8 → %d, want 200", got)
	}
	big := `{"from":"2026-07-18","to":"2026-07-18","pad":"` + strings.Repeat("x", 2048) + `"}`
	if got := serve(h, "POST", "/generate-data-range", big).Code; got != http.StatusRequestEntityTooLarge {
		t.Errorf("2 KB body → %d, want 413", got)
	}
	if got := serve(h, "GET", "/generate-data-range", "").Code; got != http.StatusMethodNotAllowed {
		t.Errorf("GET /generate-data-range → %d, want 405", got)
	}
}

func TestGenerateDataRemovedAndNothingWritten(t *testing.T) {
	dir := copyCSVs(t)
	a := newTestApp(t, dir)
	h := a.routes()
	for _, m := range []string{"GET", "POST"} {
		// The route is gone: GET falls through to the static allowlist (404),
		// POST to its method check (405).
		rec := serve(h, m, "/generate-data", "{}")
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /generate-data → %d, want 404/405", m, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "success") {
			t.Errorf("%s /generate-data still answers: %s", m, rec.Body.String())
		}
	}
	serve(h, "POST", "/generate-data-range", rangeBody("2025-10-25", "2026-12-05"))
	serve(h, "GET", "/busyness-data", "")
	before := readTree(t, testCSVDir)
	after := readTree(t, dir)
	if len(after) != len(before) {
		t.Errorf("CSV directory changed: %v", keys(after))
	}
	if _, err := os.Stat("gym-data.json"); err == nil {
		t.Error("gym-data.json exists in the package directory")
	}
}

func TestSecurityHeaders(t *testing.T) {
	_, h := hardenedApp(t)
	for _, target := range []string{"/dashboard.html", "/status", "/data/index.json", "/nope"} {
		rec := serve(h, "GET", target, "")
		want := map[string]string{
			"Content-Security-Policy":      contentSecurityPolicy,
			"X-Content-Type-Options":       "nosniff",
			"Referrer-Policy":              "no-referrer",
			"Cross-Origin-Opener-Policy":   "same-origin",
			"Cross-Origin-Resource-Policy": "same-origin",
		}
		for k, v := range want {
			if got := rec.Header().Get(k); got != v {
				t.Errorf("%s: %s = %q, want %q", target, k, got, v)
			}
		}
	}
	for _, part := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'", "form-action 'none'", "base-uri 'none'", "connect-src 'self'"} {
		if !strings.Contains(contentSecurityPolicy, part) {
			t.Errorf("CSP lacks %s", part)
		}
	}
	// Refused requests carry the headers too.
	if got := serve(h, "GET", "/status", "", withHost("evil.example")).Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Error("403 for a foreign Host lacks security headers")
	}
}

func TestStaticAllowlist(t *testing.T) {
	_, h := hardenedApp(t)
	for _, p := range []string{"/gym-config.env", "/server.go", "/go.mod", "/gym-stats-20261205.csv", "/.git/config", "/snapshots/index.json", "/testdata/csv/gym-stats-20261205.csv", "/vendor/CHECKSUMS", "/backup.sh"} {
		if got := serve(h, "GET", p, "").Code; got != http.StatusNotFound {
			t.Errorf("GET %s → %d, want 404", p, got)
		}
	}
	if got := serve(h, "GET", "/", "").Code; got != http.StatusFound {
		t.Errorf("GET / → %d, want 302", got)
	}
}

func TestDataEndpoint(t *testing.T) {
	a, h := hardenedApp(t)
	cases := []struct{ path, cache string }{
		{"/data/mode.json", "no-cache"},
		{"/data/status.json", "no-cache"},
		{"/data/index.json", "max-age=60"},
		{"/data/chart/all.json", "max-age=60"},
		{"/data/chart/year/2026.json", "max-age=60"},
		{"/data/busyness/month/2026-12.json", "max-age=60"},
		{"/data/chart/day/2026-12-05.json", "max-age=60"},       // today
		{"/data/busyness/day/2026-07-18.json", "max-age=86400"}, // long finished
		{"/data/chart/day/2025-10-25.json", "max-age=86400"},
	}
	for _, c := range cases {
		rec := serve(h, "GET", c.path, "")
		if rec.Code != 200 {
			t.Errorf("%s → %d", c.path, rec.Code)
			continue
		}
		if got := rec.Header().Get("Cache-Control"); got != c.cache {
			t.Errorf("%s Cache-Control = %q, want %q", c.path, got, c.cache)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("%s Content-Type = %q", c.path, got)
		}
	}
	if body := serve(h, "GET", "/data/mode.json", "").Body.String(); strings.TrimSpace(body) != `{"public":false}` {
		t.Errorf("mode.json = %q", body)
	}
	// Yesterday is still "recent".
	os.WriteFile(filepath.Join(a.snapshots, "chart/day/2026-12-04.json"), []byte("{}\n"), 0o644)
	if got := serve(h, "GET", "/data/chart/day/2026-12-04.json", "").Header().Get("Cache-Control"); got != "max-age=60" {
		t.Errorf("yesterday Cache-Control = %q, want max-age=60", got)
	}
	for _, p := range []string{"/data/", "/data/chart/", "/data/foo.json", "/data/chart/day/2026-7-18.json", "/data/chart/week/2026-01.json", "/data/chart/day/2020-01-01.json", "/data/..%2fgym-config.env", "/data/index.json.bak"} {
		if got := serve(h, "GET", p, "").Code; got == 200 {
			t.Errorf("GET %s → 200, want refusal", p)
		}
	}
	if got := serve(h, "POST", "/data/index.json", "{}").Code; got == 200 {
		t.Error("POST /data/index.json accepted")
	}
}

func TestDataEndpointRefusesSymlinks(t *testing.T) {
	a, h := hardenedApp(t)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(secret, []byte("API_TOKEN=nope"), 0o600)
	idx := filepath.Join(a.snapshots, "index.json")
	os.Remove(idx)
	os.Symlink(secret, idx)
	if rec := serve(h, "GET", "/data/index.json", ""); rec.Code == 200 || strings.Contains(rec.Body.String(), "API_TOKEN") {
		t.Errorf("symlinked snapshot served: %d %q", rec.Code, rec.Body.String())
	}
	other := t.TempDir()
	os.MkdirAll(filepath.Join(other, "day"), 0o755)
	os.WriteFile(filepath.Join(other, "day", "2026-07-18.json"), []byte(`{"x":1}`), 0o644)
	os.RemoveAll(filepath.Join(a.snapshots, "busyness"))
	os.Symlink(other, filepath.Join(a.snapshots, "busyness"))
	if got := serve(h, "GET", "/data/busyness/day/2026-07-18.json", "").Code; got == 200 {
		t.Error("snapshot served through a symlinked directory")
	}
}

func TestCheckLoopbackAddr(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:8822", "localhost:8822", "[::1]:8822", "127.0.0.1:0"} {
		if err := checkLoopbackAddr(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{":8822", "0.0.0.0:8822", "[::]:8822", "203.0.113.7:8822", "example.com:8822", "127.0.0.1", "8822", "127.0.0.1:99999"} {
		if err := checkLoopbackAddr(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestServerLimits(t *testing.T) {
	s := newHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.WriteTimeout <= 0 || s.IdleTimeout <= 0 {
		t.Errorf("missing timeouts: %+v", s)
	}
	if s.MaxHeaderBytes <= 0 || s.MaxHeaderBytes > 64<<10 {
		t.Errorf("MaxHeaderBytes = %d", s.MaxHeaderBytes)
	}
}

func TestRefreshSnapshotsOnlyWhenChanged(t *testing.T) {
	dir := copyCSVs(t)
	a := newTestApp(t, dir)
	var last *dataset
	var day string
	a.refreshSnapshots(&last, &day)
	idx := filepath.Join(a.snapshots, "index.json")
	st1, err := os.Stat(idx)
	if err != nil {
		t.Fatal(err)
	}
	first := last
	a.refreshSnapshots(&last, &day)
	if last != first {
		t.Error("unchanged CSVs re-exported")
	}
	// A new reading in today's file triggers a new export.
	f, _ := os.OpenFile(filepath.Join(dir, "gym-stats-20261205.csv"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("2026-12-05 14:40:39,+0200,1,Alpha Wall,11,success,\"\"\n")
	f.Close()
	a.refreshSnapshots(&last, &day)
	if last == first {
		t.Fatal("changed CSV not re-exported")
	}
	b, _ := os.ReadFile(filepath.Join(a.snapshots, "status.json"))
	if !strings.Contains(string(b), `"latest":"2026-12-05T14:40:39+02:00"`) {
		t.Errorf("status.json not refreshed: %s", b)
	}
	_ = st1
}

// TestDownloadCSVsIgnoresMachineZone: the zip's file name is in Tallinn time
// and its entries' times in UTC (zip.FileInfoHeader stores UTC), whatever the
// machine's zone is.
func TestDownloadCSVsIgnoresMachineZone(t *testing.T) {
	for _, zone := range machineZones {
		t.Run(zone, func(t *testing.T) {
			setMachineZone(t, zone)
			dir := copyCSVs(t)
			modTime := time.Date(2026, 12, 5, 13, 4, 6, 0, tallinnLoc)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if err := os.Chtimes(filepath.Join(dir, e.Name()), modTime, modTime); err != nil {
					t.Fatal(err)
				}
			}
			a := newTestApp(t, dir)
			a.now = func() time.Time { return testNow.In(time.Local) } // like time.Now
			rec := serve(a.routes(), "GET", "/download-csvs", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d", rec.Code)
			}
			want := `attachment; filename="gym-stats-5-dec-2026_15-00-00.zip"`
			if got := rec.Header().Get("Content-Disposition"); got != want {
				t.Errorf("Content-Disposition = %q, want %q", got, want)
			}
			zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
			if err != nil {
				t.Fatal(err)
			}
			if len(zr.File) == 0 {
				t.Fatal("empty zip")
			}
			for _, f := range zr.File {
				// Modified carries the entry's MS-DOS wall clock in the zone
				// that its UTC extended timestamp implies.
				if got := f.Modified.Format("2006-01-02 15:04:05 -07:00"); got != "2026-12-05 11:04:06 +00:00" {
					t.Errorf("%s: modified %s, want UTC 2026-12-05 11:04:06 +00:00", f.Name, got)
				}
			}
		})
	}
}
