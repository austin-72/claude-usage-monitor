package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// findClaude locates the unmodified Claude Code program installed on this PC.
func findClaude(configured string) (string, error) {
	if configured != "" {
		if _, err := os.Stat(configured); err == nil {
			return configured, nil
		}
		return "", fmt.Errorf("Claude Code was not found at %s", configured)
	}
	if p := os.Getenv("CUM_CLAUDE"); p != "" {
		return p, nil
	}
	names := []string{"claude"}
	if runtime.GOOS == "windows" {
		names = []string{"claude.exe", "claude.cmd"}
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}
	home, _ := os.UserHomeDir()
	var cands []string
	if runtime.GOOS == "windows" {
		cands = []string{
			filepath.Join(home, ".local", "bin", "claude.exe"),
			filepath.Join(os.Getenv("APPDATA"), "npm", "claude.cmd"),
			filepath.Join(home, ".bun", "bin", "claude.exe"),
			filepath.Join(home, "scoop", "shims", "claude.exe"),
			filepath.Join(home, "scoop", "shims", "claude.cmd"),
		}
	} else {
		cands = []string{filepath.Join(home, ".local", "bin", "claude")}
	}
	for _, c := range cands {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", errors.New("Claude Code isn't installed, or isn't on your PATH")
}

// quietSettings points Claude Code at a settings file that turns hooks off for
// usage checks, so a check never fires the user's own SessionStart hooks.
func quietSettings() string {
	p := filepath.Join(dataDir(), "check-settings.json")
	if _, err := os.Stat(p); err != nil {
		_ = os.WriteFile(p, []byte(`{"disableAllHooks":true}`), 0o600)
	}
	return p
}

func checkDir() string {
	p := filepath.Join(dataDir(), "check")
	_ = os.MkdirAll(p, 0o700)
	return p
}

func checkArgs() []string {
	return []string{"-p", "--no-session-persistence", "--strict-mcp-config", "--settings", quietSettings()}
}

// getUsageResponse mirrors the documented get_usage control response.
type getUsageResponse struct {
	Session struct {
		TotalCostUSD float64         `json:"total_cost_usd"`
		ModelUsage   json.RawMessage `json:"model_usage"`
	} `json:"session"`
	SubscriptionType *string `json:"subscription_type"`
	Available        bool    `json:"rate_limits_available"`
	RateLimits       *struct {
		FiveHour *rawWindow `json:"five_hour"`
		SevenDay *rawWindow `json:"seven_day"`
		Sonnet   *rawWindow `json:"seven_day_sonnet"`
		Opus     *rawWindow `json:"seven_day_opus"`
		Scoped   []struct {
			DisplayName string `json:"display_name"`
			rawWindow
		} `json:"model_scoped"`
		Extra *struct {
			Enabled  bool     `json:"is_enabled"`
			Limit    *float64 `json:"monthly_limit"`
			Used     *float64 `json:"used_credits"`
			Pct      *float64 `json:"utilization"`
			Currency *string  `json:"currency"`
		} `json:"extra_usage"`
	} `json:"rate_limits"`
}

type rawWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *string  `json:"resets_at"`
}

func (w *rawWindow) limit() *Limit {
	if w == nil || w.Utilization == nil {
		return nil
	}
	l := &Limit{Pct: *w.Utilization}
	if w.ResetsAt != nil {
		if t, err := time.Parse(time.RFC3339, *w.ResetsAt); err == nil {
			l.ResetsAt = roundToMinute(t.Unix())
		}
	}
	return l
}

var errNoPlanData = errors.New("this Claude Code login has no plan usage to read")

