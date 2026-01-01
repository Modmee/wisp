package main

import (
	"image"
	"image/color"
	"sync"
	"testing"
	"time"
)

// fakeDesk is a desktop that records what was done to it.
type fakeDesk struct {
	mu       sync.Mutex
	win      window
	locked   bool
	controls []control
	keyFocus control
	answer   string // what ask returns
	asked    []string
	did      []string
	clip     string
}

func (f *fakeDesk) record(s string) { f.mu.Lock(); f.did = append(f.did, s); f.mu.Unlock() }

func (f *fakeDesk) done() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.did...)
}

func (f *fakeDesk) kind() string { return "fake" }
func (f *fakeDesk) capture(display string, region *box) (shot, error) {
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(10, 10, color.RGBA{255, 0, 0, 255})
	if region != nil {
		return shot{Img: img, Origin: image.Pt(region.X, region.Y), UnitW: region.W, UnitH: region.H}, nil
	}
	return shot{Img: img, UnitW: 800, UnitH: 400}, nil // a 2x screen: units are twice the picture's pixels
}
func (f *fakeDesk) windows() ([]window, error) {
	return []window{f.win, {ID: "9", Title: "Notes", App: "notes.exe", Rect: box{0, 0, 300, 300}}}, nil
}
func (f *fakeDesk) front() (window, bool, error) { return f.win, f.locked, nil }
func (f *fakeDesk) focus(id, title string) (window, error) {
	f.record("focus " + id + title)
	return f.win, nil
}
func (f *fakeDesk) pointer(action string, x, y int, holdMs int) error {
	f.record(action + " " + itoa(x) + "," + itoa(y) + " hold=" + itoa(holdMs))
	return nil
}
func (f *fakeDesk) scroll(x, y int, at bool, amount int, horizontal bool) error {
	f.record("scroll " + itoa(amount))
	return nil
}
func (f *fakeDesk) keys(combo string, holdMs int) error { f.record("keys " + combo); return nil }
func (f *fakeDesk) typeText(s string) error             { f.record("type " + s); return nil }
func (f *fakeDesk) clipGet() (string, error)            { return f.clip, nil }
func (f *fakeDesk) clipSet(s string) error              { f.clip = s; return nil }
func (f *fakeDesk) notify(title, text string) error     { f.record("notify " + text); return nil }
func (f *fakeDesk) open(target string, extra []string) error {
	f.record("open " + target)
	return nil
}
func (f *fakeDesk) observe(w window, max int) ([]control, error) { return f.controls, nil }
func (f *fakeDesk) pointAt(x, y int) (control, window, error) {
	for _, c := range f.controls {
		r := c.Rect
		if x >= r.X && y >= r.Y && x < r.X+r.W && y < r.Y+r.H {
			return c, f.win, nil
		}
	}
	return control{}, f.win, nil
}
func (f *fakeDesk) focused() (control, error) { return f.keyFocus, nil }
func (f *fakeDesk) ask(title, text string, wait time.Duration) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, text)
	if f.answer == "" {
		return "none"
	}
	return f.answer
}
func (f *fakeDesk) permissions() map[string]any { return map[string]any{"fake": true} }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// testHome points the data folder at a fresh temporary folder and sets the ask switch.
func testHome(t *testing.T, ask bool) {
	t.Helper()
	t.Setenv(envName("DATA_DIR"), t.TempDir())
	if _, err := updatePrefs(func(p *prefs) { p.AskBeforeActing = ask }); err != nil {
		t.Fatal(err)
	}
}

func newFake() (*fakeDesk, desktop) {
	f := &fakeDesk{win: window{ID: "5", Title: "Chat - Messenger", App: "messenger.exe", PID: 4242, Rect: box{0, 0, 800, 400}, Front: true}}
	return f, f
}
