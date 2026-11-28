package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

// Hub fans out server-sent events to open pages.
type Hub struct {
	mu   sync.Mutex
	subs map[chan []byte]struct{}
}

func newHub() *Hub { return &Hub{subs: map[chan []byte]struct{}{}} }

func (h *Hub) Publish(kind string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	msg := []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", kind, b))
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.subs {
		select {
		case c <- msg:
		default: // a stalled page must never block the app
		}
	}
}

func (h *Hub) subscribe() chan []byte {
	c := make(chan []byte, 512)
	h.mu.Lock()
	h.subs[c] = struct{}{}
	h.mu.Unlock()
	return c
}

func (h *Hub) unsubscribe(c chan []byte) {
	h.mu.Lock()
	delete(h.subs, c)
	h.mu.Unlock()
}

type server struct {
	app   *App
	token string
	port  int
}

type instanceInfo struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

// startServer listens on loopback only. The chat endpoints can run Claude Code,
// so every request must also carry a per-run secret and a loopback Host header,
// which stops other websites reaching it from a browser.
func startServer(a *App, fixedPort int) (*server, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", fixedPort))
	if err != nil {
		return nil, err
	}
	s := &server{app: a, token: hex.EncodeToString(b), port: ln.Addr().(*net.TCPAddr).Port}
	_ = writeJSON(filepath.Join(dataDir(), "instance.json"), instanceInfo{s.port, s.token})
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil {
			logf("server stopped: %v", err)
		}
	}()
	return s, nil
}

func (s *server) url() string {
	return fmt.Sprintf("http://127.0.0.1:%d/?t=%s", s.port, s.token)
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(static))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t := r.URL.Query().Get("t"); t != "" && s.tokenOK(t) {
			http.SetCookie(w, &http.Cookie{Name: "cum", Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	}))
	api := func(path string, fn func(http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if v := recover(); v != nil {
					logf("panic in %s: %v", path, v)
					writeErr(w, http.StatusInternalServerError, "internal error")
				}
			}()
			fn(w, r)
		})
	}
	api("/api/state", func(w http.ResponseWriter, r *http.Request) { writeOK(w, s.app.State()) })
	api("/api/refresh", s.post(func(w http.ResponseWriter, r *http.Request) {
		s.app.requestRefresh()
		writeOK(w, map[string]bool{"ok": true})
	}))
	api("/api/login", s.post(func(w http.ResponseWriter, r *http.Request) {
		if err := s.app.startLogin(); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeOK(w, map[string]bool{"ok": true})
	}))
	api("/api/config", s.post(s.handleConfig))
	api("/api/window", s.post(s.handleWindow))
	api("/api/open", s.post(s.handleOpen))
	api("/api/show", s.post(func(w http.ResponseWriter, r *http.Request) {
		uiShow()
		writeOK(w, map[string]bool{"ok": true})
	}))
	api("/api/quit", s.post(func(w http.ResponseWriter, r *http.Request) {
		writeOK(w, map[string]bool{"ok": true})
		go func() {
			time.Sleep(100 * time.Millisecond)
			uiQuit()
		}()
	}))
	api("/api/export", s.post(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.app.exportCSV()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		reveal(p)
		writeOK(w, map[string]string{"path": p})
	}))
	api("/api/events", s.handleEvents)
	api("/api/chats", s.handleChats)
	api("/api/chat/view", s.handleChatView)
	// With chat turned off in Settings, nothing here can start Claude Code.
	chat := func(fn func(http.ResponseWriter, *http.Request)) func(http.ResponseWriter, *http.Request) {
		return s.post(func(w http.ResponseWriter, r *http.Request) {
			if !s.app.config().ChatEnabled {
				writeErr(w, http.StatusForbidden, "Chat is turned off in Settings")
				return
			}
			fn(w, r)
		})
	}
	api("/api/chat/new", chat(s.handleChatNew))
	api("/api/chat/options", chat(s.handleChatOptions))
	api("/api/chat/send", chat(s.handleChatSend))
	api("/api/chat/stop", s.post(s.handleChatStop))
	api("/api/chat/queued", chat(s.handleChatQueued))
	api("/api/chat/answer", chat(s.handleChatAnswer))
	api("/api/chat/delete", s.post(s.handleChatDelete))
	return s.guard(mux)
}

func (s *server) tokenOK(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if host, _, err := net.SplitHostPort(r.Host); err != nil || host != "127.0.0.1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != fmt.Sprintf("http://127.0.0.1:%d", s.port) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		authed := s.tokenOK(r.Header.Get("X-Token")) || s.tokenOK(r.URL.Query().Get("t"))
		if c, err := r.Cookie("cum"); err == nil && s.tokenOK(c.Value) {
			authed = true
		}
		if !authed {
			http.Error(w, "Open this app from its window or tray icon.", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func (s *server) post(fn func(http.ResponseWriter, *http.Request)) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "use POST")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		fn(w, r)
	}
}

