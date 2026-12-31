//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW      = user32.NewProc("RegisterClassExW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDefWindowProcW        = user32.NewProc("DefWindowProcW")
	procCallWindowProcW       = user32.NewProc("CallWindowProcW")
	procSetWindowLongPtrW     = user32.NewProc("SetWindowLongPtrW")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostMessageW          = user32.NewProc("PostMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessage = user32.NewProc("RegisterWindowMessageW")
	procShowWindow            = user32.NewProc("ShowWindow")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procIsIconic              = user32.NewProc("IsIconic")
	procSetWindowPos          = user32.NewProc("SetWindowPos")
	procGetWindowRect         = user32.NewProc("GetWindowRect")
	procGetCursorPos          = user32.NewProc("GetCursorPos")
	procCreatePopupMenu       = user32.NewProc("CreatePopupMenu")
	procAppendMenuW           = user32.NewProc("AppendMenuW")
	procTrackPopupMenu        = user32.NewProc("TrackPopupMenu")
	procDestroyMenu           = user32.NewProc("DestroyMenu")
	procCreateIconIndirect    = user32.NewProc("CreateIconIndirect")
	procDestroyIcon           = user32.NewProc("DestroyIcon")
	procSendMessageW          = user32.NewProc("SendMessageW")
	procGetDpiForWindow       = user32.NewProc("GetDpiForWindow")
	procGetDpiForSystem       = user32.NewProc("GetDpiForSystem")
	procMessageBoxW           = user32.NewProc("MessageBoxW")
	procGetSystemMetrics      = user32.NewProc("GetSystemMetrics")
	procShellNotifyIconW      = shell32.NewProc("Shell_NotifyIconW")
	procExtractIconExW        = shell32.NewProc("ExtractIconExW")
	procCreateBitmap          = gdi32.NewProc("CreateBitmap")
	procCreateDIBSection      = gdi32.NewProc("CreateDIBSection")
	procDeleteObject          = gdi32.NewProc("DeleteObject")
	procGetModuleHandleW      = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmClose      = 0x0010
	wmSysCommand = 0x0112
	scMinimize   = 0xF020
	wmDestroy    = 0x0002
	wmSetIcon    = 0x0080
	wmCommand    = 0x0111
	wmApp        = 0x8000
	wmTray       = wmApp + 1
	wmLButtonUp  = 0x0202
	wmRButtonUp  = 0x0205
	wmNull       = 0x0000

	ninBalloonUserClick = 0x0405 // a notification was clicked

	swHide    = 0
	swShow    = 5
	swRestore = 9

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4
	nifInfo    = 0x10
	niifInfo   = 0x1

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoActivate = 0x0010

	mfString    = 0x0000
	mfSeparator = 0x0800
	tpmRightBtn = 0x0002
	tpmRetCmd   = 0x0100

	createNoWindow = 0x08000000

	menuOpen    = 1
	menuCompact = 2
	menuRefresh = 3
	menuQuit    = 4

	gwlpWndProc = ^uintptr(3) // -4
)

type notifyIconData struct {
	cbSize           uint32
	hWnd             windows.HWND
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            windows.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     windows.Handle
}

// Fails to compile if the struct doesn't match the size Windows expects on x64.
var _ [976 - unsafe.Sizeof(notifyIconData{})]byte
var _ [unsafe.Sizeof(notifyIconData{}) - 976]byte

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type winMsg struct {
	hwnd    windows.HWND
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      [2]int32
	private uint32
}

type iconInfo struct {
	fIcon    int32
	xHotspot uint32
	yHotspot uint32
	hbmMask  windows.Handle
	hbmColor windows.Handle
}

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

