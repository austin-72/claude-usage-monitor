package main

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const appVersion = "1.3.0"

// App ties the pieces together.
type App struct {
	mu       sync.RWMutex
	cfg      Config
	dir      string
	samples  *SampleStore
	index    *TranscriptIndex
	chats    *ChatManager
	hub      *Hub
	demo     bool
	fixedNow time.Time

	lastCheck  int64
	checkErr   string
	checking   bool
	guardOff   bool
	noPlan     bool
	signedOut  bool
	signingIn  bool
	errStreak  int
	claudePath string
	nextCheck  int64
	alerts     alertState
	refreshCh  chan struct{}
	indexed    bool // the first read of Claude Code's history has finished

	// Claude Code's own login, from signin.go.
	signIn      authStatus
	signInAt    int64
	signInErr   string
	outSeen     int // times in a row Claude Code has said it is signed out
	signInAlert signInAlertState

	stateMu    sync.Mutex
	stateCache *State
	stateAt    time.Time
}

type alertState struct {
	Window        int64 `json:"window"`
	Fired         []int `json:"fired"`
	ForecastFired bool  `json:"forecastFired"`
	SessionWindow int64 `json:"sessionWindow"`
	// Per-model limits such as Fable, by name.
	Scoped map[string]*scopedAlert `json:"scoped,omitempty"`
}

type scopedAlert struct {
	Fired         []int `json:"fired"`
	ForecastFired bool  `json:"forecastFired"`
}

func newApp(demo string) (*App, error) {
	dir := dataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	a := &App{cfg: defaultConfig(), dir: dir, hub: newHub(), refreshCh: make(chan struct{}, 1), demo: demo != ""}
	cfgPath := filepath.Join(dir, "config.json")
	if readJSON(cfgPath, &a.cfg) == nil {
		var saved struct {
			ConfigVersion int `json:"configVersion"`
		}
		_ = readJSON(cfgPath, &saved)
		if migrateConfig(&a.cfg, saved.ConfigVersion) {
			_ = writeJSON(cfgPath, a.cfg)
		}
	}
	a.cfg.sanitize()
	_ = readJSON(filepath.Join(dir, "alerts.json"), &a.alerts)
	_ = readJSON(filepath.Join(dir, "signin-alert.json"), &a.signInAlert)
	a.samples = openSampleStore(filepath.Join(dir, "samples.jsonl"))
	a.index = newTranscriptIndex(filepath.Join(claudeConfigDir(), "projects"))
	a.chats = newChatManager(filepath.Join(dir, "chats"), a.hub.Publish, a.findClaude, a.afterChatTurn)
	if a.demo {
		seedDemo(a, demo)
	}
	return a, nil
}

func (a *App) now() time.Time {
	if !a.fixedNow.IsZero() {
		return a.fixedNow
	}
	return time.Now()
}

func (a *App) config() Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func (a *App) setConfig(c Config) error {
	c.sanitize()
	a.mu.Lock()
	a.cfg = c
	a.mu.Unlock()
	a.invalidate()
	return writeJSON(filepath.Join(a.dir, "config.json"), c)
}

func (a *App) findClaude() (string, error) {
	return findClaude(a.config().ClaudePath)
}

// startLogin opens Claude Code's own sign-in in a console window, so the user
// sees the browser link and can paste a code if asked. When it closes, usage
// is checked again straight away.
func (a *App) startLogin() error {
	if a.demo {
		return errors.New("signing in isn't available in the demo")
	}
	claude, err := a.findClaude()
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.signingIn {
		a.mu.Unlock()
		return nil
	}
	a.signingIn = true
	a.mu.Unlock()
	done := func() {
		a.mu.Lock()
		a.signingIn = false
		a.mu.Unlock()
		a.invalidate()
		a.hub.Publish("state", nil)
	}
	cmd := exec.Command(claude, "auth", "login", "--claudeai")
	cmd.Dir = checkDir()
	showConsole(cmd)
	if err := cmd.Start(); err != nil {
		done()
		return fmt.Errorf("couldn't start Claude Code sign-in: %w", err)
	}
	logf("sign-in window opened")
	a.invalidate()
	a.hub.Publish("state", nil)
	go func() {
		// Nobody needs longer than this; don't leave a stray process behind.
		t := time.AfterFunc(20*time.Minute, func() { killTree(cmd) })
		err := cmd.Wait()
		t.Stop()
		logf("sign-in window closed: %v", err)
		done()
		a.requestRefresh()
	}()
	return nil
}

