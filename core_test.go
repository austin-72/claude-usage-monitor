package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func chicago(t *testing.T) *time.Location {
	t.Helper()
	l, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestScheduledResetIsSaturday4PM(t *testing.T) {
	loc := chicago(t)
	c := defaultConfig()
	cases := []struct{ now, want time.Time }{
		{time.Date(2026, 11, 4, 9, 59, 0, 0, loc), time.Date(2026, 11, 7, 16, 0, 0, 0, loc)},  // Wednesday
		{time.Date(2026, 11, 7, 15, 59, 0, 0, loc), time.Date(2026, 11, 7, 16, 0, 0, 0, loc)}, // minutes before
		{time.Date(2026, 11, 7, 16, 0, 0, 0, loc), time.Date(2026, 11, 14, 16, 0, 0, 0, loc)}, // exactly at reset
		{time.Date(2026, 11, 8, 8, 0, 0, 0, loc), time.Date(2026, 11, 14, 16, 0, 0, 0, loc)},  // Sunday
	}
	for _, tc := range cases {
		if got := nextScheduledReset(c, tc.now); !got.Equal(tc.want) {
			t.Errorf("now %v: got %v want %v", tc.now, got, tc.want)
		}
	}
}

func TestClaudesReportedResetWinsOverSchedule(t *testing.T) {
	loc := chicago(t)
	now := time.Date(2026, 11, 4, 10, 0, 0, 0, loc)
	reported := time.Date(2026, 11, 7, 15, 0, 0, 0, loc)
	end, src := windowEndFor(defaultConfig(), &Reading{Week: &Limit{Pct: 10, ResetsAt: reported.Unix()}}, now)
	if src != "claude" || !end.Equal(reported) {
		t.Fatalf("got %v from %s", end, src)
	}
	// Once the reported time has passed, fall back to the schedule.
	end, src = windowEndFor(defaultConfig(), &Reading{Week: &Limit{ResetsAt: now.Add(-time.Hour).Unix()}}, now)
	if src != "schedule" || !end.Equal(time.Date(2026, 11, 7, 16, 0, 0, 0, loc)) {
		t.Fatalf("got %v from %s", end, src)
	}
}

// readings builds a straight line of usage from the window start to now.
func readings(start, now, end time.Time, finalPct float64) []Reading {
	var out []Reading
	total := now.Sub(start).Seconds()
	for t := start.Add(30 * time.Minute); !t.After(now); t = t.Add(30 * time.Minute) {
		out = append(out, Reading{T: t.Unix(), Week: &Limit{Pct: finalPct * t.Sub(start).Seconds() / total, ResetsAt: end.Unix()}})
	}
	return out
}

func TestForecastFlatPaceMatchesHandCalculation(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 7, 16, 0, 0, 0, loc)
	start := end.Add(-week)
	now := start.Add(84 * time.Hour) // exactly half the week
	f := buildForecast(readings(start, now, end, 40), nil, end, now)
	if f.ShapeSource != "flat" {
		t.Fatalf("shape = %s", f.ShapeSource)
	}
	if math.Abs(f.EvenPace-50) > 0.01 {
		t.Errorf("even pace = %.2f, want 50", f.EvenPace)
	}
	if math.Abs(f.PaceDelta-(-10)) > 0.01 {
		t.Errorf("pace delta = %.2f, want -10", f.PaceDelta)
	}
	// 40% in half a week at a constant rate finishes at 80%.
	if math.Abs(f.FinalLikely-80) > 0.5 {
		t.Errorf("final = %.2f, want 80", f.FinalLikely)
	}
	if f.Status != "safe" || f.RunoutLikely != 0 {
		t.Errorf("status %s runout %d", f.Status, f.RunoutLikely)
	}
	// 60 points over 3.5 days.
	if math.Abs(f.PerDayBudget-60/3.5) > 0.01 {
		t.Errorf("budget = %.2f", f.PerDayBudget)
	}
}

