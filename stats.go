package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type DayStat struct {
	Date     string  `json:"date"`
	Label    string  `json:"label"`
	T        int64   `json:"t"`
	End      int64   `json:"end"`
	Tokens   int64   `json:"tokens"`
	Requests int     `json:"requests"`
	Pct      float64 `json:"pct"` // points used that day
	PctEst   bool    `json:"pctEst"`
	Future   bool    `json:"future"`
	// The per-model limit shown beside the overall one (for example Fable).
	ScopedPct    float64 `json:"scopedPct"`    // points of that limit used that day
	ScopedTokens int64   `json:"scopedTokens"` // that model's tokens in Claude Code here
	Gap          bool    `json:"gap"`          // part of the day wasn't measured
	Today        bool    `json:"today"`
}

type ShareRow struct {
	Name     string  `json:"name"`
	Detail   string  `json:"detail,omitempty"`
	Tokens   int64   `json:"tokens"`
	Requests int     `json:"requests"`
	Share    float64 `json:"share"`  // share of estimated effort, 0-100
	EstPct   float64 `json:"estPct"` // estimated points of the weekly limit
}

type PastWindow struct {
	End      int64   `json:"end"`
	Peak     float64 `json:"peak"`
	Measured bool    `json:"measured"`
	RanOutAt int64   `json:"ranOutAt,omitempty"`
	Tokens   int64   `json:"tokens"`
	Requests int     `json:"requests"`
}

type Stats struct {
	ScopedName   string       `json:"scopedName,omitempty"`
	Days         []DayStat    `json:"days"`
	Heat         [7][24]int64 `json:"heat"` // tokens by weekday and hour, last 4 weeks
	HeatMax      int64        `json:"heatMax"`
	Models       []ShareRow   `json:"models"`
	Projects     []ShareRow   `json:"projects"`
	Sessions     []ShareRow   `json:"sessions"`
	Past         []PastWindow `json:"past"`
	WeekTok      int64        `json:"weekTokens"`
	WeekReqs     int          `json:"weekRequests"`
	CacheRead    float64      `json:"cacheShare"` // share of input served from cache
	BusiestDay   string       `json:"busiestDay,omitempty"`
	BusiestHour  string       `json:"busiestHour,omitempty"`
	TokensPerPct int64        `json:"tokensPerPct"`
	TokensLeft   int64        `json:"tokensLeft"`
}

var modelRe = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)

// prettyModel turns "claude-opus-5-5" into "Opus 5.5".
func prettyModel(m string) string {
	s := modelRe.FindStringSubmatch(m)
	if s == nil {
		return m
	}
	name := strings.ToUpper(s[1][:1]) + s[1][1:]
	if s[3] != "" {
		return fmt.Sprintf("%s %s.%s", name, s[2], s[3])
	}
	return name + " " + s[2]
}

