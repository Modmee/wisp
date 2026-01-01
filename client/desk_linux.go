//go:build linux

package main

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// linuxDesk drives an X11 session with xdotool and whatever screenshot / clipboard tools are installed. Reading other apps'
// controls (ui observe) is not available on Linux; the agent works from screenshots and input there.
type linuxDesk struct{}

func newDesktop() desktop {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return noDesk{}
	}
	return linuxDesk{}
}

func (linuxDesk) kind() string { return "linux" }

func needXdotool() error {
	if os.Getenv("DISPLAY") == "" {
		return errUnsupported
	}
	if !have("xdotool") {
		return errors.New("xdotool is not installed (install it with the system's package manager)")
	}
	return nil
}

func xdo(argv ...string) (string, error) {
	if err := needXdotool(); err != nil {
		return "", err
	}
	out, err := helper(15*time.Second, "", "xdotool", argv...)
	return strings.TrimSpace(out), err
}

// ---- screen ----

func (linuxDesk) capture(display string, region *box) (shot, error) {
	dir, err := os.MkdirTemp("", "shot")
	if err != nil {
		return shot{}, err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "s.png")
	type grabber struct {
		prog string
		argv []string
	}
	list := []grabber{
		{"grim", []string{f}},
		{"import", []string{"-window", "root", "-silent", f}},
		{"maim", []string{f}},
		{"scrot", []string{"-o", f}},
		{"gnome-screenshot", []string{"-f", f}},
		{"spectacle", []string{"-b", "-n", "-f", "-o", f}},
	}
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		list = list[1:] // grim is Wayland only
	}
	var lastErr error = errUnsupported
	for _, g := range list {
		if !have(g.prog) {
			continue
		}
		if _, err := helper(20*time.Second, "", g.prog, g.argv...); err != nil {
			lastErr = err
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			lastErr = err
			continue
		}
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			lastErr = err
			continue
		}
		return cropShot(img, region), nil
	}
	return shot{}, lastErr
}

// cropShot cuts a region (in input units = pixels here) out of a full-screen picture.
func cropShot(img image.Image, region *box) shot {
	b := img.Bounds()
	if region == nil {
		return shot{Img: img, UnitW: b.Dx(), UnitH: b.Dy()}
	}
	r := image.Rect(region.X, region.Y, region.X+region.W, region.Y+region.H).Add(b.Min).Intersect(b)
	if r.Empty() {
		return shot{Img: img, UnitW: b.Dx(), UnitH: b.Dy()}
	}
	dst := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(dst, dst.Bounds(), img, r.Min, draw.Src)
	return shot{Img: dst, Origin: image.Pt(r.Min.X-b.Min.X, r.Min.Y-b.Min.Y), UnitW: r.Dx(), UnitH: r.Dy()}
}

// ---- windows ----

func (d linuxDesk) describeWindow(id string) window {
	w := window{ID: id}
	w.Title, _ = xdo("getwindowname", id)
	if p, err := xdo("getwindowpid", id); err == nil {
		w.PID, _ = strconv.Atoi(p)
		if b, err := os.ReadFile("/proc/" + p + "/comm"); err == nil {
			w.App = strings.TrimSpace(string(b))
		}
	}
	if g, err := xdo("getwindowgeometry", "--shell", id); err == nil {
		v := map[string]int{}
		for _, ln := range strings.Split(g, "\n") {
			if k, val, ok := strings.Cut(ln, "="); ok {
				v[k], _ = strconv.Atoi(val)
			}
		}
		w.Rect = box{v["X"], v["Y"], v["WIDTH"], v["HEIGHT"]}
	}
	return w
}

func (d linuxDesk) windows() ([]window, error) {
	ids, err := xdo("search", "--onlyvisible", "--name", ".")
	if err != nil && ids == "" {
		return nil, err
	}
	frontID, _ := xdo("getactivewindow")
	var out []window
	for _, id := range strings.Fields(ids) {
		if len(out) >= 80 {
			break
		}
		w := d.describeWindow(id)
		if w.Title == "" || w.Rect.W < 2 || w.Rect.H < 2 {
			continue
		}
		w.Front = id == frontID
		out = append(out, w)
	}
	return out, nil
}