var ui struct {
	mu        sync.Mutex
	view      webview2.WebView
	hwnd      uintptr
	oldProc   uintptr
	url       string
	app       *App
	trayHwnd  uintptr
	trayIcon  windows.Handle
	trayAdded bool
	nid       notifyIconData
	compact   bool
	savedRect [4]int32
	topmost   bool
	useWeb    bool
	showCh    chan struct{}
	quitting  atomic.Bool
	minToTray atomic.Bool
	hinted    atomic.Bool
	taskbar   uint32
	lastPct   int
	lastState string
	lastTip   string
}

func init() {
	runtime.LockOSThread() // WebView2 and its window belong to the main thread
}

func u16(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

func copyU16(dst []uint16, s string) {
	v, _ := windows.UTF16FromString(s)
	if len(v) > len(dst) {
		v = v[:len(dst)]
		v[len(v)-1] = 0
	}
	copy(dst, v)
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// killTree stops a process and its children; claude.cmd launches a child process.
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	hideWindow(kill)
	if kill.Run() != nil {
		_ = cmd.Process.Kill()
	}
}

func fatal(err error) {
	logf("fatal: %v", err)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(err.Error()))), uintptr(unsafe.Pointer(u16("Claude Usage Monitor"))), 0x10)
	os.Exit(1)
}

func dpiScale(n int) int {
	dpi := uintptr(96)
	if ui.hwnd != 0 {
		if procGetDpiForWindow.Find() == nil {
			dpi, _, _ = procGetDpiForWindow.Call(ui.hwnd)
		}
	} else if procGetDpiForSystem.Find() == nil {
		dpi, _, _ = procGetDpiForSystem.Call()
	}
	if dpi == 0 {
		dpi = 96
	}
	return n * int(dpi) / 96
}

// runUI owns the main thread. The window is created on first open, so starting
// in the tray costs almost nothing until it is needed.
func runUI(a *App, url string, startInTray bool) {
	ui.url, ui.app = url, a
	ui.showCh = make(chan struct{}, 1)
	ui.topmost = a.config().AlwaysOnTop
	ui.minToTray.Store(a.config().MinimizeToTray)
	ui.lastPct = -1

	_, err := webviewloader.GetInstalledVersion()
	ui.useWeb = err == nil
	if err != nil {
		logf("WebView2 isn't available, using the default browser: %v", err)
	}

	go trayThread()

	if !startInTray {
		uiShow()
	}
	for range ui.showCh {
		if ui.quitting.Load() {
			break
		}
		if !ui.useWeb {
			openExternal(ui.url)
			continue
		}
		ui.mu.Lock()
		already := ui.view != nil
		ui.mu.Unlock()
		if already {
			continue
		}
		createWindow()
		if ui.view == nil {
			ui.useWeb = false
			openExternal(ui.url)
			continue
		}
		ui.view.Run() // the window pump runs until Quit
		break
	}
	removeTray()
}

func createWindow() {
	width, height := uint(dpiScale(1320)), uint(dpiScale(860))
	view := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  filepath.Join(dataDir(), "webview"),
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title: "Claude Usage Monitor", Width: width, Height: height, Center: true,
		},
	})
	if view == nil {
		logf("couldn't create the WebView2 window")
		return
	}
	hwnd := uintptr(view.Window())
	ui.mu.Lock()
	ui.view, ui.hwnd = view, hwnd
	ui.mu.Unlock()
	view.SetSize(dpiScale(760), dpiScale(520), webview2.HintMin)

	// Closing the window hides it to the tray instead of quitting, and so does
	// minimizing it when that setting is on.
	cb := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		if msg == wmClose && !ui.quitting.Load() {
			procShowWindow.Call(h, swHide)
			go trayHint()
			return 0
		}
		if msg == wmSysCommand && wp&0xFFF0 == scMinimize && ui.minToTray.Load() && !ui.quitting.Load() {
			procShowWindow.Call(h, swHide)
			go trayHint()
			return 0
		}
		r, _, _ := procCallWindowProcW.Call(ui.oldProc, h, msg, wp, lp)
		return r
	})
	ui.oldProc, _, _ = procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, cb)
	setWindowIconFromExe(hwnd)
	applyTopmost(ui.topmost || ui.compact)
	view.Navigate(ui.url)
}

