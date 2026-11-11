package main

import (
	"math"
	"sort"
	"strings"
	"time"
)

const week = 7 * 24 * time.Hour

// Pt is one point on the usage curve.
type Pt struct {
	T   int64   `json:"t"`
	P   float64 `json:"p"`
	Est bool    `json:"est,omitempty"` // reconstructed from local activity, not measured
}

// Forecast is the answer to "will my weekly allowance last until the reset?"
type Forecast struct {
	Status      string  `json:"status"`     // nodata, early, safe, tight, over, exhausted
	Confidence  string  `json:"confidence"` // low, medium, high
	Now         int64   `json:"now"`
	WindowStart int64   `json:"windowStart"`
	WindowEnd   int64   `json:"windowEnd"`
	Pct         float64 `json:"pct"`
	EvenPace    float64 `json:"evenPace"`
	PaceDelta   float64 `json:"paceDelta"` // points ahead (+) or behind (-) an even pace

	FinalLikely float64 `json:"finalLikely"`
	FinalLow    float64 `json:"finalLow"`
	FinalHigh   float64 `json:"finalHigh"`

	RunoutLikely int64 `json:"runoutLikely,omitempty"`
	RunoutEarly  int64 `json:"runoutEarly,omitempty"`
	RunoutLate   int64 `json:"runoutLate,omitempty"`

	PerDayNow    float64 `json:"perDayNow"`    // points per day at the forecast pace
	PerDayBudget float64 `json:"perDayBudget"` // points per day that exactly lasts to the reset
	Last24h      float64 `json:"last24h"`
	HasRecent    bool    `json:"hasRecent"`

	Curve  []Pt `json:"curve"`
	Likely []Pt `json:"likely"`
	Low    []Pt `json:"low"`
	High   []Pt `json:"high"`
	LastWk []Pt `json:"lastWeek,omitempty"` // previous window, time-shifted onto this one

	// K is points per "typical hour"; UnitsCum[i] is typical hours from now to
	// now+i hours. Together they let the What-if slider recompute in the page.
	K        float64   `json:"k"`
	UnitsCum []float64 `json:"unitsCum"`

	ShapeSource string `json:"shapeSource"` // history, recent, flat
	MeasuredN   int    `json:"measuredN"`

	// Gaps are stretches with no readings, because the monitor wasn't running.
	// Usage across a gap is known only at its two ends.
	Gaps      []Gap `json:"gaps"`
	RecentEst bool  `json:"recentEst"` // the last-24-hours figure spans a gap
}

// Gap is one unmeasured stretch of the usage curve.
type Gap struct {
	From  int64   `json:"from"`
	To    int64   `json:"to"`
	PFrom float64 `json:"pFrom"`
	PTo   float64 `json:"pTo"`
}

// gapAfter is how long without a reading counts as unmeasured. Readings are
// kept at least every 30 minutes while the monitor runs, and a run of failed
// checks backs off to an hour at most.
const gapAfter = 2 * 3600

func findGaps(m []Pt) []Gap {
	gaps := []Gap{}
	for i := 1; i < len(m); i++ {
		if m[i].T-m[i-1].T > gapAfter {
			gaps = append(gaps, Gap{From: m[i-1].T, To: m[i].T, PFrom: m[i-1].P, PTo: m[i].P})
		}
	}
	return gaps
}

// limitPick chooses which meter of a reading a forecast is about.
type limitPick func(Reading) *Limit

func pickWeek(r Reading) *Limit { return r.Week }

func pickScoped(name string) limitPick {
	return func(r Reading) *Limit {
		for i := range r.Scoped {
			if r.Scoped[i].Name == name {
				return &r.Scoped[i].Limit
			}
		}
		return nil
	}
}

// modelMatches reports whether a model id belongs to a named limit such as "Fable".
func modelMatches(model, limitName string) bool {
	return strings.Contains(strings.ToLower(model), strings.ToLower(limitName))
}

func eventsForLimit(events []TokenEvent, name string) []TokenEvent {
	var out []TokenEvent
	for _, e := range events {
		if modelMatches(e.Model, name) {
			out = append(out, e)
		}
	}
	return out
}

// activityShape is the typical activity for each hour of the week, averaging 1.
type activityShape struct {
	hours  [168]float64
	source string
}

func hourOfWeek(t time.Time) int { return int(t.Weekday())*24 + t.Hour() }