func writeOK(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return false
	}
	return true
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Config
		Autostart *bool `json:"autostart"`
	}
	body.Config = s.app.config()
	if !decode(w, r, &body) {
		return
	}
	if body.Autostart != nil {
		if err := setAutostart(*body.Autostart); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if err := s.app.setConfig(body.Config); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	uiSetTopmost(body.Config.AlwaysOnTop)
	uiSetMinToTray(body.Config.MinimizeToTray)
	if !body.Config.ChatEnabled {
		s.app.chats.Shutdown() // stops any Claude Code the chat box started
	}
	s.app.requestRefresh()
	writeOK(w, s.app.State())
}

func (s *server) handleWindow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Compact *bool `json:"compact"`
		Hide    bool  `json:"hide"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Compact != nil {
		uiSetCompact(*body.Compact)
	}
	if body.Hide {
		uiHide()
	}
	writeOK(w, map[string]bool{"ok": true})
}

func (s *server) handleOpen(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &body) {
		return
	}
	u, err := url.Parse(body.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		writeErr(w, http.StatusBadRequest, "only web links can be opened")
		return
	}
	openExternal(u.String())
	writeOK(w, map[string]bool{"ok": true})
}

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	c := s.app.hub.subscribe()
	defer s.app.hub.unsubscribe(c)
	_, _ = w.Write([]byte(": connected\n\n"))
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-c:
			if _, err := w.Write(m); err != nil {
				return
			}
			fl.Flush()
		case <-ping.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

func (s *server) handleChats(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.app.chats.List())
}

func (s *server) handleChatView(w http.ResponseWriter, r *http.Request) {
	v, err := s.app.chats.View(r.URL.Query().Get("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeOK(w, v)
}

type chatOpts struct {
	ID         string `json:"id"`
	Cwd        string `json:"cwd"`
	Model      string `json:"model"`
	Effort     string `json:"effort"`
	Permission string `json:"permission"`
}

func (o *chatOpts) clean() {
	o.Cwd = strings.TrimSpace(o.Cwd)
	if strings.ContainsAny(o.Model, " \t\r\n\"&|<>^") {
		o.Model = ""
	}
	switch o.Effort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		o.Effort = ""
	}
	switch o.Permission {
	case "acceptEdits", "plan", "bypassPermissions":
	default:
		o.Permission = "default"
	}
}

func (s *server) rememberChatOpts(o chatOpts) {
	c := s.app.config()
	c.ChatCwd, c.ChatModel, c.ChatEffort, c.ChatPermission = o.Cwd, o.Model, o.Effort, o.Permission
	if err := s.app.setConfig(c); err != nil {
		logf("saving chat options: %v", err)
	}
}

func (s *server) handleChatNew(w http.ResponseWriter, r *http.Request) {
	var o chatOpts
	if !decode(w, r, &o) {
		return
	}
	o.clean()
	c, err := s.app.chats.New(o.Cwd, o.Model, o.Effort, o.Permission)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	o.Cwd = c.Cwd
	s.rememberChatOpts(o)
	writeOK(w, c)
}

func (s *server) handleChatOptions(w http.ResponseWriter, r *http.Request) {
	var o chatOpts
	if !decode(w, r, &o) {
		return
	}
	o.clean()
	if err := s.app.chats.SetOptions(o.ID, o.Cwd, o.Model, o.Effort, o.Permission); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.rememberChatOpts(o)
	writeOK(w, map[string]bool{"ok": true})
}

func (s *server) handleChatSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"id"`
		Text string `json:"text"`
		Mode string `json:"mode"` // while Claude is replying: queue or steer
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.app.chats.Send(body.ID, body.Text, body.Mode); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(w, map[string]bool{"ok": true})
}

func (s *server) handleChatStop(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.app.chats.Stop(body.ID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(w, map[string]bool{"ok": true})
}

// handleChatQueued sends a queued message now, or drops it.
func (s *server) handleChatQueued(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Msg    string `json:"msg"`
		Action string `json:"action"` // send or remove
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Action == "remove" {
		s.app.chats.Unqueue(body.ID, body.Msg)
	} else if err := s.app.chats.SendQueued(body.ID, body.Msg); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(w, map[string]bool{"ok": true})
}

func (s *server) handleChatAnswer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID        string            `json:"id"`
		RequestID string            `json:"requestId"`
		Decision  string            `json:"decision"`
		Answers   map[string]string `json:"answers"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.app.chats.Answer(body.ID, body.RequestID, body.Decision, body.Answers); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(w, map[string]bool{"ok": true})
}

func (s *server) handleChatDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &body) {
		return
	}
	s.app.chats.Delete(body.ID)
	writeOK(w, map[string]bool{"ok": true})
}

// signalExisting asks an already-running copy to open its window.
func signalExisting() bool {
	var info instanceInfo
	if readJSON(filepath.Join(dataDir(), "instance.json"), &info) != nil || info.Port == 0 {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/show", info.Port), nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-Token", info.Token)
	cl := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := cl.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
