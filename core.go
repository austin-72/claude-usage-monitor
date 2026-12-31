package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Config is everything the user can change in Settings.
type Config struct {
	ResetWeekday   int    `json:"resetWeekday"` // 0 = Sunday … 6 = Saturday
	ResetHour      int    `json:"resetHour"`
	ResetMinute    int    `json:"resetMinute"`
	Alerts         []int  `json:"alerts"`
	AlertForecast  bool   `json:"alertForecast"`
	AlertSession   bool   `json:"alertSession"`
	AlertReset     bool   `json:"alertReset"`
	AlertSignIn    bool   `json:"alertSignIn"`    // before Claude Code signs out, and when it has
	SignInWarnDays int    `json:"signInWarnDays"` // days before the earliest possible sign-out
	PollActiveMin  int    `json:"pollActiveMin"`
	PollIdleMin    int    `json:"pollIdleMin"`
	ClaudePath     string `json:"claudePath"`
	Theme          string `json:"theme"` // system, light, dark
	ChatModel      string `json:"chatModel"`
	ChatEffort     string `json:"chatEffort"`
	ChatPermission string `json:"chatPermission"`
	ChatCwd        string `json:"chatCwd"`
	AlwaysOnTop    bool   `json:"alwaysOnTop"`
	MinimizeToTray bool   `json:"minimizeToTray"`
	ChatEnabled    bool   `json:"chatEnabled"`
	ConfigVersion  int    `json:"configVersion"`
}

// configVersion 2 moved usage checks to once a minute.
const configVersion = 2

// migrateConfig brings settings saved by an older version up to date. saved is
// the version found in the file, 0 if it predates versioning.
func migrateConfig(c *Config, saved int) bool {
	if saved >= configVersion {
		return false
	}
	if saved < 2 {
		c.PollActiveMin, c.PollIdleMin = 1, 1
	}
	c.ConfigVersion = configVersion
	return true
}

func defaultConfig() Config {
	return Config{
		ResetWeekday:   int(time.Saturday),
		ResetHour:      16,
		Alerts:         []int{50, 75, 90, 95},
		AlertForecast:  true,
		AlertSession:   true,
		AlertReset:     true,
		AlertSignIn:    true,
		SignInWarnDays: 7,
		PollActiveMin:  1,
		PollIdleMin:    1,
		Theme:          "system",
		ChatPermission: "default",
		MinimizeToTray: true,
		ChatEnabled:    true,
		ConfigVersion:  configVersion,
	}
}

func (c *Config) sanitize() {
	if c.ResetWeekday < 0 || c.ResetWeekday > 6 {
		c.ResetWeekday = int(time.Saturday)
	}
	if c.ResetHour < 0 || c.ResetHour > 23 {
		c.ResetHour = 16
	}
	if c.ResetMinute < 0 || c.ResetMinute > 59 {
		c.ResetMinute = 0
	}
	if c.PollActiveMin < 1 {
		c.PollActiveMin = 1
	}
	if c.PollIdleMin < c.PollActiveMin {
		c.PollIdleMin = c.PollActiveMin
	}
	if c.SignInWarnDays < 1 {
		c.SignInWarnDays = 1
	}
	if c.SignInWarnDays > 14 {
		c.SignInWarnDays = 14
	}
	if c.Theme != "light" && c.Theme != "dark" {
		c.Theme = "system"
	}
	if c.Alerts == nil {
		c.Alerts = []int{}
	}
}

func dataDir() string {
	if d := os.Getenv("CUM_DATA_DIR"); d != "" {
		return d
	}
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "ClaudeUsageMonitor")
		}
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "claude-usage-monitor")
}

func claudeConfigDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude")
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeJSON replaces the file atomically so a crash can't leave half a file.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Limit is one usage meter, as a percentage used plus when it resets.
type Limit struct {
	Pct      float64 `json:"pct"`
	ResetsAt int64   `json:"resetsAt,omitempty"` // unix seconds; 0 if unknown
}