// buildShape learns when this person usually works from their local transcripts
// so a forecast doesn't assume usage continues while they sleep.
func buildShape(events []TokenEvent, now time.Time) activityShape {
	s := activityShape{source: "flat"}
	for i := range s.hours {
		s.hours[i] = 1
	}
	cutoff := now.Add(-6 * week).Unix()
	var how [168]float64
	var hod [24]float64
	first := now.Unix()
	var total float64
	for _, e := range events {
		if e.T < cutoff || e.T > now.Unix() {
			continue
		}
		w := e.Weight()
		t := time.Unix(e.T, 0).In(now.Location())
		how[hourOfWeek(t)] += w
		hod[t.Hour()] += w
		total += w
		if e.T < first {
			first = e.T
		}
	}
	if total == 0 {
		return s
	}
	span := float64(now.Unix()-first) / 86400
	if span < 2 {
		return s
	}
	howMean, hodMean := total/168, total/24
	blendWeek := 0.6
	s.source = "history"
	if span < 14 {
		blendWeek = 0 // too little to trust individual weekdays
		s.source = "recent"
	}
	var sum float64
	for i := range s.hours {
		v := blendWeek*how[i]/howMean + (1-blendWeek)*hod[i%24]/hodMean
		s.hours[i] = v + 0.05 // never treat an hour as impossible
		sum += s.hours[i]
	}
	for i := range s.hours {
		s.hours[i] *= 168 / sum
	}
	return s
}

// units integrates the shape between two times, in "typical hours".
func (s activityShape) units(a, b time.Time) float64 {
	if !b.After(a) {
		return 0
	}
	var total float64
	t := a
	for t.Before(b) {
		next := t.Truncate(time.Hour).Add(time.Hour)
		if next.After(b) {
			next = b
		}
		total += s.hours[hourOfWeek(t)] * next.Sub(t).Hours()
		t = next
	}
	return total
}

// measuredCurve returns this window's readings as a non-decreasing curve.
// A real drop in usage (an early reset) restarts the curve from that point.
func measuredCurve(samples []Reading, start, end, now time.Time, pick limitPick) []Pt {
	var pts []Pt
	for _, s := range samples {
		l := pick(s)
		if l == nil || s.T < start.Unix() || s.T > now.Unix() {
			continue
		}
		if l.ResetsAt != 0 && abs64(l.ResetsAt-end.Unix()) > 3600 {
			continue // belongs to a different window
		}
		pts = append(pts, Pt{T: s.T, P: l.Pct})
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].T < pts[j].T })
	var out []Pt
	for _, p := range pts {
		if n := len(out); n > 0 && p.P < out[n-1].P {
			if out[n-1].P-p.P >= 5 {
				out = out[:0] // an early reset: forget what came before it
			} else {
				p.P = out[n-1].P // rounding noise
			}
		}
		out = append(out, p)
	}
	return out
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// withBackfill extends a curve back to the start of the window using local
// activity, so the first run has a usable shape instead of a blank chart.
func withBackfill(curve []Pt, events []TokenEvent, start time.Time) []Pt {
	if len(curve) == 0 {
		return curve
	}
	firstT, firstP := curve[0].T, curve[0].P
	if firstT-start.Unix() < 3600 || firstP <= 0 {
		return append([]Pt{{T: start.Unix(), P: 0, Est: firstP > 0}}, curve...)
	}
	var evs []TokenEvent
	var total float64
	for _, e := range events {
		if e.T >= start.Unix() && e.T <= firstT {
			evs = append(evs, e)
			total += e.Weight()
		}
	}
	out := []Pt{{T: start.Unix(), P: 0, Est: true}}
	if total > 0 {
		sort.Slice(evs, func(i, j int) bool { return evs[i].T < evs[j].T })
		var cum float64
		lastBucket := int64(-1)
		for _, e := range evs {
			cum += e.Weight()
			b := e.T / 1800
			p := Pt{T: e.T, P: firstP * cum / total, Est: true}
			if b == lastBucket {
				out[len(out)-1] = p
			} else {
				out = append(out, p)
				lastBucket = b
			}
		}
	}
	return append(out, curve...)
}

