//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
)

// This file exists so the whole app can be built and tested away from Windows.
// It serves the interface and records what it would have done natively.

var uiDone = make(chan struct{})
var uiOnce sync.Once

func hideWindow(cmd *exec.Cmd) {}

// showConsole runs the child in this terminal so its prompts are visible.
func showConsole(cmd *exec.Cmd) {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
}

func killTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func runUI(a *App, url string, tray bool) {
	fmt.Println(url)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	select {
	case <-c:
	case <-uiDone:
	}
}

func record(s string) {
	f, err := os.OpenFile(filepath.Join(dataDir(), "ui-actions.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		defer f.Close()
		fmt.Fprintln(f, s)
	}
}

func uiShow()                { record("show") }
func uiQuit()                { uiOnce.Do(func() { close(uiDone) }) }
func uiSetCompact(on bool)   { record(fmt.Sprintf("compact %v", on)) }
func uiSetTopmost(on bool)   { record(fmt.Sprintf("topmost %v", on)) }
func uiSetMinToTray(on bool) { record(fmt.Sprintf("mintotray %v", on)) }
func uiHide()                { record("hide") }
func notify(title, b string) { record("notify " + title + " | " + b) }
func openExternal(u string)  { record("open " + u) }
func reveal(p string)        { record("reveal " + p) }

func setTrayStatus(pct int, status, tip string) {
	record(fmt.Sprintf("tray %d %s %s", pct, status, tip))
}

var fakeAutostart bool

func autostartEnabled() bool     { return fakeAutostart }
func setAutostart(on bool) error { fakeAutostart = on; return nil }
func fatal(err error)            { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