func TestForecastRunoutMatchesHandCalculation(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 7, 16, 0, 0, 0, loc)
	start := end.Add(-week)
	now := start.Add(84 * time.Hour)
	f := buildForecast(readings(start, now, end, 80), nil, end, now)
	if f.Status != "over" {
		t.Fatalf("status = %s", f.Status)
	}
	// 80% in 84 hours is 0.952 %/h, so 100% at hour 105: 63 hours before the reset.
	want := start.Add(105 * time.Hour).Unix()
	if abs64(f.RunoutLikely-want) > 700 {
		t.Errorf("runout off by %d seconds", f.RunoutLikely-want)
	}
	if f.RunoutEarly >= f.RunoutLikely || f.RunoutLikely >= f.RunoutLate {
		t.Errorf("range out of order: %d %d %d", f.RunoutEarly, f.RunoutLikely, f.RunoutLate)
	}
	if f.Likely[len(f.Likely)-1].P != 100 {
		t.Errorf("projection should stop at the limit")
	}
}

func TestForecastRecentSurgeRaisesEstimate(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 7, 16, 0, 0, 0, loc)
	start := end.Add(-week)
	now := start.Add(96 * time.Hour)
	// 10% over the first three days, then 30% in the last 24 hours.
	var s []Reading
	for h := 1; h <= 96; h++ {
		p := 10 * float64(h) / 72
		if h > 72 {
			p = 10 + 30*float64(h-72)/24
		}
		s = append(s, Reading{T: start.Add(time.Duration(h) * time.Hour).Unix(), Week: &Limit{Pct: p, ResetsAt: end.Unix()}})
	}
	f := buildForecast(s, nil, end, now)
	average := 40.0 + 40.0/96*72 // pace of the whole week so far
	if f.FinalLikely <= average {
		t.Errorf("final %.1f should exceed the week-average projection %.1f", f.FinalLikely, average)
	}
	if !f.HasRecent || math.Abs(f.Last24h-30) > 0.5 {
		t.Errorf("last 24h = %.1f", f.Last24h)
	}
}

func TestForecastRespectsSleepingHours(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 7, 16, 0, 0, 0, loc)
	start := end.Add(-week)
	// This person only ever works 09:00-17:00.
	var events []TokenEvent
	for d := -42; d < 7; d++ {
		for h := 9; h < 17; h++ {
			ts := time.Date(2026, 11, 1, h, 30, 0, 0, loc).AddDate(0, 0, d)
			events = append(events, TokenEvent{T: ts.Unix(), Model: "claude-sonnet-5-5", Out: 1000})
		}
	}
	// It is 23:00 and they are at 96%: a naive line would run out overnight.
	now := time.Date(2026, 11, 4, 23, 0, 0, 0, loc)
	var s []Reading
	for t2 := start.Add(time.Hour); !t2.After(now); t2 = t2.Add(time.Hour) {
		s = append(s, Reading{T: t2.Unix(), Week: &Limit{Pct: 96 * t2.Sub(start).Seconds() / now.Sub(start).Seconds(), ResetsAt: end.Unix()}})
	}
	f := buildForecast(s, events, end, now)
	if f.RunoutLikely == 0 {
		t.Fatal("expected a runout")
	}
	h := time.Unix(f.RunoutLikely, 0).In(loc).Hour()
	if h < 9 || h >= 17 {
		t.Errorf("runout at hour %d, should fall in working hours", h)
	}
}

func TestForecastStates(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 7, 16, 0, 0, 0, loc)
	start := end.Add(-week)
	if f := buildForecast(nil, nil, end, start.Add(time.Hour)); f.Status != "nodata" {
		t.Errorf("no readings: %s", f.Status)
	}
	early := []Reading{{T: start.Add(30 * time.Minute).Unix(), Week: &Limit{Pct: 2, ResetsAt: end.Unix()}}}
	if f := buildForecast(early, nil, end, start.Add(time.Hour)); f.Status != "early" {
		t.Errorf("first hour: %s", f.Status)
	}
	now := start.Add(100 * time.Hour)
	full := []Reading{{T: now.Unix(), Week: &Limit{Pct: 100, ResetsAt: end.Unix()}}}
	if f := buildForecast(full, nil, end, now); f.Status != "exhausted" {
		t.Errorf("at 100%%: %s", f.Status)
	}
}