func setWindowIconFromExe(hwnd uintptr) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	var large, small windows.Handle
	procExtractIconExW.Call(uintptr(unsafe.Pointer(u16(exe))), 0,
		uintptr(unsafe.Pointer(&large)), uintptr(unsafe.Pointer(&small)), 1)
	if large != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, 1, uintptr(large))
	}
	if small != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, 0, uintptr(small))
	}
}

func uiShow() {
	ui.mu.Lock()
	view, hwnd := ui.view, ui.hwnd
	ui.mu.Unlock()
	if view != nil {
		view.Dispatch(func() {
			if r, _, _ := procIsIconic.Call(hwnd); r != 0 {
				procShowWindow.Call(hwnd, swRestore)
			} else {
				procShowWindow.Call(hwnd, swShow)
			}
			procSetForegroundWindow.Call(hwnd)
		})
		return
	}
	select {
	case ui.showCh <- struct{}{}:
	default:
	}
}

// uiHide sends the window to the tray; the tray icon brings it back.
func uiHide() {
	ui.mu.Lock()
	view, hwnd := ui.view, ui.hwnd
	ui.mu.Unlock()
	if view == nil {
		return
	}
	view.Dispatch(func() { procShowWindow.Call(hwnd, swHide) })
	go trayHint()
}

func uiSetMinToTray(on bool) { ui.minToTray.Store(on) }

// trayHint says where the window went, the first time it is ever hidden.
func trayHint() {
	if !ui.hinted.CompareAndSwap(false, true) {
		return
	}
	marker := filepath.Join(dataDir(), "tray-hint-shown")
	if fileExists(marker) {
		return
	}
	_ = os.WriteFile(marker, nil, 0o600)
	notify("Still running in the tray", "Click the tray icon to open Claude Usage Monitor again. Right-click it to quit.")
}

func uiQuit() {
	if !ui.quitting.CompareAndSwap(false, true) {
		return
	}
	ui.mu.Lock()
	view := ui.view
	ui.mu.Unlock()
	if view != nil {
		view.Dispatch(func() { view.Terminate() })
		return
	}
	select { // wakes runUI, which sees quitting and returns
	case ui.showCh <- struct{}{}:
	default:
	}
}

func applyTopmost(on bool) {
	if ui.hwnd == 0 {
		return
	}
	after := ^uintptr(1) // HWND_NOTOPMOST (-2)
	if on {
		after = ^uintptr(0) // HWND_TOPMOST (-1)
	}
	procSetWindowPos.Call(ui.hwnd, after, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
}

func uiSetTopmost(on bool) {
	ui.mu.Lock()
	ui.topmost = on
	view := ui.view
	compact := ui.compact
	ui.mu.Unlock()
	if view != nil {
		view.Dispatch(func() { applyTopmost(on || compact) })
	}
}

// uiSetCompact shrinks the window to a small always-on-top meter, and back.
func uiSetCompact(on bool) {
	ui.mu.Lock()
	view, hwnd := ui.view, ui.hwnd
	if view == nil || ui.compact == on {
		ui.mu.Unlock()
		return
	}
	ui.compact = on
	ui.mu.Unlock()
	view.Dispatch(func() {
		if on {
			var r [4]int32
			procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
			ui.savedRect = r
			view.SetSize(dpiScale(300), dpiScale(170), webview2.HintMin)
			w, h := dpiScale(380), dpiScale(210)
			sw, _, _ := procGetSystemMetrics.Call(16) // SM_CXFULLSCREEN
			procSetWindowPos.Call(hwnd, ^uintptr(0), uintptr(int(sw)-w-dpiScale(24)), uintptr(dpiScale(24)), uintptr(w), uintptr(h), swpNoActivate)
		} else {
			view.SetSize(dpiScale(760), dpiScale(520), webview2.HintMin)
			r := ui.savedRect
			procSetWindowPos.Call(hwnd, 0, uintptr(r[0]), uintptr(r[1]), uintptr(r[2]-r[0]), uintptr(r[3]-r[1]), 0)
			applyTopmost(ui.topmost)
		}
	})
}

func openExternal(u string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		logf("opening %s: %v", u, err)
		return
	}
	go cmd.Wait()
}