func (a *App) afterChatTurn() {
	time.Sleep(4 * time.Second)
	a.requestRefresh()
}

func (a *App) requestRefresh() {
	select {
	case a.refreshCh <- struct{}{}:
	default:
	}
}

func (a *App) invalidate() {
	a.stateMu.Lock()
	a.stateCache = nil
	a.stateMu.Unlock()
	a.hub.Publish("state", nil)
}

// loop runs the zero-usage checks and the local transcript scan.
func (a *App) loop(ctx context.Context) {
	if a.demo {
		a.publishTray()
		a.fireSignInAlert()
		return
	}
	// The first read of a long history can take minutes, so it runs beside the
	// checks instead of holding them up.
	go func() {
		start := time.Now()
		a.index.Scan(a.now())
		a.mu.Lock()
		a.indexed = true
		a.mu.Unlock()
		if d := time.Since(start); d > 5*time.Second {
			logf("read Claude Code's history in %s", d.Round(time.Second))
		}
		a.invalidate()
	}()
	a.checkSignIn(ctx)
	a.check(ctx)
	scan := time.NewTicker(45 * time.Second)
	defer scan.Stop()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.refreshCh:
			a.mu.Lock()
			a.guardOff = false // a manual refresh is an explicit retry
			a.mu.Unlock()
			if a.isIndexed() {
				a.index.Scan(a.now())
			}
			a.check(ctx)
			a.checkSignIn(ctx)
		case <-scan.C:
			if !a.isIndexed() {
				continue
			}
			before := a.index.LastActivity()
			a.index.Scan(a.now())
			if a.index.LastActivity() != before {
				a.invalidate()
			}
		case <-tick.C:
			if a.dueForCheck() {
				a.check(ctx)
			}
			if a.signInDue() {
				a.checkSignIn(ctx)
			}
		}
	}
}

func (a *App) isIndexed() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.indexed
}

func (a *App) checkInterval() time.Duration {
	c := a.config()
	minutes := c.PollIdleMin
	if time.Since(time.Unix(a.index.LastActivity(), 0)) < 10*time.Minute {
		minutes = c.PollActiveMin
	}
	a.mu.RLock()
	streak := a.errStreak
	a.mu.RUnlock()
	d := time.Duration(minutes) * time.Minute
	for i := 0; i < streak && d < time.Hour; i++ {
		d *= 2
	}
	return d
}

func (a *App) dueForCheck() bool {
	a.mu.RLock()
	off, last := a.guardOff, a.lastCheck
	a.mu.RUnlock()
	if off {
		return false
	}
	now := a.now()
	// Check right after a reset, so the new week shows up immediately.
	if latest := a.samples.Latest(); latest != nil && latest.Week != nil && latest.Week.ResetsAt > 0 {
		if r := latest.Week.ResetsAt; r <= now.Unix() && last < r+30 && now.Unix() >= r+30 {
			return true
		}
	}
	return now.Sub(time.Unix(last, 0)) >= a.checkInterval()
}

