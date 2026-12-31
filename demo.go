package main

import (
	"math"
	"math/rand"
	"time"
)

// seedDemo fills the app with invented history so the interface can be previewed
// or tested without touching a real account. It runs only with --demo.
func seedDemo(a *App, scenario string) {
	now := time.Now()
	a.fixedNow = now
	// A made-up sign-in: comfortable by default, close to its end or already over
	// in the two sign-in scenarios.
	left := map[string]time.Duration{"signin": 8 * 24 * time.Hour}[scenario]
	if left == 0 {
		left = 24 * 24 * time.Hour
	}
	a.signIn = authStatus{LoggedIn: scenario != "signedout", Method: "claude.ai", HasDate: true, ExpiresAt: now.Add(left).Unix()}
	a.signInAt = now.Unix()
	if scenario == "signedout" {
		a.signedOut, a.outSeen = true, 2
		a.checkErr = "Claude Code is signed out, so usage can't be checked. Sign in with your Claude account to continue."
	}
	end := nextScheduledReset(a.cfg, now)
	start := end.Add(-week)
	target := map[string]float64{"safe": 34, "tight": 57, "over": 78, "out": 100, "new": 0, "signin": 34, "signedout": 34}[scenario]
	if scenario == "" || target == 0 && scenario != "new" {
		target = 78
	}
	rng := rand.New(rand.NewSource(7))
	models := []string{"claude-fable-5-2", "claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"}
	projects := []string{`C:\Users\demo\source\harbor-api`, `C:\Users\demo\source\harbor-api`, `C:\Users\demo\source\site-rebuild`, `C:\Users\demo\Documents\thesis-notes`, `C:\Users\demo\source\tally`}
	var events []TokenEvent
	for t := now.Add(-5 * week); t.Before(now); t = t.Add(time.Duration(4+rng.Intn(18)) * time.Minute) {
		h := t.Hour()
		wd := t.Weekday()
		p := 0.0
		switch {
		case h >= 9 && h < 12:
			p = 0.85
		case h >= 13 && h < 18:
			p = 0.7
		case h >= 20 && h < 23:
			p = 0.35
		}
		if wd == time.Sunday {
			p *= 0.25
		}
		if wd == time.Saturday {
			p *= 0.4
		}
		if rng.Float64() > p {
			continue
		}
		pi := rng.Intn(len(projects))
		e := TokenEvent{T: t.Unix(), Model: models[rng.Intn(len(models))], Project: projects[pi],
			Session: "session-" + projects[pi][len(projects[pi])-4:] + t.Format("0102"),
			In:      int64(200 + rng.Intn(2000)), Out: int64(300 + rng.Intn(3500)), CW: int64(rng.Intn(9000)), CR: int64(20000 + rng.Intn(90000))}
		events = append(events, e)
	}
	a.index.events = events
	a.index.cwds = map[string]int64{}

	if scenario == "new" {
		return
	}
	var total float64
	for _, e := range events {
		if e.T >= start.Unix() {
			total += e.Weight()
		}
	}
	// Readings for the previous two weeks and this one.
	for w := 2; w >= 0; w-- {
		wStart := start.Add(-time.Duration(w) * week)
		wEnd := wStart.Add(week)
		top := now
		peak := target
		if w > 0 {
			top = wEnd
			peak = []float64{0, 82, 100}[w]
		}
		// The Fable limit fills at its own rate, from Fable activity only.
		fablePeak := map[string]float64{"safe": 30, "tight": 50, "over": 92, "out": 85, "signin": 30, "signedout": 30}[scenario]
		if w > 0 {
			fablePeak = peak * 0.8
		}
		var wTotal, wFable float64
		for _, e := range events {
			if e.T >= wStart.Unix() && e.T < top.Unix() {
				wTotal += e.Weight()
				if modelMatches(e.Model, "Fable") {
					wFable += e.Weight()
				}
			}
		}
		if wTotal == 0 {
			continue
		}
		evIdx := 0
		var cum, cumFable float64
		for t := wStart.Add(15 * time.Minute); t.Before(top) || t.Equal(top); t = t.Add(30 * time.Minute) {
			for evIdx < len(events) && events[evIdx].T <= t.Unix() {
				if events[evIdx].T >= wStart.Unix() {
					cum += events[evIdx].Weight()
					if modelMatches(events[evIdx].Model, "Fable") {
						cumFable += events[evIdx].Weight()
					}
				}
				evIdx++
			}
			// The monitor "wasn't running" for part of this week's second day.
			if off := t.Sub(wStart); w == 0 && off > 33*time.Hour && off < 47*time.Hour {
				continue
			}
			pct := math.Min(100, math.Floor(peak*cum/wTotal))
			fable := math.Min(100, math.Floor(fablePeak*cumFable/math.Max(wFable, 1)))
			a.samples.samples = append(a.samples.samples, Reading{
				T:      t.Unix(),
				Week:   &Limit{Pct: pct, ResetsAt: wEnd.Unix()},
				Scoped: []NamedLimit{{Name: "Fable", Limit: Limit{Pct: fable, ResetsAt: wEnd.Unix()}}},
				Plan:   "max", Source: "demo",
			})
		}
	}
	last := &a.samples.samples[len(a.samples.samples)-1]
	last.T = now.Unix()
	last.Week.Pct = target
	last.Session = &Limit{Pct: 46, ResetsAt: now.Add(2*time.Hour + 18*time.Minute).Unix()}
	used, lim := 0.0, 5000.0
	last.Extra = &ExtraUsage{Enabled: true, Used: &used, Limit: &lim, Currency: "USD"}
}