func (d linuxDesk) front() (window, bool, error) {
	locked := sessionLocked()
	id, err := xdo("getactivewindow")
	if err != nil {
		return window{}, locked, err
	}
	w := d.describeWindow(id)
	w.Front = true
	return w, locked, nil
}

// sessionLocked asks logind whether this session's screen is locked.
func sessionLocked() bool {
	id := os.Getenv("XDG_SESSION_ID")
	if id == "" || !have("loginctl") {
		return false
	}
	out, err := helper(5*time.Second, "", "loginctl", "show-session", id, "-p", "LockedHint")
	return err == nil && strings.Contains(out, "LockedHint=yes")
}

func (d linuxDesk) focus(id, title string) (window, error) {
	if id == "" {
		ws, err := d.windows()
		if err != nil {
			return window{}, err
		}
		for _, w := range ws {
			if strings.Contains(strings.ToLower(w.Title), strings.ToLower(title)) {
				id = w.ID
				break
			}
		}
		if id == "" {
			return window{}, errors.New("no window with that title")
		}
	}
	if _, err := xdo("windowactivate", "--sync", id); err != nil {
		return window{}, err
	}
	return d.describeWindow(id), nil
}

// ---- pointer and keys ----

func (linuxDesk) pointer(action string, x, y int, holdMs int) error {
	if _, err := xdo("mousemove", "--sync", strconv.Itoa(x), strconv.Itoa(y)); err != nil {
		return err
	}
	btn := map[string]string{"click": "1", "double_click": "1", "right_click": "3", "middle_click": "2"}[action]
	if btn == "" {
		return nil // move
	}
	if holdMs > 0 && action != "double_click" {
		if _, err := xdo("mousedown", btn); err != nil {
			return err
		}
		time.Sleep(time.Duration(holdMs) * time.Millisecond)
		_, err := xdo("mouseup", btn)
		return err
	}
	argv := []string{"click"}
	if action == "double_click" {
		argv = append(argv, "--repeat", "2", "--delay", "80")
	}
	_, err := xdo(append(argv, btn)...)
	return err
}

func (linuxDesk) scroll(x, y int, at bool, amount int, horizontal bool) error {
	if at {
		if _, err := xdo("mousemove", "--sync", strconv.Itoa(x), strconv.Itoa(y)); err != nil {
			return err
		}
	}
	btn := "5"
	switch {
	case horizontal && amount < 0:
		btn = "6"
	case horizontal:
		btn = "7"
	case amount < 0:
		btn = "4"
	}
	n := clampInt(abs(amount), 1, 50)
	_, err := xdo("click", "--repeat", strconv.Itoa(n), "--delay", "30", btn)
	return err
}

var xKeys = map[string]string{
	"enter": "Return", "tab": "Tab", "escape": "Escape", "space": "space", "backspace": "BackSpace", "delete": "Delete",
	"insert": "Insert", "home": "Home", "end": "End", "pageup": "Prior", "pagedown": "Next", "up": "Up", "down": "Down",
	"left": "Left", "right": "Right", "print": "Print", "capslock": "Caps_Lock", "apps": "Menu", "pause": "Pause",
	"numlock": "Num_Lock", "scrolllock": "Scroll_Lock", "volumeup": "XF86AudioRaiseVolume", "volumedown": "XF86AudioLowerVolume",
	"volumemute": "XF86AudioMute", "mediaplay": "XF86AudioPlay", "medianext": "XF86AudioNext", "mediaprev": "XF86AudioPrev",
	"ctrl": "ctrl", "alt": "alt", "shift": "shift", "meta": "super",
	"+": "plus", "-": "minus", "=": "equal", ",": "comma", ".": "period", "/": "slash", "\\": "backslash", ";": "semicolon",
	"'": "apostrophe", "[": "bracketleft", "]": "bracketright", "`": "grave", " ": "space",
}

func xChord(combo string) (string, error) {
	c, ok := parseChord(combo)
	if !ok {
		return "", errors.New("could not read the key combination " + combo)
	}
	var parts []string
	for _, m := range c.Mods {
		parts = append(parts, xKeys[m])
	}
	k := c.Key
	switch {
	case xKeys[k] != "":
		k = xKeys[k]
	case isFKey(k):
		k = "F" + strconv.Itoa(fNumber(k))
	}
	return strings.Join(append(parts, k), "+"), nil
}