// parseGetUsage turns a get_usage response into a Reading.
// A usage check must never have spent anything, so non-zero session spend is an
// error, not a reading.
func parseGetUsage(raw []byte, now time.Time) (*Reading, error) {
	var r getUsageResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("unreadable usage response: %w", err)
	}
	if r.Session.TotalCostUSD > 0 {
		return nil, errPollGuard
	}
	if len(r.Session.ModelUsage) > 2 { // anything but {} or empty
		return nil, errPollGuard
	}
	if !r.Available || r.RateLimits == nil {
		return nil, errNoPlanData
	}
	v := &Reading{T: now.Unix(), Source: "get_usage"}
	if r.SubscriptionType != nil {
		v.Plan = *r.SubscriptionType
	}
	rl := r.RateLimits
	v.Session = rl.FiveHour.limit()
	v.Week = rl.SevenDay.limit()
	add := func(name string, w *rawWindow) {
		if l := w.limit(); l != nil {
			v.Scoped = append(v.Scoped, NamedLimit{Name: name, Limit: *l})
		}
	}
	add("Sonnet", rl.Sonnet)
	add("Opus", rl.Opus)
	for i := range rl.Scoped {
		add(rl.Scoped[i].DisplayName, &rl.Scoped[i].rawWindow)
	}
	if e := rl.Extra; e != nil {
		v.Extra = &ExtraUsage{Enabled: e.Enabled, Used: e.Used, Limit: e.Limit, Pct: e.Pct}
		if e.Currency != nil {
			v.Extra.Currency = *e.Currency
		}
	}
	if v.Week == nil && v.Session == nil {
		return nil, errors.New("usage response had no weekly or session meter")
	}
	return v, nil
}

// pollOnce asks Claude Code for plan usage without sending any prompt.
// It starts Claude Code's stream mode, sends only the get_usage control request,
// and closes it again. If get_usage is unavailable it falls back to /usage, a
// local command that makes no model call.
func pollOnce(ctx context.Context, claude string, now time.Time) (*Reading, error) {
	v, err := pollStructured(ctx, claude, now)
	if err == nil || errors.Is(err, errPollGuard) || errors.Is(err, errNoPlanData) {
		return v, err
	}
	logf("structured usage check failed, trying /usage: %v", err)
	v2, err2 := pollUsageCommand(ctx, claude, now)
	if err2 != nil {
		return nil, fmt.Errorf("%v; /usage: %w", err, err2)
	}
	return v2, nil
}

func pollStructured(ctx context.Context, claude string, now time.Time) (*Reading, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	args := append(checkArgs(), "--input-format", "stream-json", "--output-format", "stream-json", "--verbose")
	cmd := exec.Command(claude, args...)
	cmd.Dir = checkDir()
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4000}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { killTree(cmd) })
	defer stop()
	defer func() {
		stdin.Close()
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			killTree(cmd)
			<-done
		}
	}()

	const reqID = "usage-monitor-check"
	req := `{"type":"control_request","request_id":"` + reqID + `","request":{"subtype":"get_usage","skip_behaviors":true}}` + "\n"
	if _, err := io.WriteString(stdin, req); err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(stdout, 256*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var m struct {
				Type     string `json:"type"`
				Response struct {
					Subtype   string          `json:"subtype"`
					RequestID string          `json:"request_id"`
					Response  json.RawMessage `json:"response"`
					Error     string          `json:"error"`
				} `json:"response"`
			}
			if json.Unmarshal(line, &m) == nil {
				switch m.Type {
				case "assistant", "stream_event":
					// Nothing here should ever reach the model. Stop at once.
					return nil, errPollGuard
				case "control_response":
					if m.Response.RequestID != reqID {
						continue
					}
					if m.Response.Subtype != "success" {
						return nil, fmt.Errorf("get_usage error: %s", m.Response.Error)
					}
					return parseGetUsage(m.Response.Response, now)
				}
			}
		}
		if err != nil {
			msg := strings.TrimSpace(stderr.String())
			if ctx.Err() != nil {
				return nil, errors.New("Claude Code took too long to answer")
			}
			if msg != "" {
				return nil, errors.New(firstLines(msg, 3))
			}
			return nil, errors.New("Claude Code exited without answering")
		}
	}
}

func pollUsageCommand(ctx context.Context, claude string, now time.Time) (*Reading, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	args := append(checkArgs(), "--output-format", "json", "/usage")
	cmd := exec.Command(claude, args...)
	cmd.Dir = checkDir()
	hideWindow(cmd)
	stop := context.AfterFunc(ctx, func() { killTree(cmd) })
	defer stop()
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseUsageResult(out, now)
}

