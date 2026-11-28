package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ChatMsg is one rendered entry in a conversation.
type ChatMsg struct {
	ID      string `json:"id"`
	Role    string `json:"role"` // user, assistant, tool, notice, error
	Text    string `json:"text,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Summary string `json:"summary,omitempty"`
	Output  string `json:"output,omitempty"`
	IsError bool   `json:"isError,omitempty"`
	T       int64  `json:"t"`
}

// Chat is one conversation. SessionID is Claude Code's own session, which lets
// the conversation pick up again with --resume.
type Chat struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	SessionID  string    `json:"sessionId,omitempty"`
	Cwd        string    `json:"cwd"`
	Model      string    `json:"model,omitempty"`
	Effort     string    `json:"effort,omitempty"`
	Permission string    `json:"permission,omitempty"`
	Created    int64     `json:"created"`
	Updated    int64     `json:"updated"`
	Tokens     int64     `json:"tokens"`
	Messages   []ChatMsg `json:"messages"`
}

type ChatMeta struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Updated int64  `json:"updated"`
	Cwd     string `json:"cwd"`
}

type pendingPerm struct {
	RequestID string          `json:"requestId"`
	Tool      string          `json:"tool"`
	Input     json.RawMessage `json:"input"`
	Desc      string          `json:"description,omitempty"`
	Path      string          `json:"path,omitempty"`
	CanAlways bool            `json:"canAlways"`
	suggest   json.RawMessage
}

type chatProc struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex
	busy    bool // true while any message handed to Claude Code is unanswered
	opts    string
	stopped bool
	current string // id of the assistant message being streamed
	turnHas bool   // this turn produced visible text
	tools   map[string]string
	stderr  *tailBuffer
	lastUse time.Time
	// sent holds messages handed to Claude Code that haven't been answered yet,
	// oldest first. Claude Code reads a message sent mid-reply at its next step,
	// or answers it in a turn of its own if no step is left.
	sent []*sentMsg
}

type sentMsg struct {
	msg   ChatMsg
	read  bool // Claude Code echoed it back: it is in the conversation now
	shown bool // it is in the transcript
}

// ChatManager runs Claude Code conversations through its documented stream mode.
type ChatManager struct {
	mu      sync.Mutex
	dir     string
	chats   map[string]*Chat
	procs   map[string]*chatProc
	pending map[string]*pendingPerm
	queued  map[string][]ChatMsg // per chat: held here, sent when the reply ends
	emit    func(kind string, data any)
	claude  func() (string, error)
	onTurn  func()
}

func newChatManager(dir string, emit func(string, any), claude func() (string, error), onTurn func()) *ChatManager {
	m := &ChatManager{dir: dir, chats: map[string]*Chat{}, procs: map[string]*chatProc{},
		pending: map[string]*pendingPerm{}, queued: map[string][]ChatMsg{}, emit: emit, claude: claude, onTurn: onTurn}
	_ = os.MkdirAll(dir, 0o700)
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, p := range files {
		var c Chat
		if readJSON(p, &c) == nil && c.ID != "" {
			cc := c
			m.chats[c.ID] = &cc
		}
	}
	go m.reapLoop()
	return m
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *ChatManager) List() []ChatMeta {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ChatMeta, 0, len(m.chats))
	for _, c := range m.chats {
		if len(c.Messages) > 0 {
			out = append(out, ChatMeta{c.ID, c.Title, c.Updated, c.Cwd})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated > out[j].Updated })
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

type ChatView struct {
	Chat    *Chat          `json:"chat"`
	Busy    bool           `json:"busy"`
	Pending []*pendingPerm `json:"pending"`
	Queued  []ChatMsg      `json:"queued"`
	Waiting []ChatMsg      `json:"waiting"`
}

func (m *ChatManager) View(id string) (*ChatView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil {
		return nil, errors.New("that conversation no longer exists")
	}
	v := &ChatView{Chat: c, Pending: []*pendingPerm{}}
	v.Queued, v.Waiting = m.queueLists(id)
	if p := m.procs[id]; p != nil {
		v.Busy = p.busy
	}
	for key, pp := range m.pending {
		if strings.HasPrefix(key, id+"/") {
			v.Pending = append(v.Pending, pp)
		}
	}
	return v, nil
}

func (m *ChatManager) New(cwd, model, effort, permission string) (*Chat, error) {
	if cwd == "" {
		cwd, _ = os.UserHomeDir()
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("the folder %s doesn't exist", cwd)
	}
	now := time.Now().Unix()
	c := &Chat{ID: newID(), Title: "New chat", Cwd: cwd, Model: model, Effort: effort,
		Permission: permission, Created: now, Updated: now, Messages: []ChatMsg{}}
	m.mu.Lock()
	m.chats[c.ID] = c
	m.mu.Unlock()
	return c, nil
}

// SetOptions changes settings for the next message; a running process is
// restarted with --resume so the conversation carries on.
func (m *ChatManager) SetOptions(id, cwd, model, effort, permission string) error {
	m.mu.Lock()
	c := m.chats[id]
	if c == nil {
		m.mu.Unlock()
		return errors.New("that conversation no longer exists")
	}
	if cwd != "" {
		if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
			m.mu.Unlock()
			return fmt.Errorf("the folder %s doesn't exist", cwd)
		}
		if cwd != c.Cwd && c.SessionID != "" {
			m.mu.Unlock()
			return errors.New("start a new chat to work in a different folder")
		}
		c.Cwd = cwd
	}
	c.Model, c.Effort, c.Permission = model, effort, permission
	m.save(c)
	m.mu.Unlock()
	return nil
}

func (c *Chat) optionKey() string {
	return strings.Join([]string{c.Cwd, c.Model, c.Effort, c.Permission}, "\x00")
}

func chatArgs(c *Chat) []string {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--include-partial-messages", "--replay-user-messages", "--permission-prompt-tool", "stdio"}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	if c.Effort != "" {
		args = append(args, "--effort", c.Effort)
	}
	switch c.Permission {
	case "acceptEdits", "plan":
		args = append(args, "--permission-mode", c.Permission)
	case "bypassPermissions":
		args = append(args, "--dangerously-skip-permissions")
	}
	if c.SessionID != "" {
		args = append(args, "--resume", c.SessionID)
	}
	return args
}

// ensureProc returns a running Claude Code for this chat. Caller holds m.mu.
func (m *ChatManager) ensureProc(c *Chat) (*chatProc, error) {
	if p := m.procs[c.ID]; p != nil {
		if p.opts == c.optionKey() {
			return p, nil
		}
		if p.busy {
			return nil, errors.New("wait for the current reply to finish before changing settings")
		}
		p.stopped = true
		p.stdin.Close()
		killTree(p.cmd)
		delete(m.procs, c.ID)
	}
	claude, err := m.claude()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(claude, chatArgs(c)...)
	cmd.Dir = c.Cwd
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &chatProc{cmd: cmd, stdin: stdin, opts: c.optionKey(), tools: map[string]string{},
		stderr: &tailBuffer{max: 2000}, lastUse: time.Now()}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	m.procs[c.ID] = p
	go m.readLoop(c.ID, p, stdout)
	return p, nil
}

func (p *chatProc) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(append(b, '\n'))
	return err
}

// Send delivers a message. This is the only part of the app that uses plan usage.
// While Claude is replying, mode "queue" holds the message until the reply
// ends; anything else steers: Claude Code gets it now and reads it at its
// next step.
func (m *ChatManager) Send(id, text, mode string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("type a message first")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil {
		return errors.New("that conversation no longer exists")
	}
	if p := m.procs[id]; p != nil && p.busy {
		if mode == "queue" {
			m.queued[id] = append(m.queued[id], ChatMsg{ID: newID(), Role: "user", Text: text, T: time.Now().Unix()})
			m.emitQueue(id)
			return nil
		}
		return m.sendLocked(id, c, p, text, true)
	}
	p, err := m.ensureProc(c)
	if err != nil {
		return err
	}
	return m.sendLocked(id, c, p, text, false)
}

// sendLocked writes one message to Claude Code. A steering message stays out
// of the transcript until Claude Code reads it, so it lands where Claude
// actually saw it. Caller holds m.mu.
func (m *ChatManager) sendLocked(id string, c *Chat, p *chatProc, text string, steer bool) error {
	msg := ChatMsg{ID: newID(), Role: "user", Text: text, T: time.Now().Unix()}
	e := &sentMsg{msg: msg, shown: !steer}
	if !steer {
		if len(c.Messages) == 0 {
			c.Title = titleFrom(text)
		}
		c.Messages = append(c.Messages, msg)
		c.Updated = msg.T
		p.current = ""
		p.turnHas = false
		m.save(c)
		m.emit("chat", map[string]any{"chat": id, "ev": "message", "message": msg})
	}
	wasBusy := p.busy
	p.sent = append(p.sent, e)
	p.busy = true
	p.lastUse = time.Now()
	if !wasBusy {
		m.emit("chat", map[string]any{"chat": id, "ev": "busy", "busy": true})
	}
	err := p.writeJSON(map[string]any{
		"type": "user", "session_id": c.SessionID, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": text}}},
	})
	if err != nil {
		p.sent = p.sent[:len(p.sent)-1]
		p.busy = len(p.sent) > 0
		if !p.busy {
			m.emit("chat", map[string]any{"chat": id, "ev": "busy", "busy": false})
		}
		m.emitQueue(id)
		return fmt.Errorf("couldn't reach Claude Code: %w", err)
	}
	m.emitQueue(id)
	return nil
}

// SendQueued sends a queued message right away, as steering if Claude is
// still replying.
func (m *ChatManager) SendQueued(id, msgID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil {
		return errors.New("that conversation no longer exists")
	}
	q := m.queued[id]
	for i, qm := range q {
		if qm.ID != msgID {
			continue
		}
		m.queued[id] = append(q[:i:i], q[i+1:]...)
		if p := m.procs[id]; p != nil && p.busy {
			return m.sendLocked(id, c, p, qm.Text, true)
		}
		p, err := m.ensureProc(c)
		if err != nil {
			m.queued[id] = append(m.queued[id][:i:i], append([]ChatMsg{qm}, m.queued[id][i:]...)...)
			m.emitQueue(id)
			return err
		}
		return m.sendLocked(id, c, p, qm.Text, false)
	}
	return nil // already sent or removed
}

// Unqueue drops a queued message before it is sent.
func (m *ChatManager) Unqueue(id, msgID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.queued[id]
	for i, qm := range q {
		if qm.ID == msgID {
			m.queued[id] = append(q[:i:i], q[i+1:]...)
			m.emitQueue(id)
			return
		}
	}
}

// queueLists returns the held messages and the steering messages Claude Code
// hasn't read yet. Caller holds m.mu.
func (m *ChatManager) queueLists(id string) (queued, waiting []ChatMsg) {
	queued = append([]ChatMsg{}, m.queued[id]...)
	waiting = []ChatMsg{}
	if p := m.procs[id]; p != nil {
		for _, e := range p.sent {
			if !e.shown {
				waiting = append(waiting, e.msg)
			}
		}
	}
	return queued, waiting
}

func (m *ChatManager) emitQueue(id string) {
	q, w := m.queueLists(id)
	m.emit("chat", map[string]any{"chat": id, "ev": "queue", "queued": q, "waiting": w})
}

// restoreQueue hands held messages back to the input box, so nothing runs
// that the user didn't see coming. Caller holds m.mu.
func (m *ChatManager) restoreQueue(id string, extra []ChatMsg) {
	all := append(extra, m.queued[id]...)
	delete(m.queued, id)
	if len(all) == 0 {
		return
	}
	texts := make([]string, len(all))
	for i, qm := range all {
		texts[i] = qm.Text
	}
	m.emit("chat", map[string]any{"chat": id, "ev": "restore", "text": strings.Join(texts, "\n\n")})
	m.emitQueue(id)
}

// markRead records that Claude Code took in the oldest unread message.
// Caller holds m.mu.
func (m *ChatManager) markRead(id string, c *Chat, p *chatProc) {
	for _, e := range p.sent {
		if e.read {
			continue
		}
		e.read = true
		m.showSent(id, c, p, e)
		return
	}
}

// showSent puts a steering message into the transcript. Caller holds m.mu.
func (m *ChatManager) showSent(id string, c *Chat, p *chatProc, e *sentMsg) {
	if e.shown {
		return
	}
	e.shown = true
	p.current = ""
	m.addMsg(id, c, e.msg)
	m.save(c)
	m.emitQueue(id)
}

func titleFrom(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:57]) + "..."
	}
	return s
}

// Stop interrupts the reply in progress.
func (m *ChatManager) Stop(id string) error {
	m.mu.Lock()
	p := m.procs[id]
	m.restoreQueue(id, nil)
	m.mu.Unlock()
	if p == nil {
		return nil
	}
	return p.writeJSON(map[string]any{
		"type": "control_request", "request_id": "stop-" + newID(),
		"request": map[string]any{"subtype": "interrupt"},
	})
}

// Answer resolves a permission prompt. decision is allow, always or deny.
// answers is set when Claude asked the user a question.
func (m *ChatManager) Answer(id, requestID, decision string, answers map[string]string) error {
	m.mu.Lock()
	key := id + "/" + requestID
	pp := m.pending[key]
	p := m.procs[id]
	delete(m.pending, key)
	m.mu.Unlock()
	if pp == nil || p == nil {
		return errors.New("that request is no longer waiting")
	}
	var resp map[string]any
	switch decision {
	case "allow", "always":
		var input map[string]any
		_ = json.Unmarshal(pp.Input, &input)
		if input == nil {
			input = map[string]any{}
		}
		if answers != nil {
			input["answers"] = answers
		}
		resp = map[string]any{"behavior": "allow", "updatedInput": input}
		if decision == "always" {
			if u := sessionRules(pp.suggest); len(u) > 0 {
				resp["updatedPermissions"] = u
			}
		}
	default:
		resp = map[string]any{"behavior": "deny", "message": "The user declined this."}
	}
	m.emit("chat", map[string]any{"chat": id, "ev": "permission-done", "requestId": requestID})
	return p.writeJSON(map[string]any{
		"type":     "control_response",
		"response": map[string]any{"subtype": "success", "request_id": requestID, "response": resp},
	})
}

// sessionRules keeps Claude Code's suggested allow rules, limited to this chat,
// so "Always in this chat" never writes anything to the user's settings files.
func sessionRules(raw json.RawMessage) []map[string]any {
	var all []map[string]any
	_ = json.Unmarshal(raw, &all)
	var out []map[string]any
	for _, s := range all {
		if s["type"] == "addRules" && s["behavior"] == "allow" {
			s["destination"] = "session"
			out = append(out, s)
		}
	}
	return out
}

func (m *ChatManager) save(c *Chat) {
	if err := writeJSON(filepath.Join(m.dir, c.ID+".json"), c); err != nil {
		logf("saving chat: %v", err)
	}
}

func (m *ChatManager) Delete(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.procs[id]; p != nil {
		p.stopped = true
		p.stdin.Close()
		killTree(p.cmd)
		delete(m.procs, id)
	}
	delete(m.chats, id)
	delete(m.queued, id)
	_ = os.Remove(filepath.Join(m.dir, id+".json"))
}

func (m *ChatManager) Shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, p := range m.procs {
		p.stopped = true
		p.stdin.Close()
		killTree(p.cmd)
		delete(m.procs, id)
	}
}

// reapLoop closes Claude Code processes idle for a while. The conversation
// simply resumes on the next message.
func (m *ChatManager) reapLoop() {
	for range time.Tick(time.Minute) {
		m.mu.Lock()
		for id, p := range m.procs {
			if !p.busy && time.Since(p.lastUse) > 15*time.Minute {
				p.stopped = true
				p.stdin.Close()
				delete(m.procs, id)
			}
		}
		m.mu.Unlock()
	}
}

type streamLine struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	Parent    *string         `json:"parent_tool_use_id"`
	IsReplay  bool            `json:"isReplay"`
	Event     json.RawMessage `json:"event"`
	Message   json.RawMessage `json:"message"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	Result    string          `json:"result"`
	IsError   bool            `json:"is_error"`
	NumTurns  int             `json:"num_turns"`
	Duration  int64           `json:"duration_ms"`
	Errors    []string        `json:"errors"`
	Usage     *struct {
		In  int64 `json:"input_tokens"`
		Out int64 `json:"output_tokens"`
		CW  int64 `json:"cache_creation_input_tokens"`
		CR  int64 `json:"cache_read_input_tokens"`
	} `json:"usage"`
	RateLimit *struct {
		Status        string `json:"status"`
		ResetsAt      int64  `json:"resetsAt"`
		RateLimitType string `json:"rateLimitType"`
	} `json:"rate_limit_info"`
}

