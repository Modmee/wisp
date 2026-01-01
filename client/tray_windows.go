//go:build windows

package main

import (
	"log"
	"math"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pRegisterClassExW       = user32.NewProc("RegisterClassExW")
	pCreateWindowExW        = user32.NewProc("CreateWindowExW")
	pDefWindowProcW         = user32.NewProc("DefWindowProcW")
	pDestroyWindow          = user32.NewProc("DestroyWindow")
	pPostMessageW           = user32.NewProc("PostMessageW")
	pPostQuitMessage        = user32.NewProc("PostQuitMessage")
	pGetMessageW            = user32.NewProc("GetMessageW")
	pTranslateMessage       = user32.NewProc("TranslateMessage")
	pDispatchMessageW       = user32.NewProc("DispatchMessageW")
	pRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	pCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	pAppendMenuW            = user32.NewProc("AppendMenuW")
	pSetMenuDefaultItem     = user32.NewProc("SetMenuDefaultItem")
	pTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	pDestroyMenu            = user32.NewProc("DestroyMenu")
	pGetCursorPos           = user32.NewProc("GetCursorPos")
	pCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	pMessageBoxW            = user32.NewProc("MessageBoxW")
	pCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	pCreateBitmap           = gdi32.NewProc("CreateBitmap")
	pShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	pAttachConsole          = kernel32.NewProc("AttachConsole")
	pGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmDestroy   = 0x0002
	wmClose     = 0x0010
	wmNull      = 0x0000
	wmCommand   = 0x0111
	wmLButtonUp = 0x0202
	wmLButtonDb = 0x0203
	wmRButtonUp = 0x0205
	wmTray      = 0x8001 // WM_APP + 1

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 0x01
	nifIcon    = 0x02
	nifTip     = 0x04
	nifInfo    = 0x10

	mfString    = 0x0000
	mfChecked   = 0x0008
	mfSeparator = 0x0800

	itemOpen  = 1
	itemAsk   = 2
	itemLogin = 3
	itemQuit  = 4
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type notifyIconData struct {
	size        uint32
	wnd         uintptr
	id          uint32
	flags       uint32
	callbackMsg uint32
	icon        uintptr
	tip         [128]uint16
	state       uint32
	stateMask   uint32
	info        [256]uint16
	version     uint32
	infoTitle   [64]uint16
	infoFlags   uint32
	guid        windows.GUID
	balloonIcon uintptr
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ x, y int32 }
	private uint32
}

type tray struct {
	app     *appState
	hwnd    uintptr
	icon    uintptr
	restart uint32 // "TaskbarCreated": Explorer restarted, the icon must be added again
	mu      sync.Mutex
}

var theTray *tray

func copyUTF16(dst []uint16, s string) {
	u, _ := windows.UTF16FromString(s)
	if len(u) > len(dst) {
		u = append(u[:len(dst)-1], 0)
	}
	copy(dst, u)
}

func (t *tray) iconData(flags uint32) notifyIconData {
	n := notifyIconData{wnd: t.hwnd, id: 1, flags: flags, callbackMsg: wmTray, icon: t.icon}
	n.size = uint32(unsafe.Sizeof(n))
	tip := brandName
	if askMode() {
		tip += " (asks before acting)"
	}
	copyUTF16(n.tip[:], tip)
	return n
}

func (t *tray) add() {
	n := t.iconData(nifMessage | nifIcon | nifTip)
	pShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&n)))
}

func (t *tray) refresh() {
	n := t.iconData(nifTip)
	pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&n)))
}

func (t *tray) balloon(title, text string) bool {
	n := t.iconData(nifInfo)
	copyUTF16(n.infoTitle[:], title)
	copyUTF16(n.info[:], text)
	n.infoFlags = 0x1 // NIIF_INFO
	r, _, _ := pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&n)))
	return r != 0
}

func (t *tray) menu() {
	m, _, _ := pCreatePopupMenu.Call()
	if m == 0 {
		return
	}
	defer pDestroyMenu.Call(m)
	p := loadPrefs()
	check := func(on bool) uintptr {
		if on {
			return mfChecked
		}
		return 0
	}
	add := func(flags uintptr, id int, text string) {
		pAppendMenuW.Call(m, flags, uintptr(id), uintptr(unsafe.Pointer(utf16Ptr(text))))
	}
	add(mfString, itemOpen, "Open chat")
	pSetMenuDefaultItem.Call(m, itemOpen, 0)
	add(mfSeparator, 0, "")
	add(mfString|check(p.AskBeforeActing), itemAsk, "Ask before acting")
	add(mfString|check(autostartOn()), itemLogin, "Start at login")
	add(mfSeparator, 0, "")
	add(mfString, itemQuit, "Quit "+brandName)
	var pt struct{ x, y int32 }
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pSetForegroundWindow.Call(t.hwnd)
	id, _, _ := pTrackPopupMenu.Call(m, 0x0100|0x0002, uintptr(pt.x), uintptr(pt.y), 0, t.hwnd, 0) // TPM_RETURNCMD | TPM_RIGHTBUTTON
	pPostMessageW.Call(t.hwnd, wmNull, 0, 0)
	t.choose(int(id))
}

