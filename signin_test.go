package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAuthStatus(t *testing.T) {
	exit1 := errors.New("exit status 1")
	end := time.Date(2027, 2, 18, 15, 10, 30, 0, time.UTC).Unix()
	cases := []struct {
		out     string
		runErr  error
		want    authStatus
		wantErr bool
	}{
		// The shape Claude Code 2.1.358 uses.
		{`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","loginExpiresAt":"2027-02-18T15:10:30.250Z"}`, nil,
			authStatus{LoggedIn: true, Method: "claude.ai", ExpiresAt: end, HasDate: true}, false},
		{`{"loggedIn":true,"authMethod":"oauth_token","loginExpiresAt":null}`, nil, authStatus{LoggedIn: true, Method: "oauth_token", HasDate: true}, false},
		{`{"loggedIn":true,"authMethod":"claude.ai"}`, nil, authStatus{LoggedIn: true, Method: "claude.ai"}, false}, // before 2.1.318
		{`{"loggedIn":false,"authMethod":"none","loginExpiresAt":null}`, exit1, authStatus{Method: "none", HasDate: true}, false},
		{`{"authMethod":"none"}`, nil, authStatus{}, true}, // no answer is not "signed out"
		{``, exit1, authStatus{}, true},
	}
	for _, c := range cases {
		got, err := parseAuthStatus([]byte(c.out), c.runErr)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%q: got %+v, %v", c.out, got, err)
		}
	}
}