func (a *App) check(ctx context.Context) {
	claude, err := a.findClaude()
	a.mu.Lock()
	a.lastCheck = a.now().Unix()
	if err != nil {
		a.checkErr = err.Error()
		a.claudePath = ""
		a.mu.Unlock()
		a.invalidate()
		return
	}
	a.claudePath = claude
	a.checking = true
	a.mu.Unlock()
	a.hub.Publish("state", nil)

	v, err := pollOnce(ctx, claude, a.now())
	// A failed check is often just a lost login. Ask Claude Code, so the
	// window can offer to sign in instead of showing a bare error.
	signedOut := false
	var st *authStatus
	if err != nil && !errors.Is(err, errPollGuard) {
		if s, e := readAuthStatus(ctx, claude); e == nil {
			st = &s
			// Past its end date Claude Code can still call itself signed in, so
			// having no plan to read is what shows that the login has ended.
			signedOut = !s.LoggedIn || (s.expired(a.now().Unix()) && errors.Is(err, errNoPlanData))
		}
	}

	a.mu.Lock()
	if st != nil {
		a.signIn, a.signInAt = *st, a.now().Unix()
	}
	if signedOut {
		if !a.signedOut {
			logf("Claude Code is signed out")
		}
		a.outSeen++
	} else {
		if a.signedOut {
			logf("Claude Code is signed in again")
		}
		a.outSeen = 0
	}
	a.signedOut = signedOut
	a.checking = false
	a.lastCheck = a.now().Unix()
	switch {
	case err == nil:
		a.checkErr = ""
		a.errStreak = 0
		a.noPlan = false
	case errors.Is(err, errPollGuard):
		a.guardOff = true
		a.checkErr = "Usage checks are paused because Claude Code reported model activity during one. Nothing further will run until you press Refresh."
	case signedOut:
		a.checkErr = "Claude Code is signed out, so usage can't be checked. Sign in with your Claude account to continue."
		a.errStreak++
	case errors.Is(err, errNoPlanData):
		a.noPlan = true
		a.checkErr = "Claude Code answered, but this login has no plan usage to read. Signing in again with your Claude account usually fixes this."
		a.errStreak++
	default:
		a.checkErr = err.Error()
		a.errStreak++
	}
	a.mu.Unlock()
	if err != nil {
		logf("usage check: %v", err)
	}
	if v != nil {
		if e := a.samples.Add(*v); e != nil {
			logf("saving reading: %v", e)
		}
	}
	a.invalidate()
	a.publishTray()
	// Until the history is read, the forecast doesn't know this person's usual
	// hours. Usage alerts wait for it and go out with the next check.
	if v != nil && a.isIndexed() {
		a.fireAlerts(v)
	}
	a.fireSignInAlert()
}

// fireAlerts sends each kind of notification at most once per window.
func (a *App) fireAlerts(v *Reading) {
	c := a.config()
	st := a.State()
	f := st.Forecast
	a.mu.Lock()
	changed := false
	// A real new week moves the reset by days; anything under 12 hours is the
	// same week reported slightly differently.
	moved := abs64(a.alerts.Window-f.WindowEnd) > 12*3600
	newWindow := a.alerts.Window != 0 && moved
	if a.alerts.Window == 0 || moved {
		a.alerts = alertState{Window: f.WindowEnd, SessionWindow: a.alerts.SessionWindow}
		changed = true
	}
	var send [][2]string
	if newWindow && c.AlertReset {
		send = append(send, [2]string{"Your weekly usage has reset", "A new week starts now. It next resets " + time.Unix(f.WindowEnd, 0).Format("Monday at 3:04 PM") + "."})
	}
	if v.Week != nil {
		top := -1
		for _, th := range c.Alerts {
			if v.Week.Pct >= float64(th) && !containsInt(a.alerts.Fired, th) {
				a.alerts.Fired = append(a.alerts.Fired, th)
				changed = true
				if th > top {
					top = th
				}
			}
		}
		if top >= 0 && !newWindow {
			send = append(send, [2]string{fmt.Sprintf("%d%% of your weekly usage is gone", int(v.Week.Pct)),
				"It resets " + time.Unix(f.WindowEnd, 0).Format("Monday at 3:04 PM") + "."})
		}
	}
	if c.AlertForecast && !a.alerts.ForecastFired && f.Status == "over" && f.Confidence != "low" && f.RunoutLikely != 0 {
		a.alerts.ForecastFired = true
		changed = true
		send = append(send, [2]string{"You're on course to run out early",
			"At this pace, weekly usage runs out around " + time.Unix(f.RunoutLikely, 0).Format("Monday 3 PM") +
				", before the reset " + time.Unix(f.WindowEnd, 0).Format("Monday at 3:04 PM") + "."})
	}
	resetText := "It resets " + time.Unix(f.WindowEnd, 0).Format("Monday at 3:04 PM") + "."
	scopedState := func(name string) *scopedAlert {
		if a.alerts.Scoped == nil {
			a.alerts.Scoped = map[string]*scopedAlert{}
		}
		if a.alerts.Scoped[name] == nil {
			a.alerts.Scoped[name] = &scopedAlert{}
		}
		return a.alerts.Scoped[name]
	}
	for _, n := range v.Scoped {
		sa := scopedState(n.Name)
		top := -1
		for _, th := range c.Alerts {
			if n.Pct >= float64(th) && !containsInt(sa.Fired, th) {
				sa.Fired = append(sa.Fired, th)
				changed = true
				if th > top {
					top = th
				}
			}
		}
		if top >= 0 && !newWindow {
			send = append(send, [2]string{fmt.Sprintf("%d%% of your %s usage is gone", int(n.Pct), n.Name), resetText})
		}
	}
	for _, sf := range st.Scoped {
		sa := scopedState(sf.Name)
		g := sf.Forecast
		if c.AlertForecast && !sa.ForecastFired && g.Status == "over" && g.Confidence != "low" && g.RunoutLikely != 0 {
			sa.ForecastFired = true
			changed = true
			send = append(send, [2]string{"You're on course to run out of " + sf.Name + " early",
				"At this pace, " + sf.Name + " usage runs out around " + time.Unix(g.RunoutLikely, 0).Format("Monday 3 PM") +
					". Other models keep working until your overall limit. " + resetText})
		}
	}
	if c.AlertSession && v.Session != nil && v.Session.Pct >= 90 && v.Session.ResetsAt != a.alerts.SessionWindow {
		a.alerts.SessionWindow = v.Session.ResetsAt
		changed = true
		msg := fmt.Sprintf("Current session is at %d%%.", int(v.Session.Pct))
		if v.Session.ResetsAt > 0 {
			msg += " It resets at " + time.Unix(v.Session.ResetsAt, 0).Format("3:04 PM") + "."
		}
		send = append(send, [2]string{"Your 5-hour session is nearly used up", msg})
	}
	snapshot := a.alerts
	a.mu.Unlock()
	if changed {
		_ = writeJSON(filepath.Join(a.dir, "alerts.json"), snapshot)
	}
	for _, m := range send {
		notify(m[0], m[1])
	}
}