func reveal(p string) {
	cmd := exec.Command("explorer", "/select,", p)
	if err := cmd.Start(); err != nil {
		logf("revealing %s: %v", p, err)
		return
	}
	go cmd.Wait()
}

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runValue = "ClaudeUsageMonitor"

func autostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runValue)
	return err == nil
}

func setAutostart(on bool) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue(runValue); err != nil && err != registry.ErrNotExist {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(runValue, fmt.Sprintf(`"%s" --tray`, exe))
}

// trayThread owns the tray icon and its hidden window.
func trayThread() {
	runtime.LockOSThread()
	defer func() {
		if v := recover(); v != nil {
			logf("tray stopped: %v", v)
		}
	}()
	inst, _, _ := procGetModuleHandleW.Call(0)
	cls := u16("ClaudeUsageMonitorTray")
	wc := wndClassEx{lpszClassName: cls, hInstance: windows.Handle(inst), lpfnWndProc: syscall.NewCallback(trayProc)}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	h, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(u16("tray"))),
		0, 0, 0, 0, 0, 0, 0, inst, 0)
	if h == 0 {
		logf("creating tray window: %v", err)
		return
	}
	ui.taskbar = registerMessage("TaskbarCreated")
	ui.mu.Lock()
	ui.trayHwnd = h
	pct, st, tip := ui.lastPct, ui.lastState, ui.lastTip
	ui.mu.Unlock()
	if tip == "" {
		tip = "Claude Usage Monitor"
	}
	updateTray(pct, st, tip, true)

	var m winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func registerMessage(name string) uint32 {
	r, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(u16(name))))
	return uint32(r)
}

func trayProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch {
	case msg == wmTray:
		switch lp & 0xFFFF {
		case wmLButtonUp, ninBalloonUserClick:
			uiShow()
		case wmRButtonUp:
			showTrayMenu(hwnd)
		}
		return 0
	case ui.taskbar != 0 && uint32(msg) == ui.taskbar:
		// Explorer restarted: the icon has to be added again.
		ui.mu.Lock()
		pct, st, tip := ui.lastPct, ui.lastState, ui.lastTip
		ui.trayAdded = false
		ui.mu.Unlock()
		updateTray(pct, st, tip, true)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}

func showTrayMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	defer procDestroyMenu.Call(menu)
	add := func(id uintptr, label string) {
		procAppendMenuW.Call(menu, mfString, id, uintptr(unsafe.Pointer(u16(label))))
	}
	add(menuOpen, "Open")
	ui.mu.Lock()
	compact := ui.compact
	ui.mu.Unlock()
	if compact {
		add(menuCompact, "Full window")
	} else {
		add(menuCompact, "Small meter")
	}
	add(menuRefresh, "Check usage now")
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	add(menuQuit, "Quit")
	var pt [2]int32
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightBtn|tpmRetCmd, uintptr(pt[0]), uintptr(pt[1]), 0, hwnd, 0)
	procPostMessageW.Call(hwnd, wmNull, 0, 0)
	switch cmd {
	case menuOpen:
		uiShow()
	case menuCompact:
		uiShow()
		go func() {
			time.Sleep(150 * time.Millisecond)
			uiSetCompact(!compact)
			ui.app.hub.Publish("compact", !compact)
		}()
	case menuRefresh:
		ui.app.requestRefresh()
	case menuQuit:
		uiQuit()
	}
}