func curveAt(c []Pt, t int64) float64 {
	if len(c) == 0 || t <= c[0].T {
		if len(c) == 0 {
			return 0
		}
		return c[0].P
	}
	for i := 1; i < len(c); i++ {
		if c[i].T >= t {
			a, b := c[i-1], c[i]
			if b.T == a.T {
				return b.P
			}
			return a.P + (b.P-a.P)*float64(t-a.T)/float64(b.T-a.T)
		}
	}
	return c[len(c)-1].P
}

func thin(c []Pt, n int) []Pt {
	if len(c) <= n {
		return c
	}
	out := make([]Pt, 0, n)
	step := float64(len(c)-1) / float64(n-1)
	for i := 0; i < n; i++ {
		out = append(out, c[int(math.Round(float64(i)*step))])
	}
	return out
}

// buildForecast is pure so it can be tested without any of the app around it.
func buildForecast(samples []Reading, events []TokenEvent, end, now time.Time) Forecast {
	return buildForecastFor(samples, events, events, end, now, pickWeek)
}

// buildScopedForecast forecasts a per-model limit such as "Fable". Usual hours
// come from all activity; only that model's activity fills in the start of the week.
func buildScopedForecast(samples []Reading, events []TokenEvent, name string, end, now time.Time) Forecast {
	return buildForecastFor(samples, events, eventsForLimit(events, name), end, now, pickScoped(name))
}

func buildForecastFor(samples []Reading, shapeEvents, events []TokenEvent, end, now time.Time, pick limitPick) Forecast {
	start := end.Add(-week)
	f := Forecast{
		Status: "nodata", Confidence: "low", Now: now.Unix(),
		WindowStart: start.Unix(), WindowEnd: end.Unix(),
		EvenPace: 100 * now.Sub(start).Hours() / week.Hours(),
	}
	if now.Before(start) {
		f.EvenPace = 0
	}
	shape := buildShape(shapeEvents, now)
	f.ShapeSource = shape.source
	f.UnitsCum = cumulativeUnits(shape, now, end)
	f.Gaps = []Gap{}

	measured := measuredCurve(samples, start, end, now, pick)
	f.MeasuredN = len(measured)
	if len(measured) == 0 {
		f.LastWk = lastWeekCurve(samples, events, start, 0, pick)
		return f
	}
	f.Gaps = findGaps(measured)
	f.Curve = thin(withBackfill(measured, events, start), 400)
	f.Pct = measured[len(measured)-1].P
	f.PaceDelta = f.Pct - f.EvenPace
	remainingHours := end.Sub(now).Hours()
	if days := remainingHours / 24; days > 0 {
		f.PerDayBudget = math.Max(0, 100-f.Pct) / days
	}
	f.LastWk = lastWeekCurve(samples, events, start, f.Pct/math.Max(windowWeight(events, start, now), 1), pick)

	if f.Pct >= 100 {
		f.Status = "exhausted"
		f.Confidence = "high"
		f.FinalLikely, f.FinalLow, f.FinalHigh = 100, 100, 100
		return f
	}

	elapsedH := now.Sub(start).Hours()
	unitsDone := shape.units(start, now)
	if elapsedH < 3 || unitsDone <= 0 {
		f.Status = "early"
		f.FinalLikely, f.FinalLow, f.FinalHigh = f.Pct, f.Pct, 100
		return f
	}
	kWeek := f.Pct / unitsDone
	kLow, kHigh, k := kWeek, kWeek, kWeek
	if elapsedH >= 30 {
		dayAgo := now.Add(-24 * time.Hour)
		f.Last24h = math.Max(0, f.Pct-curveAt(f.Curve, dayAgo.Unix()))
		f.HasRecent = true
		// If 24 hours ago falls inside a gap, when that usage happened is
		// unknown. Measure the recent pace from the last real reading before it.
		from, used := dayAgo, f.Last24h
		for _, g := range f.Gaps {
			if g.From < dayAgo.Unix() && dayAgo.Unix() < g.To {
				from, used = time.Unix(g.From, 0), math.Max(0, f.Pct-g.PFrom)
				f.RecentEst = true
			}
		}
		if u := shape.units(from, now); u > 0.5 {
			kRecent := used / u
			k = 0.5*kWeek + 0.5*kRecent
			kLow = math.Min(kWeek, kRecent)
			kHigh = math.Max(kWeek, kRecent)
		}
	}
	margin := 0.15
	if elapsedH < 24 {
		margin = 0.35
	}
	kLow *= 1 - margin
	kHigh *= 1 + margin
	f.K = k

	remUnits := f.UnitsCum[len(f.UnitsCum)-1]
	f.FinalLikely = f.Pct + k*remUnits
	f.FinalLow = f.Pct + kLow*remUnits
	f.FinalHigh = f.Pct + kHigh*remUnits
	if d := remainingHours / 24; d > 0 {
		f.PerDayNow = (f.FinalLikely - f.Pct) / d
	}
	f.RunoutLikely = runoutTime(shape, f.Pct, k, now, end)
	f.RunoutEarly = runoutTime(shape, f.Pct, kHigh, now, end)
	f.RunoutLate = runoutTime(shape, f.Pct, kLow, now, end)
	f.Likely = projection(shape, f.Pct, k, now, end)
	f.Low = projection(shape, f.Pct, kLow, now, end)
	f.High = projection(shape, f.Pct, kHigh, now, end)

	switch {
	case f.RunoutLikely != 0:
		f.Status = "over"
	case f.FinalHigh >= 100 || f.FinalLikely >= 90:
		f.Status = "tight"
	default:
		f.Status = "safe"
	}
	switch {
	case elapsedH >= 48 && len(measured) >= 12 && shape.source == "history":
		f.Confidence = "high"
	case elapsedH >= 24 && shape.source != "flat":
		f.Confidence = "medium"
	case elapsedH >= 48:
		f.Confidence = "medium"
	}
	return f
}

