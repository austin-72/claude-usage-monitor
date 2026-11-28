package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

// nopWriter stands in for Claude Code's stdin and records what was written.
type nopWriter struct {
	mu    sync.Mutex
	lines []string
}

func (w *nopWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, string(p))
	return len(p), nil
}
func (w *nopWriter) Close() error { return nil }

type chatHarness struct {
	t      *testing.T
	m      *ChatManager
	c      *Chat
	p      *chatProc
	in     *nopWriter
	events []map[string]any
}

func newChatHarness(t *testing.T) *chatHarness {
	h := &chatHarness{t: t, in: &nopWriter{}}
	t.Setenv("CUM_DATA_DIR", t.TempDir())
	h.m = newChatManager(t.TempDir(), func(kind string, data any) {
		if d, ok := data.(map[string]any); ok {
			h.events = append(h.events, d)
		}
	}, func() (string, error) { return "claude", nil }, nil)
	h.c = &Chat{ID: "c1", Cwd: t.TempDir()}
	h.m.chats[h.c.ID] = h.c
	// A running Claude Code with matching options, so no real process starts.
	h.p = &chatProc{stdin: h.in, opts: h.c.optionKey(), tools: map[string]string{}, stderr: &tailBuffer{max: 100}}
	h.m.procs[h.c.ID] = h.p
	return h
}

func (h *chatHarness) send(text, mode string) {
	h.t.Helper()
	if err := h.m.Send(h.c.ID, text, mode); err != nil {
		h.t.Fatal(err)
	}
}

// feed delivers a line of Claude Code output, as captured from the real CLI.
func (h *chatHarness) feed(line string) {
	h.t.Helper()
	var s streamLine
	if err := json.Unmarshal([]byte(line), &s); err != nil {
		h.t.Fatal(err)
	}
	h.m.handle(h.c.ID, h.p, &s)
}

func (h *chatHarness) echo(text string) {
	b, _ := json.Marshal(text)
	h.feed(`{"type":"user","isReplay":true,"message":{"role":"user","content":[{"type":"text","text":` + string(b) + `}]}}`)
}

func (h *chatHarness) result() {
	h.feed(`{"type":"result","subtype":"success","num_turns":1,"result":"ok"}`)
}

func (h *chatHarness) text(s string) {
	b, _ := json.Marshal(s)
	h.feed(`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"text"}}}`)
	h.feed(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":` + string(b) + `}}}`)
	h.feed(`{"type":"stream_event","event":{"type":"content_block_stop"}}`)
}

func (h *chatHarness) transcript() string {
	var parts []string
	for _, m := range h.c.Messages {
		parts = append(parts, m.Role+":"+m.Text)
	}
	return strings.Join(parts, " | ")
}

func (h *chatHarness) written() int {
	h.in.mu.Lock()
	defer h.in.mu.Unlock()
	return len(h.in.lines)
}

func (h *chatHarness) busy() bool { return h.m.procs[h.c.ID].busy }

// Claude Code had a tool step left, so it read the steering message mid-turn
// and answered both in one result.
func TestChatSteerReadMidTurn(t *testing.T) {
	h := newChatHarness(t)
	h.send("run ping", "")
	h.echo("run ping")
	h.send("add BANANA", "steer")
	if h.written() != 2 {
		t.Fatalf("steer not sent straight away: %d writes", h.written())
	}
	if strings.Contains(h.transcript(), "BANANA") {
		t.Fatal("steering message shown before Claude read it")
	}
	h.echo("add BANANA")
	h.text("DONE BANANA")
	h.result()
	if got, want := h.transcript(), "user:run ping | user:add BANANA | assistant:DONE BANANA"; got != want {
		t.Errorf("transcript %q, want %q", got, want)
	}
	if h.busy() {
		t.Error("still busy after the only result")
	}
}

// No tool step was left, so Claude Code answered the steering message in a
// second turn. The chat must stay busy between the two results.
func TestChatSteerAnsweredInOwnTurn(t *testing.T) {
	h := newChatHarness(t)
	h.send("write a story", "")
	h.send("say BANANA", "steer")
	h.echo("write a story")
	h.text("Once upon a time")
	h.result()
	if !h.busy() {
		t.Fatal("went idle while the steering message was still unanswered")
	}
	h.echo("say BANANA")
	h.text("BANANA")
	h.result()
	if h.busy() {
		t.Error("still busy after both results")
	}
	if got, want := h.transcript(), "user:write a story | assistant:Once upon a time | user:say BANANA | assistant:BANANA"; got != want {
		t.Errorf("transcript %q, want %q", got, want)
	}
}

// Local commands such as /cost are answered without an echo.
func TestChatLocalCommandWithoutEcho(t *testing.T) {
	h := newChatHarness(t)
	h.send("/cost", "")
	h.feed(`{"type":"result","subtype":"success","num_turns":0,"result":"You are using your subscription"}`)
	if h.busy() {
		t.Error("stuck busy after a local command")
	}
}

// Queued messages wait in the app and go out one at a time as replies end.
func TestChatQueueSendsAfterReply(t *testing.T) {
	h := newChatHarness(t)
	h.send("first", "")
	h.echo("first")
	h.send("second", "queue")
	h.send("third", "queue")
	if h.written() != 1 {
		t.Fatalf("queued message reached Claude Code early: %d writes", h.written())
	}
	h.result()
	if h.written() != 2 || !h.busy() {
		t.Fatalf("after first reply: %d writes, busy %v", h.written(), h.busy())
	}
	h.echo("second")
	h.result()
	h.echo("third")
	h.result()
	if h.written() != 3 || h.busy() {
		t.Fatalf("after all replies: %d writes, busy %v", h.written(), h.busy())
	}
	if got, want := h.transcript(), "user:first | assistant:ok | user:second | assistant:ok | user:third | assistant:ok"; got != want {
		t.Errorf("transcript %q, want %q", got, want)
	}
}

// Send now turns a queued message into steering; removing one drops it.
func TestChatQueuedSendNowAndRemove(t *testing.T) {
	h := newChatHarness(t)
	h.send("first", "")
	h.send("a", "queue")
	h.send("b", "queue")
	q := h.m.queued[h.c.ID]
	h.m.Unqueue(h.c.ID, q[1].ID)
	if err := h.m.SendQueued(h.c.ID, q[0].ID); err != nil {
		t.Fatal(err)
	}
	if h.written() != 2 || len(h.m.queued[h.c.ID]) != 0 {
		t.Fatalf("%d writes, %d still queued", h.written(), len(h.m.queued[h.c.ID]))
	}
	_, waiting := h.m.queueLists(h.c.ID)
	if len(waiting) != 1 || waiting[0].Text != "a" {
		t.Errorf("waiting %+v", waiting)
	}
}

// Stop hands queued messages back to the input box instead of running them.
func TestChatStopRestoresQueue(t *testing.T) {
	h := newChatHarness(t)
	h.send("first", "")
	h.send("later one", "queue")
	h.send("later two", "queue")
	if err := h.m.Stop(h.c.ID); err != nil {
		t.Fatal(err)
	}
	var restored string
	for _, e := range h.events {
		if e["ev"] == "restore" {
			restored = e["text"].(string)
		}
	}
	if restored != "later one\n\nlater two" {
		t.Errorf("restored %q", restored)
	}
	h.feed(`{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":1}`)
	if h.busy() || h.written() != 2 { // first message, then the interrupt
		t.Errorf("after stop: busy %v, %d writes", h.busy(), h.written())
	}
}