func makeIcon(rgba []byte, size int) (windows.Handle, error) {
	hdr := bitmapInfoHeader{biWidth: int32(size), biHeight: int32(-size), biPlanes: 1, biBitCount: 32}
	hdr.biSize = uint32(unsafe.Sizeof(hdr))
	var bits unsafe.Pointer
	color, _, err := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&hdr)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if color == 0 {
		return 0, err
	}
	defer procDeleteObject.Call(color)
	dst := unsafe.Slice((*byte)(bits), size*size*4)
	for i := 0; i < size*size; i++ { // RGBA to pre-multiplied BGRA
		r, g, b, a := rgba[i*4], rgba[i*4+1], rgba[i*4+2], rgba[i*4+3]
		dst[i*4] = byte(int(b) * int(a) / 255)
		dst[i*4+1] = byte(int(g) * int(a) / 255)
		dst[i*4+2] = byte(int(r) * int(a) / 255)
		dst[i*4+3] = a
	}
	mask, _, err := procCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, 0)
	if mask == 0 {
		return 0, err
	}
	defer procDeleteObject.Call(mask)
	info := iconInfo{fIcon: 1, hbmMask: windows.Handle(mask), hbmColor: windows.Handle(color)}
	h, _, err := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&info)))
	if h == 0 {
		return 0, err
	}
	return windows.Handle(h), nil
}

func updateTray(pct int, status, tip string, force bool) {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	same := pct == ui.lastPct && status == ui.lastState && tip == ui.lastTip
	ui.lastPct, ui.lastState, ui.lastTip = pct, status, tip
	if ui.trayHwnd == 0 || (same && !force && ui.trayAdded) {
		return
	}
	icon, err := makeIcon(renderTrayIcon(pct, status), 32)
	if err != nil {
		logf("tray icon: %v", err)
		return
	}
	nid := &ui.nid
	nid.cbSize = uint32(unsafe.Sizeof(*nid))
	nid.hWnd = windows.HWND(ui.trayHwnd)
	nid.uID = 1
	nid.uFlags = nifMessage | nifIcon | nifTip
	nid.uCallbackMessage = wmTray
	nid.hIcon = icon
	copyU16(nid.szTip[:], tip)
	op := uintptr(nimModify)
	if !ui.trayAdded {
		op = nimAdd
	}
	r, _, _ := procShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(nid)))
	if r != 0 {
		ui.trayAdded = true
	}
	if ui.trayIcon != 0 {
		procDestroyIcon.Call(uintptr(ui.trayIcon))
	}
	ui.trayIcon = icon
}

func setTrayStatus(pct int, status, tip string) { updateTray(pct, status, tip, false) }

func removeTray() {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	if ui.trayAdded {
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&ui.nid)))
		ui.trayAdded = false
	}
}

// notify shows a Windows notification from the tray icon.
func notify(title, body string) {
	logf("notify: %s: %s", title, body)
	// Notifications belong to the tray icon, which may still be on its way when
	// the program has only just started.
	ready := func() bool {
		ui.mu.Lock()
		defer ui.mu.Unlock()
		return ui.trayAdded
	}
	for i := 0; i < 50 && !ready(); i++ {
		time.Sleep(200 * time.Millisecond)
	}
	ui.mu.Lock()
	defer ui.mu.Unlock()
	if !ui.trayAdded {
		logf("notification not shown: there is no tray icon")
		return
	}
	n := ui.nid
	n.uFlags = nifInfo
	n.dwInfoFlags = niifInfo
	n.szInfo = [256]uint16{}
	n.szInfoTitle = [64]uint16{}
	copyU16(n.szInfo[:], body)
	copyU16(n.szInfoTitle[:], title)
	if r, _, err := procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&n))); r == 0 {
		logf("notification not shown: %v", err)
	}
}

// showConsole gives a child its own visible console window, for commands the
// user has to read or type into, such as signing in.
func showConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE}
}