// parseUsageResult reads /usage's JSON result, refusing it unless it is provably
// a local command that took no model turns.
func parseUsageResult(out []byte, now time.Time) (*Reading, error) {
	var r struct {
		Result       string  `json:"result"`
		NumTurns     int     `json:"num_turns"`
		TotalCost    float64 `json:"total_cost_usd"`
		LocalCommand string  `json:"local_command"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, err
	}
	if r.NumTurns != 0 || r.TotalCost != 0 || r.LocalCommand != "usage" {
		return nil, errPollGuard
	}
	v := parseUsageText(r.Result, now)
	if v == nil {
		return nil, errNoPlanData
	}
	return v, nil
}

var (
	usageLineRe = regexp.MustCompile(`(?m)^(Current session|Current week \(([^)]+)\)): (\d+(?:\.\d+)?)% used(?: · resets (.+?))?\s*$`)
	resetRe     = regexp.MustCompile(`^(?:([A-Z][a-z]{2}) (\d{1,2})(?:, (\d{4}))?(?:,| at)? )?(\d{1,2})(?::(\d{2}))?\s*([ap]m)(?: \(([^)]+)\))?$`)
)

// parseUsageText understands the plain-text rows printed by /usage, e.g.
// "Current week (all models): 43% used · resets Nov 7, 4pm (America/Chicago)".
func parseUsageText(text string, now time.Time) *Reading {
	v := &Reading{T: now.Unix(), Source: "usage_text"}
	for _, m := range usageLineRe.FindAllStringSubmatch(text, -1) {
		pct, _ := strconv.ParseFloat(m[3], 64)
		l := Limit{Pct: pct, ResetsAt: parseResetText(m[4], now)}
		switch {
		case m[1] == "Current session":
			v.Session = &l
		case m[2] == "all models":
			v.Week = &l
		default:
			v.Scoped = append(v.Scoped, NamedLimit{Name: strings.TrimSuffix(m[2], " only"), Limit: l})
		}
	}
	if v.Week == nil && v.Session == nil {
		return nil
	}
	return v
}

func parseResetText(s string, now time.Time) int64 {
	m := resetRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0
	}
	loc := now.Location()
	if m[7] != "" {
		if l, err := time.LoadLocation(m[7]); err == nil {
			loc = l
		}
	}
	nowL := now.In(loc)
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	if m[6] == "pm" && hour != 12 {
		hour += 12
	}
	if m[6] == "am" && hour == 12 {
		hour = 0
	}
	year, month, day := nowL.Date()
	if m[1] != "" {
		mt, err := time.Parse("Jan", m[1])
		if err != nil {
			return 0
		}
		month = mt.Month()
		day, _ = strconv.Atoi(m[2])
		if m[3] != "" {
			year, _ = strconv.Atoi(m[3])
		}
	}
	t := time.Date(year, month, day, hour, minute, 0, 0, loc)
	if t.Before(nowL) {
		if m[1] == "" {
			t = t.AddDate(0, 0, 1) // time only: means the next occurrence
		} else if m[3] == "" {
			t = t.AddDate(1, 0, 0) // crossed the new year
		}
	}
	return t.Unix()
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		q := p
		if len(q) > l.n {
			q = q[:l.n]
		}
		l.w.Write(q)
		l.n -= len(q)
	}
	return len(p), nil
}

func firstLines(s string, n int) string {
	parts := strings.Split(s, "\n")
	if len(parts) > n {
		parts = parts[:n]
	}
	return strings.Join(parts, " ")
}

// authLoggedIn asks Claude Code whether it has a saved login. This reads local
// state only and starts no session. Claude Code may exit non-zero when signed
// out, so the JSON on stdout decides, not the exit code.
func authLoggedIn(ctx context.Context, claude string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.Command(claude, "auth", "status", "--json")
	cmd.Dir = checkDir()
	hideWindow(cmd)
	stop := context.AfterFunc(ctx, func() { killTree(cmd) })
	defer stop()
	out, runErr := cmd.Output()
	return parseAuthStatus(out, runErr)
}

func parseAuthStatus(out []byte, runErr error) (bool, error) {
	var s struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(out, &s) != nil || s.LoggedIn == nil {
		if runErr != nil {
			return false, runErr
		}
		return false, errors.New("unreadable auth status")
	}
	return *s.LoggedIn, nil
}
