//go:build windows

package main

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Win32 calls this program makes, loaded by name from the system folder.
var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")

	pSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	pGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	pGetDC                         = user32.NewProc("GetDC")
	pReleaseDC                     = user32.NewProc("ReleaseDC")
	pEnumWindows                   = user32.NewProc("EnumWindows")
	pIsWindowVisible               = user32.NewProc("IsWindowVisible")
	pIsIconic                      = user32.NewProc("IsIconic")
	pGetWindowTextW                = user32.NewProc("GetWindowTextW")
	pGetWindowTextLengthW          = user32.NewProc("GetWindowTextLengthW")
	pGetWindowRect                 = user32.NewProc("GetWindowRect")
	pGetWindowThreadProcessId      = user32.NewProc("GetWindowThreadProcessId")
	pGetForegroundWindow           = user32.NewProc("GetForegroundWindow")
	pSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	pShowWindow                    = user32.NewProc("ShowWindow")
	pBringWindowToTop              = user32.NewProc("BringWindowToTop")
	pGetWindow                     = user32.NewProc("GetWindow")
	pSetCursorPos                  = user32.NewProc("SetCursorPos")
	pSendInput                     = user32.NewProc("SendInput")
	pVkKeyScanW                    = user32.NewProc("VkKeyScanW")
	pOpenClipboard                 = user32.NewProc("OpenClipboard")
	pCloseClipboard                = user32.NewProc("CloseClipboard")
	pEmptyClipboard                = user32.NewProc("EmptyClipboard")
	pGetClipboardData              = user32.NewProc("GetClipboardData")
	pSetClipboardData              = user32.NewProc("SetClipboardData")
	pMessageBoxTimeoutW            = user32.NewProc("MessageBoxTimeoutW")
	pOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	pCloseDesktop                  = user32.NewProc("CloseDesktop")
	pGetUserObjectInformationW     = user32.NewProc("GetUserObjectInformationW")

	pCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	pCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	pSelectObject           = gdi32.NewProc("SelectObject")
	pBitBlt                 = gdi32.NewProc("BitBlt")
	pGetDIBits              = gdi32.NewProc("GetDIBits")
	pDeleteObject           = gdi32.NewProc("DeleteObject")
	pDeleteDC               = gdi32.NewProc("DeleteDC")

	pGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	pGlobalFree   = kernel32.NewProc("GlobalFree")
	pGlobalLock   = kernel32.NewProc("GlobalLock")
	pGlobalUnlock = kernel32.NewProc("GlobalUnlock")

	pShellExecuteW = shell32.NewProc("ShellExecuteW")

	pDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	smCxScreen        = 0
	smCyScreen        = 1
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCxVirtualScreen = 78
	smCyVirtualScreen = 79

	srcCopy    = 0x00CC0020
	captureBlt = 0x40000000

	inputMouse    = 0
	inputKeyboard = 1

	mouseMove      = 0x0001
	mouseLeftDown  = 0x0002
	mouseLeftUp    = 0x0004
	mouseRightDown = 0x0008
	mouseRightUp   = 0x0010
	mouseMidDown   = 0x0020
	mouseMidUp     = 0x0040
	mouseWheel     = 0x0800
	mouseHWheel    = 0x1000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004

	cfUnicodeText = 13
	gmemMoveable  = 0x0002

	swRestore    = 9
	swShowNormal = 1

	gwOwner = 4

	dwmCloaked = 14
)

// mouseIn and keyIn are MOUSEINPUT and KEYBDINPUT; sendInput wraps them in INPUT (type, then the union at offset 8 on
// 64-bit Windows, 40 bytes in all).
type mouseIn struct {
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type keyIn struct {
	vk, scan uint16
	flags    uint32
	time     uint32
	extra    uintptr
}

type inputRec struct {
	kind uint32
	_    uint32
	body [32]byte
}

func mouseRec(m mouseIn) inputRec {
	r := inputRec{kind: inputMouse}
	*(*mouseIn)(unsafe.Pointer(&r.body[0])) = m
	return r
}

func keyRec(k keyIn) inputRec {
	r := inputRec{kind: inputKeyboard}
	*(*keyIn)(unsafe.Pointer(&r.body[0])) = k
	return r
}

func sendInput(recs ...inputRec) error {
	if len(recs) == 0 {
		return nil
	}
	n, _, err := pSendInput.Call(uintptr(len(recs)), uintptr(unsafe.Pointer(&recs[0])), unsafe.Sizeof(recs[0]))
	if int(n) != len(recs) {
		return errFrom("SendInput (input may be blocked by a window running as administrator)", err)
	}
	return nil
}

type rect struct{ Left, Top, Right, Bottom int32 }

// dibHeader is the 40-byte header GDI expects in front of device-independent bitmap pixels.
type dibHeader struct {
	hdrBytes    uint32
	cx, cy      int32 // cy < 0: rows run top to bottom
	layers, bpp uint16
	codec       uint32 // 0 = plain uncompressed pixels
	dataBytes   uint32
	dpmX, dpmY  int32
	palUsed     uint32
	palNeeded   uint32
}

// topDownDIB describes a w x h 32-bit picture whose first row is the top one.
func topDownDIB(w, h int32) dibHeader {
	d := dibHeader{cx: w, cy: -h, layers: 1, bpp: 32}
	d.hdrBytes = uint32(unsafe.Sizeof(d))
	return d
}

func errFrom(what string, err error) error {
	if err != nil && err != syscall.Errno(0) {
		return &winErr{what: what, err: err}
	}
	return &winErr{what: what}
}

type winErr struct {
	what string
	err  error
}

func (e *winErr) Error() string {
	if e.err != nil {
		return e.what + " failed: " + e.err.Error()
	}
	return e.what + " failed"
}

func utf16Ptr(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		p, _ = windows.UTF16PtrFromString("")
	}
	return p
}
