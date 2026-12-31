package main

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// This file watches Claude Code's own sign-in, so the user hears about it before
// it ends. Everything comes from `claude auth status`, which reports dates and
// never prints a token; the credentials file itself is never opened.

// signInSlack is how long before the reported end date a sign-in may already
// stop working. Claude Code documents its end as a three-day range.
const signInSlack = 3 * 24 * 3600

const (
	oneDay = 24 * 3600

	signInCheckNormal = 30 * 60
	signInCheckSoon   = 5 * 60
	signInCheckOut    = 60 // notice quickly when someone signs in elsewhere
)

// authStatus is Claude Code's answer about its login.
type authStatus struct {
	LoggedIn  bool
	Method    string
	ExpiresAt int64 // unix seconds; the latest the sign-in can last, 0 if not reported
	HasDate   bool  // this version of Claude Code has the end-date field at all
}

func (s authStatus) expired(now int64) bool { return s.ExpiresAt > 0 && now >= s.ExpiresAt }

// usable is false when there is no login, or its end date has passed.
func (s authStatus) usable(now int64) bool { return s.LoggedIn && !s.expired(now) }

// readAuthStatus asks Claude Code about its saved login. This starts no session.
// Claude Code may exit non-zero when signed out, so the JSON on stdout decides,
// not the exit code.
func readAuthStatus(ctx context.Context, claude string) (authStatus, error) {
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

func parseAuthStatus(out []byte, runErr error) (authStatus, error) {
	var s struct {
		LoggedIn *bool           `json:"loggedIn"`
		Method   string          `json:"authMethod"`
		Expires  json.RawMessage `json:"loginExpiresAt"`
	}
	if json.Unmarshal(out, &s) != nil || s.LoggedIn == nil {
		if runErr != nil {
			return authStatus{}, runErr
		}
		return authStatus{}, errors.New("unreadable auth status")
	}
	st := authStatus{LoggedIn: *s.LoggedIn, Method: s.Method, HasDate: len(s.Expires) > 0}
	var iso string
	if json.Unmarshal(s.Expires, &iso) == nil && iso != "" {
		if t, err := time.Parse(time.RFC3339, iso); err == nil {
			st.ExpiresAt = t.Unix()
		}
	}
	return st, nil
}

// SignInView is what the window shows about the sign-in.
type SignInView struct {
	// State is one of:
	//   unknown  Claude Code hasn't answered yet
	//   nodate   signed in, but no end date is reported
	//   ok       signed in, and the end is not close
	//   soon     inside the warning period
	//   anytime  inside the last three days, when it can stop at any moment
	//   overdue  the end date has passed, though it still seems to work
	//   out      signed out
	State    string `json:"state"`
	Earliest int64  `json:"earliest,omitempty"`
	Latest   int64  `json:"latest,omitempty"`
	Checked  int64  `json:"checked,omitempty"`
	HasDate  bool   `json:"hasDate"`
}

func buildSignInView(st authStatus, checked int64, signedOut bool, warnDays int, now int64) SignInView {
	v := SignInView{State: "unknown", Checked: checked, HasDate: st.HasDate}
	if signedOut {
		v.State = "out"
		return v
	}
	if checked == 0 || !st.LoggedIn {
		return v
	}
	if st.ExpiresAt == 0 {
		v.State = "nodate"
		return v
	}
	v.Latest = st.ExpiresAt
	v.Earliest = st.ExpiresAt - signInSlack
	switch {
	case now >= v.Latest:
		v.State = "overdue"
	case now >= v.Earliest:
		v.State = "anytime"
	case now >= v.Earliest-int64(warnDays)*oneDay:
		v.State = "soon"
	default:
		v.State = "ok"
	}
	return v
}

// signInAlertState remembers the last sign-in notification, across restarts.
type signInAlertState struct {
	Stage   string `json:"stage"`
	Expires int64  `json:"expires"`
	At      int64  `json:"at"`
}

// alertStage is like the view's state, with one extra step a day before the
// sign-in can first stop working. "" means there is nothing to say.
func alertStage(v SignInView, now int64) string {
	switch v.State {
	case "soon":
		if now >= v.Earliest-oneDay {
			return "day"
		}
		return "soon"
	case "anytime", "overdue", "out":
		return v.State
	}
	return ""
}

// nextSignInAlert decides whether to notify. Each stage is announced once;
// being signed out, or liable to be at any moment, is repeated daily, because a
// single notification is easy to miss.
func nextSignInAlert(prev signInAlertState, v SignInView, now int64) (stage string, next signInAlertState) {
	cur := alertStage(v, now)
	if cur == "" {
		if v.State == "unknown" {
			return "", prev // no answer isn't a renewal
		}
		return "", signInAlertState{}
	}
	renewed := prev.Expires != 0 && v.Latest != 0 && abs64(prev.Expires-v.Latest) > oneDay/2
	repeat := (cur == "anytime" || cur == "out") && now-prev.At >= oneDay
	if cur == prev.Stage && !renewed && !repeat {
		return "", prev
	}
	return cur, signInAlertState{Stage: cur, Expires: v.Latest, At: now}
}

func signInMessage(stage string, v SignInView, now int64, loc *time.Location) (title, body string) {
	first, last := time.Unix(v.Earliest, 0).In(loc), time.Unix(v.Latest, 0).In(loc)
	const again = "Open the monitor to sign in again."
	switch stage {
	case "soon":
		days := int((v.Earliest - now + oneDay/2) / oneDay)
		title = "Claude Code will sign out soon"
		if days >= 2 {
			title = "Claude Code could sign out in " + strconv.Itoa(days) + " days"
		}
		return title, "Its sign-in ends between " + first.Format("Mon, Jan 2") + " and " + last.Format("Mon, Jan 2") +
			". Using Claude Code doesn't extend it. " + again
	case "day":
		return "Claude Code could sign out within a day", "Its sign-in ends between " + first.Format("Mon, Jan 2 at 3:04 PM") +
			" and " + last.Format("Mon, Jan 2") + ". " + again
	case "anytime":
		return "Claude Code could sign out at any time", "Its sign-in ends by " + last.Format("Mon, Jan 2 at 3:04 PM") + ". " + again
	case "overdue":
		return "Claude Code's sign-in has reached its end date", "It could stop working at any moment. " + again
	default:
		return "Claude Code is signed out", "It won't work, and usage can't be checked, until you sign in. " + again
	}
}

func (a *App) signInView() SignInView {
	c := a.config()
	now := a.now().Unix()
	a.mu.RLock()
	defer a.mu.RUnlock()
	return buildSignInView(a.signIn, a.signInAt, a.signedOut, c.SignInWarnDays, now)
}

func (a *App) signInDue() bool {
	v := a.signInView()
	a.mu.RLock()
	last, in := a.signInAt, a.signIn.LoggedIn
	a.mu.RUnlock()
	every := int64(signInCheckNormal)
	switch {
	case v.State == "out":
		every = signInCheckOut
	case !in, alertStage(v, a.now().Unix()) != "":
		every = signInCheckSoon
	}
	return a.now().Unix()-last >= every
}

// checkSignIn asks Claude Code about its login on its own schedule. A sign-out
// is only declared once a usage check has failed too, so one odd answer can't
// raise a false alarm.
func (a *App) checkSignIn(ctx context.Context) {
	claude, err := a.findClaude()
	if err != nil {
		return // check() already reports a missing Claude Code
	}
	st, err := readAuthStatus(ctx, claude)
	now := a.now().Unix()
	a.mu.Lock()
	a.signInAt = now
	if err != nil {
		first := a.signInErr == ""
		a.signInErr = err.Error()
		a.mu.Unlock()
		if first {
			logf("sign-in check: %v", err)
		}
		return
	}
	a.signInErr = ""
	a.signIn = st
	wasOut := a.signedOut
	recheck := false
	switch {
	case !wasOut && !st.LoggedIn:
		a.outSeen++
		recheck = true
	case wasOut && st.usable(now):
		a.errStreak = 0 // signed in somewhere else: stop backing off
		recheck = true
	case wasOut:
		a.outSeen++
	}
	a.mu.Unlock()
	if recheck {
		a.check(ctx)
		return
	}
	a.invalidate()
	a.publishTray()
	a.fireSignInAlert()
}

func (a *App) fireSignInAlert() {
	c := a.config()
	v := a.signInView()
	now := a.now()
	a.mu.Lock()
	if v.State == "out" && a.outSeen < 2 {
		a.mu.Unlock()
		return // wait for a second look before saying so
	}
	stage, next := nextSignInAlert(a.signInAlert, v, now.Unix())
	if !c.AlertSignIn {
		stage, next = "", signInAlertState{} // turning it back on starts afresh
	}
	changed := next != a.signInAlert
	a.signInAlert = next
	a.mu.Unlock()
	if changed && !a.demo {
		_ = writeJSON(filepath.Join(a.dir, "signin-alert.json"), next)
	}
	if stage == "" {
		return
	}
	title, body := signInMessage(stage, v, now.Unix(), now.Location())
	if a.demo {
		title = "Demo: " + title
	}
	notify(title, body)
}
