//go:build windows

package main

import (
	"errors"
	"image"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// winDesk acts through Win32 directly (SendInput, GDI, the clipboard) and reads other apps' controls through UI
// Automation in a helper PowerShell. The process is per-monitor DPI aware, so input units are physical pixels.
type winDesk struct {
	uia *uiaHelper
}

func newDesktop() desktop {
	pSetProcessDpiAwarenessContext.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	return &winDesk{uia: &uiaHelper{}}
}

func (*winDesk) kind() string { return "windows" }

func metric(i int) int {
	v, _, _ := pGetSystemMetrics.Call(uintptr(i))
	return int(int32(v))
}

// ---- screen ----

func (d *winDesk) capture(display string, region *box) (shot, error) {
	r := box{0, 0, metric(smCxScreen), metric(smCyScreen)}
	if strings.EqualFold(display, "all") {
		r = box{metric(smXVirtualScreen), metric(smYVirtualScreen), metric(smCxVirtualScreen), metric(smCyVirtualScreen)}
	}
	if region != nil {
		r = *region
	}
	if r.W <= 0 || r.H <= 0 {
		return shot{}, errors.New("no screen to capture (is the session locked or disconnected?)")
	}
	img, err := grab(r)
	if err != nil {
		return shot{}, err
	}
	return shot{Img: img, Origin: image.Pt(r.X, r.Y), UnitW: r.W, UnitH: r.H}, nil
}

func grab(r box) (*image.RGBA, error) {
	screen, _, _ := pGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("GetDC failed")
	}
	defer pReleaseDC.Call(0, screen)
	mem, _, _ := pCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	defer pDeleteDC.Call(mem)
	bmp, _, _ := pCreateCompatibleBitmap.Call(screen, uintptr(r.W), uintptr(r.H))
	if bmp == 0 {
		return nil, errors.New("CreateCompatibleBitmap failed")
	}
	defer pDeleteObject.Call(bmp)
	old, _, _ := pSelectObject.Call(mem, bmp)
	ok, _, err := pBitBlt.Call(mem, 0, 0, uintptr(r.W), uintptr(r.H), screen, uintptr(int32(r.X)), uintptr(int32(r.Y)), srcCopy|captureBlt)
	pSelectObject.Call(mem, old)
	if ok == 0 {
		return nil, errFrom("BitBlt", err)
	}
	var info struct {
		h      dibHeader
		colors [4]uint32
	}
	info.h = topDownDIB(int32(r.W), int32(r.H))
	img := image.NewRGBA(image.Rect(0, 0, r.W, r.H))
	lines, _, err := pGetDIBits.Call(mem, bmp, 0, uintptr(r.H), uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&info)), 0)
	if lines == 0 {
		return nil, errFrom("GetDIBits", err)
	}
	p := img.Pix
	for i := 0; i+3 < len(p); i += 4 { // BGRA -> RGBA, opaque
		p[i], p[i+2], p[i+3] = p[i+2], p[i], 255
	}
	return img, nil
}

// ---- windows ----

func hwndOf(id string) uintptr {
	n, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(id), "0x"), func() int {
		if strings.HasPrefix(strings.ToLower(id), "0x") {
			return 16
		}
		return 10
	}(), 64)
	if err != nil {
		return 0
	}
	return uintptr(n)
}

func windowText(h uintptr) string {
	n, _, _ := pGetWindowTextLengthW.Call(h)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	pGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf)
}

func processName(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:n]))
}

func describeHwnd(h uintptr) window {
	w := window{ID: strconv.FormatUint(uint64(h), 10), Title: windowText(h)}
	var pid uint32
	pGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&pid)))
	w.PID = int(pid)
	w.App = processName(pid)
	var rc rect
	pGetWindowRect.Call(h, uintptr(unsafe.Pointer(&rc)))
	w.Rect = box{int(rc.Left), int(rc.Top), int(rc.Right - rc.Left), int(rc.Bottom - rc.Top)}
	return w
}