func (m *ChatManager) readLoop(id string, p *chatProc, stdout io.Reader) {
	br := bufio.NewReaderSize(stdout, 1024*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var s streamLine
			if json.Unmarshal(line, &s) == nil {
				m.handle(id, p, &s)
			}
		}
		if err != nil {
			break
		}
	}
	_ = p.cmd.Wait()
	m.mu.Lock()
	wasBusy := p.busy
	p.busy = false
	var lost []ChatMsg
	for _, e := range p.sent {
		if !e.shown {
			lost = append(lost, e.msg)
		}
	}
	p.sent = nil
	current := m.procs[id] == p
	if current {
		delete(m.procs, id)
	}
	if current && !p.stopped {
		m.restoreQueue(id, lost)
	}
	for key := range m.pending {
		if strings.HasPrefix(key, id+"/") {
			delete(m.pending, key)
		}
	}
	c := m.chats[id]
	stopped := p.stopped
	if c != nil && wasBusy && !stopped {
		text := "Claude Code stopped unexpectedly."
		if t := strings.TrimSpace(p.stderr.String()); t != "" {
			text += " " + firstLines(t, 3)
		}
		msg := ChatMsg{ID: newID(), Role: "error", Text: text, T: time.Now().Unix()}
		c.Messages = append(c.Messages, msg)
		m.save(c)
		m.emit("chat", map[string]any{"chat": id, "ev": "message", "message": msg})
	}
	m.mu.Unlock()
	if wasBusy {
		m.emit("chat", map[string]any{"chat": id, "ev": "busy", "busy": false})
	}
}

