package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// TokenEvent is one model response recorded in Claude Code's local transcripts.
// Only counts, model and project are kept; message content is never read into
// memory beyond parsing the line, and nothing leaves this PC.
type TokenEvent struct {
	T       int64
	Model   string
	Project string
	Session string
	In      int64
	Out     int64
	CW      int64
	CR      int64
}

// Weight approximates how much a response draws on a plan limit: output costs
// more than input, cache reads very little, and bigger models more per token.
// It only shapes estimates such as "share by model"; the percentages shown as
// measured always come from Claude Code itself.
func (e TokenEvent) Weight() float64 {
	return modelWeight(e.Model) * (float64(e.In) + 5*float64(e.Out) + 1.25*float64(e.CW) + 0.1*float64(e.CR))
}

func (e TokenEvent) Tokens() int64 { return e.In + e.Out + e.CW + e.CR }

func modelWeight(m string) float64 {
	m = strings.ToLower(m)
	switch {
	case strings.Contains(m, "haiku"):
		return 1
	case strings.Contains(m, "sonnet"):
		return 3
	case strings.Contains(m, "fable"), strings.Contains(m, "mythos"):
		return 10
	default: // opus and anything new
		return 5
	}
}

type fileCursor struct {
	offset int64
	size   int64
	mtime  int64
}

// TranscriptIndex reads ~/.claude/projects incrementally.
type TranscriptIndex struct {
	mu      sync.RWMutex
	root    string
	maxAge  time.Duration
	cursors map[string]*fileCursor
	byKey   map[string]int
	events  []TokenEvent
	cwds    map[string]int64
	lastMod int64
	onScan  func() // lets a test stand in for a slow read
}

func newTranscriptIndex(root string) *TranscriptIndex {
	return &TranscriptIndex{
		root:    root,
		maxAge:  8 * 7 * 24 * time.Hour,
		cursors: map[string]*fileCursor{},
		byKey:   map[string]int{},
		cwds:    map[string]int64{},
	}
}

// Scan picks up whatever has been written since the last scan.
func (x *TranscriptIndex) Scan(now time.Time) {
	if x.onScan != nil {
		x.onScan()
	}
	cutoff := now.Add(-x.maxAge).Unix()
	var todo []string
	_ = filepath.WalkDir(x.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		mod := info.ModTime().Unix()
		if mod < cutoff {
			return nil
		}
		x.mu.Lock()
		if mod > x.lastMod {
			x.lastMod = mod
		}
		c := x.cursors[p]
		if c == nil {
			c = &fileCursor{}
			x.cursors[p] = c
		}
		changed := c.size != info.Size() || c.mtime != mod
		c.size, c.mtime = info.Size(), mod
		x.mu.Unlock()
		if changed {
			todo = append(todo, p)
		}
		return nil
	})
	for _, p := range todo {
		x.readFile(p, cutoff)
	}
}

type transcriptLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	RequestID string `json:"requestId"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			In  int64 `json:"input_tokens"`
			Out int64 `json:"output_tokens"`
			CW  int64 `json:"cache_creation_input_tokens"`
			CR  int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

func (x *TranscriptIndex) readFile(path string, cutoff int64) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	x.mu.RLock()
	start := x.cursors[path].offset
	x.mu.RUnlock()
	if info, err := f.Stat(); err == nil && info.Size() < start {
		start = 0 // file was rewritten
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return
	}
	br := bufio.NewReaderSize(f, 512*1024)
	offset := start
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			break // an unfinished last line is picked up on the next scan
		}
		offset += int64(len(line))
		x.parseLine(line, cutoff)
	}
	x.mu.Lock()
	x.cursors[path].offset = offset
	x.mu.Unlock()
}

var (
	markUsage     = []byte(`"usage"`)
	markAssistant = []byte(`"assistant"`)
)

func (x *TranscriptIndex) parseLine(line []byte, cutoff int64) {
	if !bytes.Contains(line, markUsage) || !bytes.Contains(line, markAssistant) {
		return
	}
	var l transcriptLine
	if json.Unmarshal(line, &l) != nil || l.Type != "assistant" || l.Message.Usage == nil {
		return
	}
	if l.Message.Model == "" || strings.HasPrefix(l.Message.Model, "<") {
		return
	}
	ts, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil || ts.Unix() < cutoff {
		return
	}
	u := l.Message.Usage
	if u.In+u.Out+u.CW+u.CR == 0 {
		return
	}
	e := TokenEvent{T: ts.Unix(), Model: l.Message.Model, Project: l.Cwd, Session: l.SessionID,
		In: u.In, Out: u.Out, CW: u.CW, CR: u.CR}
	// A single response is written across several lines; keep one event per
	// response, holding its largest counts.
	key := l.Message.ID + "|" + l.RequestID
	x.mu.Lock()
	defer x.mu.Unlock()
	if l.Cwd != "" && e.T > x.cwds[l.Cwd] {
		x.cwds[l.Cwd] = e.T
	}
	if l.Message.ID != "" {
		if i, ok := x.byKey[key]; ok {
			p := &x.events[i]
			p.In, p.Out = max(p.In, e.In), max(p.Out, e.Out)
			p.CW, p.CR = max(p.CW, e.CW), max(p.CR, e.CR)
			return
		}
		x.byKey[key] = len(x.events)
	}
	x.events = append(x.events, e)
}

func (x *TranscriptIndex) Events() []TokenEvent {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return append([]TokenEvent(nil), x.events...)
}

// LastActivity is when any transcript last changed: a sign Claude Code is in use.
func (x *TranscriptIndex) LastActivity() int64 {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.lastMod
}

// RecentProjects lists folders Claude Code has worked in, most recent first.
func (x *TranscriptIndex) RecentProjects(n int) []string {
	x.mu.RLock()
	type kv struct {
		p string
		t int64
	}
	all := make([]kv, 0, len(x.cwds))
	for p, t := range x.cwds {
		all = append(all, kv{p, t})
	}
	x.mu.RUnlock()
	sort.Slice(all, func(i, j int) bool { return all[i].t > all[j].t })
	var out []string
	for _, v := range all {
		if info, err := os.Stat(v.p); err == nil && info.IsDir() {
			out = append(out, v.p)
			if len(out) == n {
				break
			}
		}
	}
	return out
}