func (linuxDesk) keys(combo string, holdMs int) error {
	k, err := xChord(combo)
	if err != nil {
		return err
	}
	if holdMs > 0 {
		if _, err := xdo("keydown", k); err != nil {
			return err
		}
		time.Sleep(time.Duration(holdMs) * time.Millisecond)
		_, err = xdo("keyup", k)
		return err
	}
	_, err = xdo("key", "--clearmodifiers", k)
	return err
}

func (linuxDesk) typeText(s string) error {
	if err := needXdotool(); err != nil {
		return err
	}
	_, err := helper(time.Duration(30+len(s)/20)*time.Second, "", "xdotool", "type", "--delay", "8", "--", s)
	return err
}

// ---- clipboard, notices, opening things, questions ----

func (linuxDesk) clipGet() (string, error) {
	switch {
	case os.Getenv("WAYLAND_DISPLAY") != "" && have("wl-paste"):
		return helper(10*time.Second, "", "wl-paste", "--no-newline")
	case have("xclip"):
		return helper(10*time.Second, "", "xclip", "-selection", "clipboard", "-o")
	case have("xsel"):
		return helper(10*time.Second, "", "xsel", "--clipboard", "--output")
	}
	return "", errors.New("no clipboard tool (install xclip, xsel or wl-clipboard)")
}

func (linuxDesk) clipSet(s string) error {
	var err error
	switch {
	case os.Getenv("WAYLAND_DISPLAY") != "" && have("wl-copy"):
		_, err = helper(10*time.Second, s, "wl-copy")
	case have("xclip"):
		_, err = helper(10*time.Second, s, "xclip", "-selection", "clipboard", "-i")
	case have("xsel"):
		_, err = helper(10*time.Second, s, "xsel", "--clipboard", "--input")
	default:
		err = errors.New("no clipboard tool (install xclip, xsel or wl-clipboard)")
	}
	return err
}

func (linuxDesk) notify(title, text string) error {
	if !have("notify-send") {
		return errors.New("notify-send is not installed")
	}
	_, err := helper(10*time.Second, "", "notify-send", "--app-name="+brandName, title, text)
	return err
}

func (linuxDesk) open(target string, extra []string) error {
	if len(extra) > 0 || (!strings.Contains(target, "/") && !strings.Contains(target, ":") && have(target)) {
		c := newCommand(target, extra...)
		detachGroup(c)
		if err := c.Start(); err != nil {
			return err
		}
		go c.Wait()
		return nil
	}
	opener := firstHave("xdg-open", "gio")
	if opener == "" {
		return errors.New("xdg-open is not installed")
	}
	argv := []string{target}
	if opener == "gio" {
		argv = []string{"open", target}
	}
	c := newCommand(opener, argv...)
	detachGroup(c)
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

func (linuxDesk) observe(window, int) ([]control, error) { return nil, errUnsupported }

// pointAt: Linux cannot read controls, but the guard still needs the window under the point (lock screen, own window).
func (d linuxDesk) pointAt(x, y int) (control, window, error) {
	w, _, err := d.front()
	if err != nil {
		return control{}, window{}, err
	}
	return control{}, w, nil
}

func (linuxDesk) focused() (control, error) { return control{}, errUnsupported }

func (linuxDesk) ask(title, text string, wait time.Duration) string {
	secs := strconv.Itoa(int(wait.Seconds()))
	var err error
	switch {
	case have("zenity"):
		_, err = helper(wait+5*time.Second, "", "zenity", "--question", "--title="+title, "--text="+text, "--timeout="+secs, "--ok-label=Yes", "--cancel-label=No")
	case have("kdialog"):
		_, err = helper(wait, "", "kdialog", "--title", title, "--yesno", text)
	default:
		return "none"
	}
	switch code := exitCode(err); {
	case err == nil:
		return "yes"
	case code == 1:
		return "no"
	default: // 5 = zenity's timeout, -2 = past the deadline, anything else = the dialog could not be shown
		return "none"
	}
}

func (linuxDesk) permissions() map[string]any {
	session := "x11"
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		session = "wayland"
	}
	return map[string]any{
		"session": session, "xdotool": have("xdotool"), "screenshot_tool": firstHave("grim", "import", "maim", "scrot", "gnome-screenshot", "spectacle"),
		"clipboard_tool": firstHave("wl-copy", "xclip", "xsel"), "ui_read": false,
	}
}