func cloaked(h uintptr) bool {
	var v uint32
	r, _, _ := pDwmGetWindowAttribute.Call(h, dwmCloaked, uintptr(unsafe.Pointer(&v)), 4)
	return r == 0 && v != 0
}

var (
	enumMu   sync.Mutex
	enumList []uintptr
	enumCB   = syscall.NewCallback(func(h, _ uintptr) uintptr {
		enumList = append(enumList, h)
		return 1
	})
)

func (d *winDesk) windows() ([]window, error) {
	enumMu.Lock()
	enumList = enumList[:0]
	pEnumWindows.Call(enumCB, 0)
	hs := append([]uintptr(nil), enumList...)
	enumMu.Unlock()
	fg, _, _ := pGetForegroundWindow.Call()
	var out []window
	for _, h := range hs {
		if v, _, _ := pIsWindowVisible.Call(h); v == 0 || cloaked(h) {
			continue
		}
		if owner, _, _ := pGetWindow.Call(h, gwOwner); owner != 0 {
			continue
		}
		w := describeHwnd(h)
		if w.Title == "" || w.Rect.W < 2 || w.Rect.H < 2 {
			continue
		}
		w.Front = h == fg
		out = append(out, w)
		if len(out) >= 100 {
			break
		}
	}
	return out, nil
}

// inputDesktopLocked: when the screen is locked (or the secure desktop of a permission prompt is up), the input desktop
// is not the user's "Default" one.
func inputDesktopLocked() bool {
	h, _, _ := pOpenInputDesktop.Call(0, 0, 0x0100) // DESKTOP_SWITCHDESKTOP
	if h == 0 {
		return true
	}
	defer pCloseDesktop.Call(h)
	buf := make([]uint16, 128)
	var need uint32
	ok, _, _ := pGetUserObjectInformationW.Call(h, 2, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&need))) // UOI_NAME
	return ok != 0 && !strings.EqualFold(windows.UTF16ToString(buf), "Default")
}

func (d *winDesk) front() (window, bool, error) {
	locked := inputDesktopLocked()
	fg, _, _ := pGetForegroundWindow.Call()
	if fg == 0 {
		return window{}, locked, errors.New("no window is in front")
	}
	w := describeHwnd(fg)
	w.Front = true
	if strings.EqualFold(w.App, "LogonUI.exe") || strings.EqualFold(w.App, "LockApp.exe") {
		locked = true
	}
	return w, locked, nil
}

func (d *winDesk) focus(id, title string) (window, error) {
	h := hwndOf(id)
	if h == 0 && title != "" {
		ws, _ := d.windows()
		for _, w := range ws {
			if strings.Contains(strings.ToLower(w.Title), strings.ToLower(title)) {
				h = hwndOf(w.ID)
				break
			}
		}
	}
	if h == 0 {
		return window{}, errors.New("no window like that")
	}
	if ic, _, _ := pIsIconic.Call(h); ic != 0 {
		pShowWindow.Call(h, swRestore)
	}
	// Windows only lets the app that had the last input move another window to the front: a tap of Alt counts.
	_ = sendInput(keyRec(keyIn{vk: 0x12}), keyRec(keyIn{vk: 0x12, flags: keyUp}))
	pBringWindowToTop.Call(h)
	pSetForegroundWindow.Call(h)
	time.Sleep(150 * time.Millisecond)
	w := describeHwnd(h)
	fg, _, _ := pGetForegroundWindow.Call()
	w.Front = fg == h
	if !w.Front {
		return w, errors.New("Windows did not let the window come to the front; click it instead")
	}
	return w, nil
}

// ---- pointer and keys ----