func TestSignInAlertsOverAWholeSignIn(t *testing.T) {
	loc := chicago(t)
	end := time.Date(2027, 2, 18, 9, 10, 30, 0, loc)
	st := authStatus{LoggedIn: true, ExpiresAt: end.Unix(), HasDate: true}
	var got []string
	var prev signInAlertState
	// Checked every 30 minutes from three weeks out until a day after the end.
	for now := end.AddDate(0, 0, -21); now.Before(end.AddDate(0, 0, 1)); now = now.Add(30 * time.Minute) {
		v := buildSignInView(st, 1, false, 7, now.Unix())
		stage, next := nextSignInAlert(prev, v, now.Unix())
		prev = next
		if stage != "" {
			got = append(got, now.Format("Jan 2 ")+stage)
		}
	}
	want := "Feb 8 soon, Feb 14 day, Feb 15 anytime, Feb 16 anytime, Feb 17 anytime, Feb 18 overdue"
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

func TestSignInAlertRules(t *testing.T) {
	now := int64(1_800_000_000)
	in := func(days float64) SignInView { // days until the reported end
		return buildSignInView(authStatus{LoggedIn: true, HasDate: true, ExpiresAt: now + int64(days*oneDay)}, 1, false, 7, now)
	}
	out := buildSignInView(authStatus{HasDate: true}, 1, true, 7, now)
	for _, c := range []struct {
		v    SignInView
		want string
	}{{in(24), "ok"}, {in(9.9), "soon"}, {in(3.1), "soon"}, {in(2.9), "anytime"}, {in(-0.1), "overdue"}, {out, "out"},
		{buildSignInView(authStatus{LoggedIn: true}, 1, false, 7, now), "nodate"},
		{buildSignInView(authStatus{}, 0, false, 7, now), "unknown"}} {
		if c.v.State != c.want {
			t.Errorf("state %s, want %s", c.v.State, c.want)
		}
	}

	// Coming back after days switched off gives one alert, not one per stage missed.
	stage, st := nextSignInAlert(signInAlertState{}, in(1), now)
	if stage != "anytime" {
		t.Errorf("first look: %q", stage)
	}
	if stage, _ = nextSignInAlert(st, in(1), now+3600); stage != "" {
		t.Errorf("repeated within a day: %q", stage)
	}
	// Renewed while the app was off, and now close to the end of the new sign-in.
	old := signInAlertState{Stage: "soon", Expires: now - 20*oneDay, At: now - 25*oneDay}
	if stage, _ = nextSignInAlert(old, in(9), now); stage != "soon" {
		t.Errorf("a renewed sign-in should be announced afresh, got %q", stage)
	}
	// Signing in again clears it; an unanswered check doesn't.
	if _, n := nextSignInAlert(st, in(30), now); n != (signInAlertState{}) {
		t.Errorf("not cleared: %+v", n)
	}
	if _, n := nextSignInAlert(st, buildSignInView(authStatus{}, 0, false, 7, now), now); n != st {
		t.Errorf("cleared by no answer: %+v", n)
	}
	// Signed out: at once, then daily.
	stage, st = nextSignInAlert(st, out, now)
	again, _ := nextSignInAlert(st, out, now+oneDay)
	if stage != "out" || again != "out" {
		t.Errorf("signed out: %q then %q", stage, again)
	}
}

// Windows cuts notifications at 63 and 255 characters.
func TestSignInMessagesFit(t *testing.T) {
	loc := chicago(t)
	now := time.Date(2027, 2, 8, 9, 30, 0, 0, loc)
	end := time.Date(2027, 2, 18, 9, 10, 30, 0, loc).Unix()
	v := SignInView{Earliest: end - signInSlack, Latest: end}
	for _, s := range []string{"soon", "day", "anytime", "overdue", "out"} {
		title, body := signInMessage(s, v, now.Unix(), loc)
		t.Logf("%-8s %s | %s", s, title, body)
		if len(title) > 63 || len(body) > 255 {
			t.Errorf("%s: title %d, body %d", s, len(title), len(body))
		}
	}
	if title, _ := signInMessage("soon", v, now.Unix(), loc); title != "Claude Code could sign out in 7 days" {
		t.Error(title)
	}
}

// Runs the app's own checks against a stand-in Claude Code as it goes from
// signed in, to signed out, to signed in again elsewhere.
func TestSignOutIsNoticedAndClears(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CUM_DATA_DIR", dir)
	abs, _ := filepath.Abs("testing/fake_claude.py")
	t.Setenv("CUM_CLAUDE", abs)
	a, err := newApp("")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	notes := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "ui-actions.log"))
		return strings.Count(string(b), "notify Claude Code is signed out")
	}
	t.Setenv("FAKE_CLAUDE_MODE", "ok")
	t.Setenv("FAKE_LOGIN_DAYS", "24")
	a.check(ctx)
	a.checkSignIn(ctx)
	if v := a.signInView(); v.State != "ok" || notes() != 0 {
		t.Fatalf("signed in: %+v, %d notes", v, notes())
	}
	t.Setenv("FAKE_CLAUDE_MODE", "signedout")
	a.checkSignIn(ctx) // finds no login, and confirms it with a usage check
	if v := a.signInView(); v.State != "out" || notes() != 1 {
		t.Fatalf("signed out: %+v, %d notes", v, notes())
	}
	a.checkSignIn(ctx)
	a.check(ctx)
	if notes() != 1 {
		t.Fatalf("told %d times", notes())
	}
	t.Setenv("FAKE_CLAUDE_MODE", "ok")
	a.checkSignIn(ctx)
	if v := a.signInView(); v.State != "ok" || a.checkErr != "" || a.errStreak != 0 {
		t.Fatalf("back in: %+v err %q streak %d", v, a.checkErr, a.errStreak)
	}

	// One odd "signed out" answer while usage still reads fine raises no alarm.
	t.Setenv("FAKE_CLAUDE_MODE", "odd")
	a.checkSignIn(ctx)
	a.checkSignIn(ctx)
	if v := a.signInView(); v.State == "out" || notes() != 1 {
		t.Fatalf("false alarm: %+v, %d notes", v, notes())
	}

	// Past the end date and unable to read a plan: the login has ended, whatever it says.
	t.Setenv("FAKE_CLAUDE_MODE", "ended")
	t.Setenv("FAKE_LOGIN_DAYS", "-0.5")
	a.check(ctx)
	if v := a.signInView(); v.State != "out" {
		t.Fatalf("ended: %+v", v)
	}
	// Turned off in Settings, it says nothing.
	c := a.config()
	c.AlertSignIn = false
	_ = a.setConfig(c)
	n := notes()
	a.checkSignIn(ctx)
	a.checkSignIn(ctx)
	if notes() != n {
		t.Fatal("notified while turned off")
	}
}

// A long history must not hold up the first checks.
func TestFirstChecksDontWaitForHistory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CUM_DATA_DIR", dir)
	abs, _ := filepath.Abs("testing/fake_claude.py")
	t.Setenv("CUM_CLAUDE", abs)
	t.Setenv("FAKE_CLAUDE_MODE", "ok")
	a, err := newApp("")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	a.index.onScan = func() { <-release }
	a.index.root = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.loop(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for (a.signInView().State != "ok" || a.samples.Latest() == nil) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if a.signInView().State != "ok" || a.samples.Latest() == nil || a.isIndexed() {
		t.Errorf("sign-in %q, reading %v, indexed %v", a.signInView().State, a.samples.Latest(), a.isIndexed())
	}
	close(release)
	for !a.isIndexed() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !a.isIndexed() {
		t.Error("history was never read")
	}
}