func (m *ChatManager) handle(id string, p *chatProc, s *streamLine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil {
		return
	}
	switch s.Type {
	case "system":
		if s.Subtype == "init" && s.SessionID != "" && c.SessionID != s.SessionID {
			c.SessionID = s.SessionID
			m.save(c)
		}
	case "stream_event":
		if s.Parent == nil {
			m.handleStreamEvent(id, c, p, s.Event)
		}
	case "assistant":
		m.handleAssistant(id, c, p, s)
	case "user":
		if s.IsReplay {
			m.markRead(id, c, p)
		} else {
			m.handleToolResults(id, c, s)
		}
	case "control_request":
		m.handlePermission(id, s)
	case "control_cancel_request":
		key := id + "/" + s.RequestID
		if _, ok := m.pending[key]; ok {
			delete(m.pending, key)
			m.emit("chat", map[string]any{"chat": id, "ev": "permission-done", "requestId": s.RequestID})
		}
	case "rate_limit_event":
		if s.RateLimit != nil && s.RateLimit.Status == "rejected" {
			when := ""
			if s.RateLimit.ResetsAt > 0 {
				when = " It comes back " + time.Unix(s.RateLimit.ResetsAt, 0).Format("Mon 3:04 PM") + "."
			}
			m.addMsg(id, c, ChatMsg{Role: "error", Text: "You've hit a usage limit." + when})
		}
	case "result":
		m.handleResult(id, c, p, s)
	}
}