func (d *winDesk) pointer(action string, x, y int, holdMs int) error {
	if ok, _, err := pSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y))); ok == 0 {
		return errFrom("SetCursorPos", err)
	}
	var down, up uint32
	switch action {
	case "move":
		return nil
	case "click", "double_click":
		down, up = mouseLeftDown, mouseLeftUp
	case "right_click":
		down, up = mouseRightDown, mouseRightUp
	case "middle_click":
		down, up = mouseMidDown, mouseMidUp
	default:
		return errors.New("unknown pointer action " + action)
	}
	times := 1
	if action == "double_click" {
		times, holdMs = 2, 0
	}
	for i := 0; i < times; i++ {
		time.Sleep(30 * time.Millisecond)
		if err := sendInput(mouseRec(mouseIn{flags: down})); err != nil {
			return err
		}
		if holdMs > 0 {
			time.Sleep(time.Duration(holdMs) * time.Millisecond)
		} else {
			time.Sleep(20 * time.Millisecond)
		}
		if err := sendInput(mouseRec(mouseIn{flags: up})); err != nil {
			return err
		}
	}
	return nil
}

func (d *winDesk) scroll(x, y int, at bool, amount int, horizontal bool) error {
	if at {
		pSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y)))
		time.Sleep(30 * time.Millisecond)
	}
	flag, delta := uint32(mouseWheel), int32(-120) // positive amount = down: a negative wheel step
	if amount < 0 {
		delta = 120
	}
	if horizontal {
		flag, delta = mouseHWheel, -delta // horizontal wheel: positive = right
	}
	for i := 0; i < clampInt(abs(amount), 1, 50); i++ {
		if err := sendInput(mouseRec(mouseIn{flags: flag, mouseData: uint32(delta)})); err != nil {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil
}

type vkey struct {
	code uint16
	ext  bool
}

var winKeys = map[string]vkey{
	"enter": {0x0D, false}, "tab": {0x09, false}, "escape": {0x1B, false}, "space": {0x20, false}, "backspace": {0x08, false},
	"delete": {0x2E, true}, "insert": {0x2D, true}, "home": {0x24, true}, "end": {0x23, true}, "pageup": {0x21, true},
	"pagedown": {0x22, true}, "left": {0x25, true}, "up": {0x26, true}, "right": {0x27, true}, "down": {0x28, true},
	"print": {0x2C, false}, "capslock": {0x14, false}, "apps": {0x5D, true}, "pause": {0x13, false}, "numlock": {0x90, true},
	"scrolllock": {0x91, false}, "volumemute": {0xAD, false}, "volumedown": {0xAE, false}, "volumeup": {0xAF, false},
	"medianext": {0xB0, false}, "mediaprev": {0xB1, false}, "mediaplay": {0xB3, false},
	"ctrl": {0x11, false}, "alt": {0x12, false}, "shift": {0x10, false}, "meta": {0x5B, true},
}

// vkFor finds the key for one name; a character that needs Shift (or AltGr) on this keyboard layout says so.
func vkFor(k string) (vkey, []string, bool) {
	if v, ok := winKeys[k]; ok {
		return v, nil, true
	}
	if isFKey(k) {
		return vkey{code: uint16(0x70 + fNumber(k) - 1)}, nil, true
	}
	r := []rune(k)
	if len(r) != 1 {
		return vkey{}, nil, false
	}
	if r[0] >= 'a' && r[0] <= 'z' {
		return vkey{code: uint16(r[0] - 'a' + 'A')}, nil, true
	}
	if r[0] >= '0' && r[0] <= '9' {
		return vkey{code: uint16(r[0])}, nil, true
	}
	v, _, _ := pVkKeyScanW.Call(uintptr(r[0]))
	if int16(v) == -1 {
		return vkey{}, nil, false
	}
	var mods []string
	if v&0x100 != 0 {
		mods = append(mods, "shift")
	}
	if v&0x200 != 0 {
		mods = append(mods, "ctrl")
	}
	if v&0x400 != 0 {
		mods = append(mods, "alt")
	}
	return vkey{code: uint16(v & 0xFF)}, mods, true
}

func keyEvent(v vkey, up bool) inputRec {
	k := keyIn{vk: v.code}
	if v.ext {
		k.flags |= keyExtended
	}
	if up {
		k.flags |= keyUp
	}
	return keyRec(k)
}

func (d *winDesk) keys(combo string, holdMs int) error {
	c, ok := parseChord(combo)
	if !ok {
		return errors.New("could not read the key combination " + combo)
	}
	main, extra, ok := vkFor(c.Key)
	if !ok {
		return errors.New("this key is not on this keyboard layout: " + c.Key)
	}
	var mods []vkey
	seen := map[string]bool{}
	for _, m := range append(c.Mods, extra...) {
		if !seen[m] {
			seen[m] = true
			mods = append(mods, winKeys[m])
		}
	}
	var downs []inputRec
	for _, m := range mods {
		downs = append(downs, keyEvent(m, false))
	}
	downs = append(downs, keyEvent(main, false))
	if err := sendInput(downs...); err != nil {
		return err
	}
	if holdMs > 0 {
		time.Sleep(time.Duration(holdMs) * time.Millisecond)
	} else {
		time.Sleep(15 * time.Millisecond)
	}
	ups := []inputRec{keyEvent(main, true)}
	for i := len(mods) - 1; i >= 0; i-- {
		ups = append(ups, keyEvent(mods[i], true))
	}
	return sendInput(ups...)
}

// typeText sends the text as Unicode characters, so the keyboard layout does not matter; line breaks press Enter.
func (d *winDesk) typeText(s string) error {
	var batch []inputRec
	flush := func() error {
		err := sendInput(batch...)
		batch = batch[:0]
		time.Sleep(10 * time.Millisecond)
		return err
	}
	for _, r := range s {
		switch r {
		case '\r':
			continue
		case '\n':
			batch = append(batch, keyEvent(winKeys["enter"], false), keyEvent(winKeys["enter"], true))
		case '\t':
			batch = append(batch, keyEvent(winKeys["tab"], false), keyEvent(winKeys["tab"], true))
		default:
			for _, u := range utf16.Encode([]rune{r}) {
				batch = append(batch, keyRec(keyIn{scan: u, flags: keyUnicode}), keyRec(keyIn{scan: u, flags: keyUnicode | keyUp}))
			}
		}
		if len(batch) >= 64 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// ---- clipboard ----

func openClipboard() error {
	for i := 0; i < 20; i++ {
		if ok, _, _ := pOpenClipboard.Call(0); ok != 0 {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return errors.New("the clipboard is busy")
}

func (d *winDesk) clipGet() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClipboard(); err != nil {
		return "", err
	}
	defer pCloseClipboard.Call()
	h, _, _ := pGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", nil
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		return "", errors.New("could not read the clipboard")
	}
	defer pGlobalUnlock.Call(h)
	return windows.UTF16PtrToString(memAt(p)), nil
}

func (d *winDesk) clipSet(s string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	u := utf16.Encode([]rune(s + "\x00"))
	if err := openClipboard(); err != nil {
		return err
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	h, _, _ := pGlobalAlloc.Call(gmemMoveable, uintptr(len(u)*2))
	if h == 0 {
		return errors.New("out of memory for the clipboard")
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		pGlobalFree.Call(h)
		return errors.New("could not fill the clipboard")
	}
	copy(unsafe.Slice(memAt(p), len(u)), u)
	pGlobalUnlock.Call(h)
	if r, _, _ := pSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		pGlobalFree.Call(h)
		return errors.New("could not set the clipboard")
	}
	return nil
}

// ---- notices, opening things, questions ----

// trayBalloon is set while the tray icon exists; notices then come from it.
var trayBalloon func(title, text string) bool

func (d *winDesk) notify(title, text string) error {
	if trayBalloon != nil && trayBalloon(title, text) {
		return nil
	}
	script := `Add-Type -AssemblyName System.Windows.Forms,System.Drawing;$n=New-Object System.Windows.Forms.NotifyIcon;` +
		`$n.Icon=[System.Drawing.SystemIcons]::Information;$n.Visible=$true;$n.ShowBalloonTip(8000,$env:NT_TITLE,$env:NT_TEXT,'Info');Start-Sleep 9;$n.Dispose()`
	c, _ := shellFor("powershell", script)
	hideConsole(c)
	c.Env = append(c.Environ(), "NT_TITLE="+title, "NT_TEXT="+text)
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

func (d *winDesk) open(target string, extra []string) error {
	params := ""
	if len(extra) > 0 {
		q := make([]string, len(extra))
		for i, a := range extra {
			q[i] = syscall.EscapeArg(a)
		}
		params = strings.Join(q, " ")
	}
	var pp *uint16
	if params != "" {
		pp = utf16Ptr(params)
	}
	r, _, _ := pShellExecuteW.Call(0, uintptr(unsafe.Pointer(utf16Ptr("open"))), uintptr(unsafe.Pointer(utf16Ptr(target))), uintptr(unsafe.Pointer(pp)), 0, swShowNormal)
	if r <= 32 {
		return errors.New("Windows could not open " + target + " (code " + strconv.Itoa(int(r)) + ")")
	}
	return nil
}

func (d *winDesk) ask(title, text string, wait time.Duration) string {
	const flags = 0x4 | 0x20 | 0x40000 | 0x10000 // Yes/No, question icon, topmost, foreground
	r, _, _ := pMessageBoxTimeoutW.Call(0, uintptr(unsafe.Pointer(utf16Ptr(text))), uintptr(unsafe.Pointer(utf16Ptr(title))), flags, 0, uintptr(wait.Milliseconds()))
	switch r {
	case 6:
		return "yes"
	case 7:
		return "no"
	}
	return "none"
}

// ---- other apps' controls (UI Automation) ----

func (d *winDesk) observe(w window, max int) ([]control, error) {
	var res struct {
		Items []uiaEl `json:"items"`
		Error string  `json:"error"`
	}
	if err := d.uia.call(map[string]any{"op": "observe", "hwnd": hwndOf(w.ID), "max": clampInt(max, 1, 600)}, 45*time.Second, &res); err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, errors.New(res.Error)
	}
	out := make([]control, 0, len(res.Items))
	for _, e := range res.Items {
		out = append(out, e.control())
	}
	return out, nil
}

func (d *winDesk) pointAt(x, y int) (control, window, error) {
	var res struct {
		El    *uiaEl `json:"el"`
		Hwnd  uint64 `json:"hwnd"`
		Error string `json:"error"`
	}
	err := d.uia.call(map[string]any{"op": "point", "x": x, "y": y}, 20*time.Second, &res)
	var w window
	if err == nil && res.Hwnd != 0 {
		w = describeHwnd(uintptr(res.Hwnd))
	} else if fw, _, ferr := d.front(); ferr == nil {
		w = fw
	} else {
		return control{}, window{}, ferr
	}
	if err != nil || res.El == nil {
		return control{}, w, nil
	}
	return res.El.control(), w, nil
}

func (d *winDesk) focused() (control, error) {
	var res struct {
		El    *uiaEl `json:"el"`
		Error string `json:"error"`
	}
	if err := d.uia.call(map[string]any{"op": "focused"}, 20*time.Second, &res); err != nil {
		return control{}, err
	}
	if res.El == nil {
		return control{}, errors.New("nothing has the keyboard focus")
	}
	return res.El.control(), nil
}

func (d *winDesk) permissions() map[string]any {
	elevated := windows.GetCurrentProcessToken().IsElevated()
	return map[string]any{"ui_read": true, "elevated": elevated,
		"note": "windows of programs running as administrator only take input when this program runs as administrator too"}
}

// memAt views locked global memory (an address the system handed back) as UTF-16 text.
func memAt(addr uintptr) *uint16 { return *(**uint16)(unsafe.Pointer(&addr)) }