func containsInt(v []int, x int) bool {
	for _, i := range v {
		if i == x {
			return true
		}
	}
	return false
}

func (a *App) publishTray() {
	s := a.State()
	pct := -1
	tip := "Claude Usage Monitor: waiting for data"
	status := s.Forecast.Status
	if s.Limits.Week != nil {
		pct = int(s.Limits.Week.Pct)
		tip = fmt.Sprintf("Weekly usage %d%%", pct)
		if s.Forecast.RunoutLikely != 0 {
			tip += ", runs out " + time.Unix(s.Forecast.RunoutLikely, 0).Format("Mon 3 PM")
		} else if s.Forecast.Status != "nodata" && s.Forecast.Status != "early" {
			tip += fmt.Sprintf(", heading for about %d%%", int(minf(s.Forecast.FinalLikely, 100)))
		}
	}
	for _, sf := range s.Scoped {
		g := sf.Forecast
		if g.Status == "nodata" {
			continue
		}
		tip += fmt.Sprintf("\n%s %d%%", sf.Name, int(g.Pct))
		if g.RunoutLikely != 0 {
			tip += ", runs out " + time.Unix(g.RunoutLikely, 0).Format("Mon 3 PM")
		}
		if sf.Name == s.Headline {
			status = g.Status // the icon takes the colour of whichever limit is hit first
		}
	}
	switch v := s.SignIn; v.State {
	case "out":
		// The last percentage is stale now, and this matters more.
		if pct >= 0 {
			tip = fmt.Sprintf("Claude Code is signed out\nLast reading: weekly usage %d%%", pct)
		} else {
			tip = "Claude Code is signed out"
		}
		status = "signedout"
	case "soon", "anytime", "overdue":
		tip += "\nClaude Code sign-in ends by " + time.Unix(v.Latest, 0).Format("Mon, Jan 2")
	}
	setTrayStatus(pct, status, tip)
}

// State is everything the window shows.
type State struct {
	Version  string   `json:"version"`
	Demo     bool     `json:"demo"`
	Now      int64    `json:"now"`
	Limits   Limits   `json:"limits"`
	Forecast Forecast `json:"forecast"`
	// Scoped holds a forecast for each per-model limit, most at risk first.
	Scoped    []ScopedForecast `json:"scopedForecasts"`
	Secondary string           `json:"secondary"` // the one drawn beside the overall limit
	Headline  string           `json:"headline"`  // the limit hit first: "" is the overall one
	Stats     Stats            `json:"stats"`
	Config    Config           `json:"config"`
	Check     Check            `json:"check"`
	Schedule  Schedule         `json:"schedule"`
	SignIn    SignInView       `json:"signIn"`
	Indexing  bool             `json:"indexing"` // still reading Claude Code's history
	Autostart bool             `json:"autostart"`
	Projects  []string         `json:"projects"`
	Home      string           `json:"home"`
}