func buildStats(samples []Reading, events []TokenEvent, f Forecast, sec *ScopedForecast, now time.Time) Stats {
	st := Stats{Models: []ShareRow{}, Projects: []ShareRow{}, Sessions: []ShareRow{}, Past: []PastWindow{}, Days: []DayStat{}}
	if sec != nil {
		st.ScopedName = sec.Name
	}
	loc := now.Location()
	start, end := time.Unix(f.WindowStart, 0).In(loc), time.Unix(f.WindowEnd, 0).In(loc)

	// One bar per calendar day. A window that starts and ends mid-day touches
	// eight dates, with the reset day appearing at both ends.
	type dayAcc struct {
		a, b      time.Time
		tokens    int64
		reqs      int
		scopedTok int64
	}
	var days []dayAcc
	for a := start; a.Before(end); {
		b := time.Date(a.Year(), a.Month(), a.Day()+1, 0, 0, 0, 0, loc)
		if b.After(end) {
			b = end
		}
		days = append(days, dayAcc{a: a, b: b})
		a = b
	}
	models := map[string]*ShareRow{}
	projects := map[string]*ShareRow{}
	sessions := map[string]*ShareRow{}
	sessionWeight := map[string]float64{}
	modelWeightSum := map[string]float64{}
	projectWeight := map[string]float64{}
	var totalWeight float64
	var inputAll, cacheRead int64
	heatCut := now.Add(-4 * week).Unix()
	var weekday [7]int64
	var hours [24]int64

	for _, e := range events {
		if e.T >= heatCut && e.T <= now.Unix() {
			t := time.Unix(e.T, 0).In(loc)
			st.Heat[t.Weekday()][t.Hour()] += e.Tokens()
			weekday[t.Weekday()] += e.Tokens()
			hours[t.Hour()] += e.Tokens()
		}
		if e.T < f.WindowStart || e.T > f.WindowEnd {
			continue
		}
		w := e.Weight()
		totalWeight += w
		st.WeekTok += e.Tokens()
		st.WeekReqs++
		inputAll += e.In + e.CW + e.CR
		cacheRead += e.CR
		for i := range days {
			if e.T >= days[i].a.Unix() && e.T < days[i].b.Unix() {
				days[i].tokens += e.Tokens()
				days[i].reqs++
				if sec != nil && modelMatches(e.Model, sec.Name) {
					days[i].scopedTok += e.Tokens()
				}
				break
			}
		}
		add := func(m map[string]*ShareRow, wm map[string]float64, key, name, detail string) {
			r := m[key]
			if r == nil {
				r = &ShareRow{Name: name, Detail: detail}
				m[key] = r
			}
			r.Tokens += e.Tokens()
			r.Requests++
			wm[key] += w
		}
		add(models, modelWeightSum, prettyModel(e.Model), prettyModel(e.Model), "")
		proj := e.Project
		name := filepath.Base(strings.ReplaceAll(proj, `\`, "/"))
		if proj == "" {
			name, proj = "Unknown folder", "unknown"
		}
		add(projects, projectWeight, proj, name, proj)
		add(sessions, sessionWeight, e.Session, name, e.Session)
	}
	finish := func(m map[string]*ShareRow, wm map[string]float64, limit int) []ShareRow {
		out := make([]ShareRow, 0, len(m))
		for k, r := range m {
			if totalWeight > 0 {
				r.Share = 100 * wm[k] / totalWeight
				r.EstPct = f.Pct * wm[k] / totalWeight
			}
			out = append(out, *r)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Share != out[j].Share {
				return out[i].Share > out[j].Share
			}
			return out[i].Name < out[j].Name
		})
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		return out
	}
	st.Models = finish(models, modelWeightSum, 0)
	st.Projects = finish(projects, projectWeight, 8)
	st.Sessions = finish(sessions, sessionWeight, 6)
	if inputAll > 0 {
		st.CacheRead = 100 * float64(cacheRead) / float64(inputAll)
	}
	if f.Pct > 0 && st.WeekTok > 0 {
		st.TokensPerPct = int64(float64(st.WeekTok) / f.Pct)
		st.TokensLeft = int64(float64(st.TokensPerPct) * maxf(0, 100-f.Pct))
	}

	// Points per day: measured from the curve wherever possible.
	for _, day := range days {
		a, b := day.a, day.b
		d := DayStat{
			Date:     a.Format("2006-01-02"),
			Label:    a.Format("Mon"),
			T:        a.Unix(),
			End:      b.Unix(),
			Tokens:   day.tokens,
			Requests: day.reqs,
			Future:   a.After(now),
			Today:    !a.After(now) && b.After(now),
		}
		if !d.Future && len(f.Curve) > 0 {
			hi := b
			if hi.After(now) {
				hi = now
			}
			d.Pct = maxf(0, curveAt(f.Curve, hi.Unix())-curveAt(f.Curve, a.Unix()))
			d.PctEst = f.Curve[0].Est && firstMeasured(f.Curve) > a.Unix()
		}
		d.ScopedTokens = day.scopedTok
		if !d.Future {
			hi := b
			if hi.After(now) {
				hi = now
			}
			if sec != nil && len(sec.Forecast.Curve) > 0 {
				c := sec.Forecast.Curve
				d.ScopedPct = maxf(0, curveAt(c, hi.Unix())-curveAt(c, a.Unix()))
			}
			for _, g := range f.Gaps {
				if g.From < hi.Unix() && g.To > a.Unix() {
					d.Gap = true
				}
			}
		}
		st.Days = append(st.Days, d)
	}

	if m := maxIndex(weekday[:]); weekday[m] > 0 {
		st.BusiestDay = time.Weekday(m).String()
	}
	if m := maxIndex(hours[:]); hours[m] > 0 {
		st.BusiestHour = time.Date(2000, 1, 1, m, 0, 0, 0, time.UTC).Format("3 PM")
	}
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			if st.Heat[d][h] > st.HeatMax {
				st.HeatMax = st.Heat[d][h]
			}
		}
	}
	st.Past = pastWindows(samples, events, f, end)
	return st
}

func firstMeasured(c []Pt) int64 {
	for _, p := range c {
		if !p.Est {
			return p.T
		}
	}
	return 0
}

func maxIndex(v []int64) int {
	best := 0
	for i := range v {
		if v[i] > v[best] {
			best = i
		}
	}
	return best
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// pastWindows summarises up to eight finished weeks.
func pastWindows(samples []Reading, events []TokenEvent, f Forecast, end time.Time) []PastWindow {
	out := []PastWindow{}
	for i := 1; i <= 8; i++ {
		e := end.Add(-time.Duration(i) * week)
		s := e.Add(-week)
		pw := PastWindow{End: e.Unix()}
		for _, ev := range events {
			if ev.T >= s.Unix() && ev.T < e.Unix() {
				pw.Tokens += ev.Tokens()
				pw.Requests++
			}
		}
		for _, r := range samples {
			if r.Week == nil || r.T < s.Unix() || r.T >= e.Unix() {
				continue
			}
			pw.Measured = true
			if r.Week.Pct > pw.Peak {
				pw.Peak = r.Week.Pct
			}
			if r.Week.Pct >= 100 && pw.RanOutAt == 0 {
				pw.RanOutAt = r.T
			}
		}
		if !pw.Measured && pw.Tokens > 0 {
			// Estimate from this week's points-per-token.
			if f.Pct > 0 {
				var cur int64
				for _, ev := range events {
					if ev.T >= f.WindowStart && ev.T <= f.Now {
						cur += ev.Tokens()
					}
				}
				if cur > 0 {
					pw.Peak = minf(100, f.Pct*float64(pw.Tokens)/float64(cur))
				}
			}
		}
		if pw.Measured || pw.Tokens > 0 {
			out = append(out, pw)
		}
	}
	return out
}

func minf(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