func TestEarlyResetRestartsCurve(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 7, 16, 0, 0, 0, loc)
	start := end.Add(-week)
	now := start.Add(80 * time.Hour)
	s := []Reading{
		{T: start.Add(10 * time.Hour).Unix(), Week: &Limit{Pct: 30, ResetsAt: end.Unix()}},
		{T: start.Add(20 * time.Hour).Unix(), Week: &Limit{Pct: 40, ResetsAt: end.Unix()}},
		{T: start.Add(70 * time.Hour).Unix(), Week: &Limit{Pct: 3, ResetsAt: end.Unix()}},
		{T: now.Unix(), Week: &Limit{Pct: 5, ResetsAt: end.Unix()}},
	}
	f := buildForecast(s, nil, end, now)
	if f.Pct != 5 || f.MeasuredN != 2 {
		t.Errorf("pct %.0f, measured %d", f.Pct, f.MeasuredN)
	}
}

func TestParseGetUsage(t *testing.T) {
	raw := `{"session":{"total_cost_usd":0,"model_usage":{}},"subscription_type":"max","rate_limits_available":true,
	"rate_limits":{"five_hour":{"utilization":46,"resets_at":"2026-11-04T18:00:00+00:00"},
	"seven_day":{"utilization":78.5,"resets_at":"2026-11-07T22:00:00Z"},
	"seven_day_sonnet":{"utilization":31,"resets_at":"2026-11-07T22:00:00Z"},"seven_day_opus":null,
	"model_scoped":[{"display_name":"Fable","utilization":12,"resets_at":"2026-11-07T22:00:00Z"}],
	"extra_usage":{"is_enabled":true,"monthly_limit":5000,"used_credits":120,"utilization":2.4,"currency":"USD"}},"behaviors":null}`
	v, err := parseGetUsage([]byte(raw), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if v.Plan != "max" || v.Week.Pct != 78.5 || v.Session.Pct != 46 || len(v.Scoped) != 2 || v.Scoped[1].Name != "Fable" {
		t.Errorf("%+v", v)
	}
	if v.Week.ResetsAt != time.Date(2026, 11, 7, 22, 0, 0, 0, time.UTC).Unix() {
		t.Errorf("reset %d", v.Week.ResetsAt)
	}
	if *v.Extra.Used != 120 || v.Extra.Currency != "USD" {
		t.Errorf("extra %+v", v.Extra)
	}
}

func TestParseGetUsageRefusesAnythingThatSpent(t *testing.T) {
	for _, raw := range []string{
		`{"session":{"total_cost_usd":0.01,"model_usage":{}},"rate_limits_available":true,"rate_limits":{}}`,
		`{"session":{"total_cost_usd":0,"model_usage":{"claude-opus-5-5":{"inputTokens":1}}},"rate_limits_available":true,"rate_limits":{}}`,
	} {
		if _, err := parseGetUsage([]byte(raw), time.Now()); !errors.Is(err, errPollGuard) {
			t.Errorf("%s: err = %v", raw, err)
		}
	}
	if _, err := parseGetUsage([]byte(`{"session":{},"rate_limits_available":false,"rate_limits":null}`), time.Now()); !errors.Is(err, errNoPlanData) {
		t.Errorf("api key login: err = %v", err)
	}
}

func TestParseUsageTextFallback(t *testing.T) {
	loc := chicago(t)
	now := time.Date(2026, 11, 4, 10, 0, 0, 0, loc)
	text := "You are currently using your subscription to power your Claude Code usage\n\n" +
		"Current session: 12% used · resets 3pm (America/Chicago)\n" +
		"Current week (all models): 43% used · resets Nov 7, 4pm (America/Chicago)\n" +
		"Current week (Sonnet only): 20% used · resets Nov 7, 4:30pm (America/Chicago)\n\n" +
		"What's contributing to your usage?\nLast 24h\n"
	v := parseUsageText(text, now)
	if v == nil || v.Week == nil || v.Session == nil {
		t.Fatalf("%+v", v)
	}
	if v.Week.Pct != 43 || v.Week.ResetsAt != time.Date(2026, 11, 7, 16, 0, 0, 0, loc).Unix() {
		t.Errorf("week %+v", v.Week)
	}
	if v.Session.Pct != 12 || v.Session.ResetsAt != time.Date(2026, 11, 4, 15, 0, 0, 0, loc).Unix() {
		t.Errorf("session %+v", v.Session)
	}
	if len(v.Scoped) != 1 || v.Scoped[0].Name != "Sonnet" || v.Scoped[0].ResetsAt != time.Date(2026, 11, 7, 16, 30, 0, 0, loc).Unix() {
		t.Errorf("scoped %+v", v.Scoped)
	}
	if parseUsageText("Total cost: $0.00", now) != nil {
		t.Error("text without meters should give no reading")
	}
}

func TestParseUsageResultGuard(t *testing.T) {
	good := `{"num_turns":0,"total_cost_usd":0,"local_command":"usage","result":"Current week (all models): 5% used"}`
	if v, err := parseUsageResult([]byte(good), time.Now()); err != nil || v.Week.Pct != 5 {
		t.Errorf("%v %v", v, err)
	}
	for _, bad := range []string{
		`{"num_turns":1,"total_cost_usd":0,"local_command":"usage","result":"x"}`,
		`{"num_turns":0,"total_cost_usd":0.2,"local_command":"usage","result":"x"}`,
		`{"num_turns":0,"total_cost_usd":0,"result":"x"}`,
	} {
		if _, err := parseUsageResult([]byte(bad), time.Now()); !errors.Is(err, errPollGuard) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTranscriptIndexDedupesAndTails(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	ts := now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	line := func(id string, out int) string {
		return `{"type":"assistant","timestamp":"` + ts + `","sessionId":"s1","cwd":"C:\\work\\proj","requestId":"r` + id +
			`","message":{"id":"` + id + `","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":` + itoa(out) + `,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"secret usage assistant"}]}}` + "\n"
	}
	p := filepath.Join(root, "proj", "s1.jsonl")
	writeFile(t, p, line("a", 5)+line("a", 50)+`{"type":"user","message":{"content":"hello"}}`+"\n"+line("b", 7)+`{"type":"assistant","partial`)
	x := newTranscriptIndex(root)
	x.Scan(now)
	ev := x.Events()
	if len(ev) != 2 {
		t.Fatalf("events = %d, want 2", len(ev))
	}
	if ev[0].Out != 50 || ev[1].Out != 7 || prettyModel(ev[0].Model) != "Opus 5.5" {
		t.Errorf("%+v", ev)
	}
	// Finishing the partial line and adding another is picked up, once.
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("}\n" + line("c", 9))
	f.Close()
	future := now.Add(time.Minute)
	os.Chtimes(p, future, future)
	x.Scan(now)
	if ev = x.Events(); len(ev) != 3 || ev[2].Out != 9 {
		t.Errorf("after tail: %+v", ev)
	}
	x.Scan(now)
	if len(x.Events()) != 3 {
		t.Error("rescan must not duplicate")
	}
}

func itoa(n int) string {
	var b bytes.Buffer
	if n == 0 {
		return "0"
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	b.Write(d)
	return b.String()
}

func TestSampleStoreThinsUnchangedReadings(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	s := openSampleStore(p)
	w := &Limit{Pct: 10, ResetsAt: 99}
	base := int64(1000000)
	s.Add(Reading{T: base, Week: w})
	s.Add(Reading{T: base + 300, Week: &Limit{Pct: 10, ResetsAt: 99}})  // unchanged: skipped
	s.Add(Reading{T: base + 2000, Week: &Limit{Pct: 10, ResetsAt: 99}}) // 30+ minutes on: kept
	s.Add(Reading{T: base + 2100, Week: &Limit{Pct: 11, ResetsAt: 99}}) // changed: kept
	if n := len(s.All()); n != 3 {
		t.Errorf("kept %d", n)
	}
	if n := len(openSampleStore(p).All()); n != 3 {
		t.Errorf("reloaded %d", n)
	}
}

func TestFakeClaudePollProtocol(t *testing.T) {
	if _, err := os.Stat("testing/fake_claude.py"); err != nil {
		t.Skip("no fake claude")
	}
	t.Setenv("CUM_DATA_DIR", t.TempDir())
	abs, _ := filepath.Abs("testing/fake_claude.py")
	t.Setenv("FAKE_CLAUDE_MODE", "ok")
	v, err := pollOnce(context.Background(), abs, time.Now())
	if err != nil || v.Week == nil || v.Week.Pct != 62 || v.Source != "get_usage" {
		t.Fatalf("ok: %+v %v", v, err)
	}
	// If Claude Code ever starts a model turn during a check, the check must stop.
	t.Setenv("FAKE_CLAUDE_MODE", "model")
	if _, err = pollOnce(context.Background(), abs, time.Now()); !errors.Is(err, errPollGuard) {
		t.Fatalf("model: %v", err)
	}
	// Older Claude Code without get_usage falls back to /usage.
	t.Setenv("FAKE_CLAUDE_MODE", "old")
	v, err = pollOnce(context.Background(), abs, time.Now())
	if err != nil || v.Week.Pct != 41 || v.Source != "usage_text" {
		t.Fatalf("old: %+v %v", v, err)
	}
}

func TestTrayIconRendersLegibly(t *testing.T) {
	dir := os.Getenv("ICON_OUT")
	for _, c := range []struct {
		pct    int
		status string
	}{{78, "over"}, {7, "safe"}, {100, "exhausted"}, {-1, "nodata"}, {42, "tight"}} {
		px := renderTrayIcon(c.pct, c.status)
		if len(px) != 32*32*4 {
			t.Fatalf("size %d", len(px))
		}
		if dir != "" {
			img := image.NewRGBA(image.Rect(0, 0, 32, 32))
			for i := 0; i < 32*32; i++ {
				img.Set(i%32, i/32, color.RGBA{px[i*4], px[i*4+1], px[i*4+2], px[i*4+3]})
			}
			var b bytes.Buffer
			png.Encode(&b, img)
			os.WriteFile(filepath.Join(dir, "tray-"+strings.ReplaceAll(c.status, " ", "")+".png"), b.Bytes(), 0o644)
		}
	}
}

func TestResetTimeJitterIsRemoved(t *testing.T) {
	a, _ := parseGetUsage([]byte(`{"session":{"total_cost_usd":0,"model_usage":{}},"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":29,"resets_at":"2026-11-14T20:59:59.640Z"}}}`), time.Now())
	b, _ := parseGetUsage([]byte(`{"session":{"total_cost_usd":0,"model_usage":{}},"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":29,"resets_at":"2026-11-14T21:00:00.120Z"}}}`), time.Now())
	if a == nil || b == nil || a.Week.ResetsAt != b.Week.ResetsAt || a.Week.ResetsAt != 1794690000 {
		t.Fatalf("%+v %+v", a, b)
	}
}

func TestGapsAreFoundAndRecentPaceAvoidsGuessing(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 14, 15, 0, 0, 0, loc)
	start := end.Add(-week)
	now := start.Add(78 * time.Hour)
	var s []Reading
	add := func(h float64, p float64) {
		s = append(s, Reading{T: start.Add(time.Duration(h * float64(time.Hour))).Unix(), Week: &Limit{Pct: p, ResetsAt: end.Unix()}})
	}
	for h := 0.5; h <= 44; h += 0.5 { // steady to 31%, then the monitor is off
		add(h, 31*h/44)
	}
	add(77, 88) // back on 33 hours later
	add(78, 88)
	f := buildForecast(s, nil, end, now)
	if len(f.Gaps) != 1 || f.Gaps[0].PFrom != 31 || f.Gaps[0].PTo != 88 {
		t.Fatalf("gaps %+v", f.Gaps)
	}
	if f.Gaps[0].To-f.Gaps[0].From != 33*3600 {
		t.Errorf("gap length %d", f.Gaps[0].To-f.Gaps[0].From)
	}
	if !f.RecentEst {
		t.Error("24 hours ago is inside the gap, so the recent figure is an estimate")
	}
	// Recent pace is measured from the last real reading: 57 points in 34 hours.
	// Week pace is 88 in 78 hours. The forecast pace is their average.
	want := 0.5*88.0/78 + 0.5*57.0/34
	if math.Abs(f.K-want) > 0.001 {
		t.Errorf("k = %.4f, want %.4f", f.K, want)
	}
}

func TestScopedForecastAndHeadline(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2026, 11, 14, 15, 0, 0, 0, loc)
	start := end.Add(-week)
	now := start.Add(84 * time.Hour)
	mk := func(weekPct, fablePct float64) []Reading {
		var s []Reading
		for h := 1; h <= 84; h++ {
			fr := float64(h) / 84
			s = append(s, Reading{T: start.Add(time.Duration(h) * time.Hour).Unix(),
				Week:   &Limit{Pct: weekPct * fr, ResetsAt: end.Unix()},
				Scoped: []NamedLimit{{Name: "Fable", Limit: Limit{Pct: fablePct * fr, ResetsAt: end.Unix()}}}})
		}
		return s
	}
	check := func(weekPct, fablePct float64, wantHead string) {
		s := mk(weekPct, fablePct)
		week := buildForecast(s, nil, end, now)
		sc, sec, head := scopedForecasts(s, nil, &s[len(s)-1], week, end, now)
		if len(sc) != 1 || sec != "Fable" || head != wantHead {
			t.Errorf("week %.0f fable %.0f: scoped %d secondary %q headline %q, want %q", weekPct, fablePct, len(sc), sec, head, wantHead)
		}
	}
	check(40, 30, "")      // both last
	check(40, 80, "Fable") // only Fable runs out
	check(80, 60, "")      // Fable also runs out (120%), but overall goes first
	check(60, 90, "Fable") // both run out, Fable first
	check(100, 100, "")    // overall used up outranks everything

	s := mk(40, 80)
	g := buildScopedForecast(s, nil, "Fable", end, now)
	// 80% in half a week: runs out at hour 105, as for the overall limit.
	if g.Status != "over" || abs64(g.RunoutLikely-start.Add(105*time.Hour).Unix()) > 700 {
		t.Errorf("fable %s runout %d", g.Status, g.RunoutLikely)
	}
	if n := buildScopedForecast(s, nil, "Opus", end, now); n.Status != "nodata" {
		t.Errorf("unknown limit: %s", n.Status)
	}
}

func TestOldSettingsMoveToOneMinuteChecks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CUM_DATA_DIR", dir)
	writeFile(t, filepath.Join(dir, "config.json"), `{"resetWeekday":6,"resetHour":16,"pollActiveMin":5,"pollIdleMin":15,"theme":"light","alerts":[50]}`)
	a, err := newApp("")
	if err != nil {
		t.Fatal(err)
	}
	c := a.config()
	if c.PollActiveMin != 1 || c.PollIdleMin != 1 || c.ConfigVersion != configVersion {
		t.Errorf("not migrated: %+v", c)
	}
	if c.Theme != "light" || len(c.Alerts) != 1 || !c.ChatEnabled || !c.MinimizeToTray {
		t.Errorf("other settings changed: %+v", c)
	}
	// A later choice of a slower pace must survive the next start.
	c.PollIdleMin = 10
	if err := a.setConfig(c); err != nil {
		t.Fatal(err)
	}
	b, _ := newApp("")
	if got := b.config(); got.PollIdleMin != 10 || got.PollActiveMin != 1 {
		t.Errorf("saved choice lost: %+v", got)
	}
}

func TestParseAuthStatus(t *testing.T) {
	exit1 := errors.New("exit status 1")
	cases := []struct {
		out     string
		runErr  error
		want    bool
		wantErr bool
	}{
		{`{"loggedIn":true,"authMethod":"claude.ai"}`, nil, true, false},
		{`{"loggedIn":false}`, exit1, false, false}, // signed out may exit non-zero
		{`{"authMethod":"none"}`, nil, false, true}, // no answer is not "signed out"
		{``, exit1, false, true},
	}
	for _, c := range cases {
		got, err := parseAuthStatus([]byte(c.out), c.runErr)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%q: got %v, %v", c.out, got, err)
		}
	}
}