type ScopedForecast struct {
	Name     string   `json:"name"`
	Forecast Forecast `json:"forecast"`
}

// riskKey orders forecasts by how soon the limit is hit: lower is sooner.
func riskKey(f Forecast) int64 {
	switch {
	case f.Status == "exhausted":
		return 0
	case f.Status == "over" && f.RunoutLikely != 0:
		return f.RunoutLikely
	default:
		return math.MaxInt64 - int64(f.FinalLikely*1000) - 1
	}
}

// scopedForecasts builds a forecast for each per-model limit in the latest
// reading and decides which limit the headline should be about.
func scopedForecasts(samples []Reading, events []TokenEvent, latest *Reading, week Forecast, end, now time.Time) (out []ScopedForecast, secondary, headline string) {
	out = []ScopedForecast{}
	if latest == nil {
		return
	}
	for _, n := range latest.Scoped {
		sEnd := end
		if n.ResetsAt > now.Unix() {
			sEnd = time.Unix(n.ResetsAt, 0).In(now.Location())
		}
		out = append(out, ScopedForecast{Name: n.Name, Forecast: buildScopedForecast(samples, events, n.Name, sEnd, now)})
	}
	sort.SliceStable(out, func(i, j int) bool { return riskKey(out[i].Forecast) < riskKey(out[j].Forecast) })
	for _, sf := range out {
		if sf.Forecast.Status == "nodata" {
			continue
		}
		if secondary == "" && abs64(sf.Forecast.WindowEnd-week.WindowEnd) <= 3600 {
			secondary = sf.Name
		}
		g := sf.Forecast
		hit := g.Status == "exhausted" || (g.Status == "over" && g.RunoutLikely != 0)
		if headline == "" && hit && week.Status != "exhausted" && riskKey(g) < riskKey(week) {
			headline = sf.Name
		}
	}
	return
}

type Limits struct {
	Session *Limit       `json:"session"`
	Week    *Limit       `json:"week"`
	Scoped  []NamedLimit `json:"scoped"`
	Extra   *ExtraUsage  `json:"extra"`
	Plan    string       `json:"plan"`
}

type Check struct {
	Last     int64  `json:"last"`
	LastGood int64  `json:"lastGood"`
	Next     int64  `json:"next"`
	Error    string `json:"error,omitempty"`
	Running  bool   `json:"running"`
	Paused   bool   `json:"paused"`
	NoPlan   bool   `json:"noPlan"`
	// SignedOut means Claude Code itself reports no login; SigningIn means
	// the sign-in window opened from here is still open.
	SignedOut bool   `json:"signedOut"`
	SigningIn bool   `json:"signingIn"`
	Claude    string `json:"claude"`
	Source    string `json:"source,omitempty"`
}

type Schedule struct {
	ResetAt    int64  `json:"resetAt"`
	Source     string `json:"source"` // claude or schedule
	Configured int64  `json:"configured"`
	Differs    bool   `json:"differs"`
}

// State builds the view, cached briefly so several open pages don't each
// recompute the forecast.
func (a *App) State() *State {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.stateCache != nil && time.Since(a.stateAt) < 15*time.Second {
		return a.stateCache
	}
	s := a.buildState()
	a.stateCache, a.stateAt = s, time.Now()
	return s
}