func cumulativeUnits(s activityShape, now, end time.Time) []float64 {
	out := []float64{0}
	t := now
	var total float64
	for t.Before(end) {
		next := t.Add(time.Hour)
		if next.After(end) {
			next = end
		}
		total += s.units(t, next)
		out = append(out, total)
		t = next
	}
	return out
}

// runoutTime walks forward until usage crosses 100%, or returns 0 if it doesn't.
func runoutTime(s activityShape, pct, k float64, now, end time.Time) int64 {
	if k <= 0 {
		return 0
	}
	t := now
	p := pct
	for t.Before(end) {
		next := t.Add(10 * time.Minute)
		if next.After(end) {
			next = end
		}
		gain := k * s.units(t, next)
		if p+gain >= 100 {
			frac := 0.0
			if gain > 0 {
				frac = (100 - p) / gain
			}
			return t.Add(time.Duration(frac * float64(next.Sub(t)))).Unix()
		}
		p += gain
		t = next
	}
	return 0
}

func projection(s activityShape, pct, k float64, now, end time.Time) []Pt {
	out := []Pt{{T: now.Unix(), P: pct}}
	t := now
	p := pct
	for t.Before(end) {
		next := t.Add(time.Hour)
		if next.After(end) {
			next = end
		}
		p += k * s.units(t, next)
		out = append(out, Pt{T: next.Unix(), P: math.Min(p, 100)})
		t = next
	}
	return out
}

func windowWeight(events []TokenEvent, a, b time.Time) float64 {
	var w float64
	for _, e := range events {
		if e.T >= a.Unix() && e.T <= b.Unix() {
			w += e.Weight()
		}
	}
	return w
}

// lastWeekCurve returns the previous window shifted onto this one, for comparison.
// Measured readings are used if they exist; otherwise it is estimated from local
// activity at this week's rate (pctPerWeight).
func lastWeekCurve(samples []Reading, events []TokenEvent, thisStart time.Time, pctPerWeight float64, pick limitPick) []Pt {
	prevStart := thisStart.Add(-week)
	prevEnd := thisStart
	shift := int64(week.Seconds())
	if m := measuredCurve(samples, prevStart, prevEnd, prevEnd, pick); len(m) >= 3 {
		out := make([]Pt, 0, len(m))
		for _, p := range m {
			out = append(out, Pt{T: p.T + shift, P: p.P})
		}
		return thin(out, 200)
	}
	if pctPerWeight <= 0 {
		return nil
	}
	var evs []TokenEvent
	for _, e := range events {
		if e.T >= prevStart.Unix() && e.T < prevEnd.Unix() {
			evs = append(evs, e)
		}
	}
	if len(evs) == 0 {
		return nil
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].T < evs[j].T })
	var cum float64
	out := []Pt{{T: thisStart.Unix(), P: 0, Est: true}}
	for _, e := range evs {
		cum += e.Weight()
		out = append(out, Pt{T: e.T + shift, P: math.Min(100, cum*pctPerWeight), Est: true})
	}
	return thin(out, 200)
}