func (m *ChatManager) addMsg(id string, c *Chat, msg ChatMsg) ChatMsg {
	if msg.ID == "" {
		msg.ID = newID()
	}
	msg.T = time.Now().Unix()
	c.Messages = append(c.Messages, msg)
	c.Updated = msg.T
	m.emit("chat", map[string]any{"chat": id, "ev": "message", "message": msg})
	return msg
}

func (c *Chat) find(id string) *ChatMsg {
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if c.Messages[i].ID == id {
			return &c.Messages[i]
		}
	}
	return nil
}

func (m *ChatManager) handleStreamEvent(id string, c *Chat, p *chatProc, raw json.RawMessage) {
	var ev struct {
		Type         string `json:"type"`
		ContentBlock struct {
			Type string `json:"type"`
		} `json:"content_block"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	switch ev.Type {
	case "content_block_start":
		if ev.ContentBlock.Type == "text" {
			msg := m.addMsg(id, c, ChatMsg{Role: "assistant"})
			p.current = msg.ID
		}
	case "content_block_delta":
		if ev.Delta.Type == "text_delta" && p.current != "" {
			if mm := c.find(p.current); mm != nil {
				mm.Text += ev.Delta.Text
				p.turnHas = true
				m.emit("chat", map[string]any{"chat": id, "ev": "delta", "id": p.current, "text": ev.Delta.Text})
			}
		}
	case "content_block_stop":
		p.current = ""
	}
}

func (m *ChatManager) handleAssistant(id string, c *Chat, p *chatProc, s *streamLine) {
	var msg struct {
		Content []struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	}
	if json.Unmarshal(s.Message, &msg) != nil {
		return
	}
	for _, b := range msg.Content {
		if b.Type != "tool_use" || p.tools[b.ID] != "" {
			continue
		}
		name := b.Name
		if s.Parent != nil {
			name = "Subagent: " + name
		}
		added := m.addMsg(id, c, ChatMsg{Role: "tool", Tool: name, Summary: toolSummary(b.Name, b.Input)})
		p.tools[b.ID] = added.ID
	}
}

func (m *ChatManager) handleToolResults(id string, c *Chat, s *streamLine) {
	p := m.procs[id]
	if p == nil {
		return
	}
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(s.Message, &msg) != nil {
		return
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		mm := c.find(p.tools[b.ToolUseID])
		if mm == nil {
			continue
		}
		mm.Output = truncate(toolResultText(b.Content), 3000)
		mm.IsError = b.IsError
		m.emit("chat", map[string]any{"chat": id, "ev": "tool-result", "id": mm.ID,
			"output": mm.Output, "isError": mm.IsError})
	}
}

func toolResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var out []string
		for _, p := range parts {
			if p.Text != "" {
				out = append(out, p.Text)
			}
		}
		return strings.Join(out, "\n")
	}
	return ""
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "\n…"
	}
	return s
}

// toolSummary gives the one line that says what a tool is doing.
func toolSummary(name string, input json.RawMessage) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	for _, k := range []string{"command", "file_path", "path", "pattern", "url", "query", "description", "prompt"} {
		if v, ok := in[k].(string); ok && v != "" {
			return truncate(strings.Join(strings.Fields(v), " "), 200)
		}
	}
	return ""
}

func (m *ChatManager) handlePermission(id string, s *streamLine) {
	var r struct {
		Subtype     string          `json:"subtype"`
		Tool        string          `json:"tool_name"`
		Input       json.RawMessage `json:"input"`
		Description string          `json:"description"`
		Blocked     string          `json:"blocked_path"`
		Suggestions json.RawMessage `json:"permission_suggestions"`
		NoAlways    bool            `json:"suppress_always_allow_rule"`
	}
	if json.Unmarshal(s.Request, &r) != nil || r.Subtype != "can_use_tool" {
		if p := m.procs[id]; p != nil && r.Subtype != "" {
			// A request this app doesn't handle must still get an answer, or
			// Claude Code would wait forever.
			go p.writeJSON(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "error", "request_id": s.RequestID, "error": "not supported by this app"}})
		}
		return
	}
	pp := &pendingPerm{RequestID: s.RequestID, Tool: r.Tool, Input: r.Input, Desc: r.Description,
		Path: r.Blocked, suggest: r.Suggestions}
	pp.CanAlways = !r.NoAlways && len(sessionRules(r.Suggestions)) > 0
	m.pending[id+"/"+s.RequestID] = pp
	m.emit("chat", map[string]any{"chat": id, "ev": "permission", "permission": pp})
}

func (m *ChatManager) handleResult(id string, c *Chat, p *chatProc, s *streamLine) {
	// This turn answered every message Claude Code had read. A local command
	// such as /cost is answered without being echoed, so if nothing was read
	// the oldest message is the one answered.
	answered := false
	keep := p.sent[:0]
	for _, e := range p.sent {
		if e.read {
			answered = true
		} else {
			keep = append(keep, e)
		}
	}
	p.sent = keep
	if !answered && len(p.sent) > 0 {
		m.showSent(id, c, p, p.sent[0])
		p.sent = p.sent[1:]
	}
	p.busy = len(p.sent) > 0
	p.current = ""
	p.lastUse = time.Now()
	var tokens int64
	if s.Usage != nil {
		tokens = s.Usage.In + s.Usage.Out + s.Usage.CW + s.Usage.CR
		c.Tokens += tokens
	}
	if s.IsError && s.Subtype != "error_during_execution" {
		text := s.Result
		if text == "" && len(s.Errors) > 0 {
			text = strings.Join(s.Errors, " ")
		}
		if text == "" {
			text = "Claude Code reported an error."
		}
		if !p.turnHas {
			m.addMsg(id, c, ChatMsg{Role: "error", Text: text})
		}
	} else if !p.turnHas && s.Result != "" {
		// Local slash commands answer without streaming any text.
		m.addMsg(id, c, ChatMsg{Role: "assistant", Text: s.Result})
	}
	p.turnHas = false
	m.save(c)
	m.emit("chat", map[string]any{"chat": id, "ev": "turn", "tokens": tokens, "total": c.Tokens,
		"durationMs": s.Duration, "turns": s.NumTurns})
	m.emitQueue(id)
	if !p.busy && len(m.queued[id]) > 0 {
		next := m.queued[id][0]
		m.queued[id] = m.queued[id][1:]
		np, err := m.ensureProc(c)
		if err == nil {
			err = m.sendLocked(id, c, np, next.Text, false)
		}
		if err != nil {
			m.addMsg(id, c, ChatMsg{Role: "error", Text: "Couldn't send your queued message: " + err.Error()})
			m.restoreQueue(id, []ChatMsg{next})
		} else if np == p {
			return // still busy, now with the queued message
		}
	}
	if !p.busy {
		m.emit("chat", map[string]any{"chat": id, "ev": "busy", "busy": false})
	}
	if m.onTurn != nil && s.NumTurns > 0 {
		go m.onTurn()
	}
}

// tailBuffer keeps the end of a stream.
type tailBuffer struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