func (t *tray) choose(id int) {
	switch id {
	case itemOpen:
		go func() {
			if err := openChat(); err != nil {
				t.balloon(brandName, err.Error())
			}
		}()
	case itemAsk:
		_, _ = updatePrefs(func(p *prefs) { p.AskBeforeActing = !p.AskBeforeActing })
		t.refresh()
		go func() {
			if err := t.app.announce(); err != nil {
				log.Printf("announce: %v", err)
			}
		}()
	case itemLogin:
		on := !autostartOn()
		if err := setAutostart(on); err != nil {
			t.balloon(brandName, "Start at login could not be changed: "+err.Error())
			return
		}
		_, _ = updatePrefs(func(p *prefs) { p.StartAtLogin = on })
	case itemQuit:
		t.app.quit()
	}
}

var trayProc = syscall.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
	t := theTray
	switch {
	case t != nil && uint32(msg) == wmTray:
		switch uint32(lParam) & 0xFFFF {
		case wmLButtonUp, wmLButtonDb:
			t.choose(itemOpen)
		case wmRButtonUp:
			t.menu()
		}
		return 0
	case t != nil && t.restart != 0 && uint32(msg) == t.restart:
		t.add()
		return 0
	case uint32(msg) == wmClose:
		pDestroyWindow.Call(hwnd)
		return 0
	case uint32(msg) == wmDestroy:
		if t != nil {
			n := t.iconData(0)
			pShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&n)))
		}
		pPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
})

// makeIcon draws the tray icon: a soft glowing dot.
func makeIcon() uintptr {
	const size = 32
	hdr := topDownDIB(size, size)
	var bits uintptr
	color, _, _ := pCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&hdr)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if color == 0 || bits == 0 {
		return 0
	}
	px := unsafe.Slice(bytesAt(bits), size*size*4)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			d := math.Hypot(float64(x)-15.5, float64(y)-15.5) / 15.5
			a := 0.0
			switch {
			case d < 0.45:
				a = 1
			case d < 1:
				a = math.Pow(1-(d-0.45)/0.55, 2)
			}
			i := (y*size + x) * 4
			al := uint8(a * 255)
			// premultiplied BGRA: a pale blue-white glow
			px[i], px[i+1], px[i+2], px[i+3] = uint8(float64(255)*a), uint8(float64(230)*a), uint8(float64(200)*a), al
		}
	}
	mask, _, _ := pCreateBitmap.Call(size, size, 1, 1, 0)
	info := struct {
		icon       int32
		xHot, yHot uint32
		mask       uintptr
		color      uintptr
	}{icon: 1, mask: mask, color: color}
	h, _, _ := pCreateIconIndirect.Call(uintptr(unsafe.Pointer(&info)))
	pDeleteObject.Call(mask)
	pDeleteObject.Call(color)
	return h
}

func bytesAt(addr uintptr) *byte { return *(**byte)(unsafe.Pointer(&addr)) }

// runUI shows the tray icon and runs its message loop on this thread until Quit (or a stop request).
func runUI(a *appState) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	inst, _, _ := pGetModuleHandleW.Call(0)
	cls := utf16Ptr(brandName + "Tray")
	wc := wndClassEx{wndProc: trayProc, instance: inst, className: cls}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		log.Printf("tray: %v", err)
		<-a.ctx.Done()
		return
	}
	hwnd, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(utf16Ptr(brandName))), 0, 0, 0, 0, 0, 0, 0, inst, 0)
	if hwnd == 0 {
		log.Printf("tray: %v", err)
		<-a.ctx.Done()
		return
	}
	restart, _, _ := pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16Ptr("TaskbarCreated"))))
	t := &tray{app: a, hwnd: hwnd, icon: makeIcon(), restart: uint32(restart)}
	theTray = t
	t.add()
	trayBalloon = t.balloon
	defer func() { trayBalloon = nil }()
	go func() {
		<-a.ctx.Done()
		pPostMessageW.Call(hwnd, wmClose, 0, 0)
	}()
	var m winMsg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func onSignal(quit func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ch
		quit()
	}()
}

var consoleAttached bool

// attachConsole: the program has no console of its own (it is a window program); when started from a terminal it
// borrows that one so commands like status can print.
func attachConsole() {
	if r, _, _ := pAttachConsole.Call(uintptr(^uint32(0))); r == 0 { // ATTACH_PARENT_PROCESS
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
		consoleAttached = true
	}
}

func hasConsole() bool { return consoleAttached }

func showMessage(title, text string) {
	pMessageBoxW.Call(0, uintptr(unsafe.Pointer(utf16Ptr(text))), uintptr(unsafe.Pointer(utf16Ptr(title))), 0x40)
}