type NamedLimit struct {
	Name string `json:"name"`
	Limit
}

type ExtraUsage struct {
	Enabled  bool     `json:"enabled"`
	Used     *float64 `json:"used,omitempty"`  // minor units (cents for USD)
	Limit    *float64 `json:"limit,omitempty"` // minor units
	Pct      *float64 `json:"pct,omitempty"`
	Currency string   `json:"currency,omitempty"`
}

// Reading is what one zero-usage check returned.
type Reading struct {
	T       int64        `json:"t"`
	Session *Limit       `json:"session,omitempty"`
	Week    *Limit       `json:"week,omitempty"`
	Scoped  []NamedLimit `json:"scoped,omitempty"`
	Extra   *ExtraUsage  `json:"extra,omitempty"`
	Plan    string       `json:"plan,omitempty"`
	Source  string       `json:"source,omitempty"`
}

// SampleStore keeps the reading history as an append-only JSON-lines file.
type SampleStore struct {
	mu      sync.RWMutex
	path    string
	samples []Reading
}

func openSampleStore(path string) *SampleStore {
	s := &SampleStore{path: path}
	f, err := os.Open(path)
	if err != nil {
		return s
	}
	defer f.Close()
	r := bufio.NewScanner(f)
	r.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for r.Scan() {
		var v Reading
		if json.Unmarshal(r.Bytes(), &v) == nil && v.T > 0 {
			if v.Week != nil {
				v.Week.ResetsAt = roundToMinute(v.Week.ResetsAt)
			}
			if v.Session != nil {
				v.Session.ResetsAt = roundToMinute(v.Session.ResetsAt)
			}
			for i := range v.Scoped {
				v.Scoped[i].ResetsAt = roundToMinute(v.Scoped[i].ResetsAt)
			}
			s.samples = append(s.samples, v)
		}
	}
	return s
}

// roundToMinute removes the second-level jitter in the reset times Claude Code
// reports (3:00:00 one check, 2:59:59 the next), which otherwise looks like a
// new week each time.
func roundToMinute(t int64) int64 {
	if t <= 0 {
		return t
	}
	return (t + 30) / 60 * 60
}

func sameLimit(a, b *Limit) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Pct == b.Pct && a.ResetsAt == b.ResetsAt
}

// Add records a reading. Unchanged readings are thinned to one every 30 minutes
// so a machine left on for months doesn't grow the file for no reason.
func (s *SampleStore) Add(v Reading) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.samples); n > 0 {
		last := s.samples[n-1]
		if sameLimit(last.Week, v.Week) && sameLimit(last.Session, v.Session) && v.T-last.T < 1800 {
			return nil
		}
	}
	s.samples = append(s.samples, v)
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func (s *SampleStore) All() []Reading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Reading(nil), s.samples...)
}

func (s *SampleStore) Latest() *Reading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.samples) == 0 {
		return nil
	}
	v := s.samples[len(s.samples)-1]
	return &v
}

// nextScheduledReset returns the first configured weekly reset after `now`.
func nextScheduledReset(c Config, now time.Time) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), c.ResetHour, c.ResetMinute, 0, 0, now.Location())
	days := (c.ResetWeekday - int(now.Weekday()) + 7) % 7
	t = t.AddDate(0, 0, days)
	if !t.After(now) {
		t = t.AddDate(0, 0, 7)
	}
	return t
}

// windowEndFor picks the end of the current weekly window. Claude's own reported
// reset time wins while it is still in the future; otherwise the schedule from
// Settings is used.
func windowEndFor(c Config, latest *Reading, now time.Time) (time.Time, string) {
	if latest != nil && latest.Week != nil && latest.Week.ResetsAt > now.Unix() {
		return time.Unix(latest.Week.ResetsAt, 0).In(now.Location()), "claude"
	}
	return nextScheduledReset(c, now), "schedule"
}

var errPollGuard = errors.New("usage check stopped: Claude Code reported model activity")