func (a *App) buildState() *State {
	now := a.now()
	cfg := a.config()
	samples := a.samples.All()
	latest := a.samples.Latest()
	events := a.index.Events()
	end, source := windowEndFor(cfg, latest, now)
	configured := nextScheduledReset(cfg, now)
	f := buildForecast(samples, events, end, now)
	scoped, secondary, headline := scopedForecasts(samples, events, latest, f, end, now)
	var sec *ScopedForecast
	for i := range scoped {
		if scoped[i].Name == secondary {
			sec = &scoped[i]
		}
	}
	s := &State{
		Version: appVersion, Demo: a.demo, Now: now.Unix(), Config: cfg, Forecast: f,
		Scoped: scoped, Secondary: secondary, Headline: headline,
		Stats:     buildStats(samples, events, f, sec, now),
		Schedule:  Schedule{ResetAt: end.Unix(), Source: source, Configured: configured.Unix()},
		Limits:    Limits{Scoped: []NamedLimit{}},
		Projects:  a.index.RecentProjects(12),
		Autostart: autostartEnabled(),
		SignIn:    a.signInView(),
		Indexing:  !a.demo && !a.isIndexed(),
	}
	if abs64(end.Unix()-configured.Unix()) > 1800 {
		s.Schedule.Differs = true
	}
	s.Home, _ = os.UserHomeDir()
	if s.Projects == nil {
		s.Projects = []string{}
	}
	if latest != nil {
		fresh := func(l *Limit) *Limit {
			// A meter whose reset time has passed has really gone back to zero.
			if l != nil && l.ResetsAt != 0 && l.ResetsAt <= now.Unix() {
				return &Limit{Pct: 0}
			}
			return l
		}
		s.Limits.Session = fresh(latest.Session)
		s.Limits.Week = fresh(latest.Week)
		for _, n := range latest.Scoped {
			if l := fresh(&n.Limit); l != nil {
				s.Limits.Scoped = append(s.Limits.Scoped, NamedLimit{Name: n.Name, Limit: *l})
			}
		}
		s.Limits.Extra = latest.Extra
		s.Limits.Plan = latest.Plan
		s.Check.LastGood = latest.T
		s.Check.Source = latest.Source
	}
	a.mu.RLock()
	s.Check.Last = a.lastCheck
	s.Check.Error = a.checkErr
	s.Check.Running = a.checking
	s.Check.Paused = a.guardOff
	s.Check.NoPlan = a.noPlan
	s.Check.SignedOut = a.signedOut
	s.Check.SigningIn = a.signingIn
	s.Check.Claude = a.claudePath
	a.mu.RUnlock()
	if a.demo {
		s.Check.Claude = "demo"
	}
	return s
}

// exportCSV writes the reading history and per-response token log to Downloads.
func (a *App) exportCSV() (string, error) {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, "Downloads")
	if _, err := os.Stat(dir); err != nil {
		dir = home
	}
	stamp := a.now().Format("2006-01-02-1504")
	p1 := filepath.Join(dir, "claude-usage-readings-"+stamp+".csv")
	f, err := os.Create(p1)
	if err != nil {
		return "", err
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"time", "weekly_pct", "weekly_resets", "session_pct", "session_resets"})
	stamp2 := func(v int64) string {
		if v == 0 {
			return ""
		}
		return time.Unix(v, 0).Format(time.RFC3339)
	}
	for _, s := range a.samples.All() {
		row := []string{time.Unix(s.T, 0).Format(time.RFC3339), "", "", "", ""}
		if s.Week != nil {
			row[1], row[2] = strconv.FormatFloat(s.Week.Pct, 'f', -1, 64), stamp2(s.Week.ResetsAt)
		}
		if s.Session != nil {
			row[3], row[4] = strconv.FormatFloat(s.Session.Pct, 'f', -1, 64), stamp2(s.Session.ResetsAt)
		}
		_ = w.Write(row)
	}
	w.Flush()
	f.Close()

	p2 := filepath.Join(dir, "claude-usage-tokens-"+stamp+".csv")
	f2, err := os.Create(p2)
	if err != nil {
		return p1, err
	}
	w2 := csv.NewWriter(f2)
	_ = w2.Write([]string{"time", "model", "project", "session", "input", "output", "cache_write", "cache_read"})
	for _, e := range a.index.Events() {
		_ = w2.Write([]string{time.Unix(e.T, 0).Format(time.RFC3339), e.Model, e.Project, e.Session,
			strconv.FormatInt(e.In, 10), strconv.FormatInt(e.Out, 10), strconv.FormatInt(e.CW, 10), strconv.FormatInt(e.CR, 10)})
	}
	w2.Flush()
	f2.Close()
	return p1, nil
}

var logMu sync.Mutex

func logf(format string, args ...any) {
	line := time.Now().Format(time.RFC3339) + " " + fmt.Sprintf(format, args...) + "\n"
	logMu.Lock()
	defer logMu.Unlock()
	p := filepath.Join(dataDir(), "monitor.log")
	if info, err := os.Stat(p); err == nil && info.Size() > 2*1024*1024 {
		_ = os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(strings.TrimRight(line, "\n") + "\n")
}
