package main

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"time"
)

// desktop is what each OS provides for screenshots, windows, pointer and keys, the clipboard, reading other apps' controls and
// asking the person a question. Coordinates are "input units": the units the pointer functions take (physical pixels on
// Windows and Linux, points on macOS).
type desktop interface {
	kind() string
	capture(display string, region *box) (shot, error)
	windows() ([]window, error)
	front() (window, bool, error) // the window in front, and whether the session is locked
	focus(id, title string) (window, error)
	pointer(action string, x, y int, holdMs int) error // move, click, double_click, right_click, middle_click
	scroll(x, y int, at bool, amount int, horizontal bool) error
	keys(combo string, holdMs int) error
	typeText(s string) error
	clipGet() (string, error)
	clipSet(s string) error
	notify(title, text string) error
	open(target string, extra []string) error
	observe(w window, max int) ([]control, error)
	pointAt(x, y int) (control, window, error)
	focused() (control, error)
	ask(title, text string, wait time.Duration) string // "yes", "no" or "none"
	permissions() map[string]any
}

var errUnsupported = errors.New("not supported on this system")

type box struct{ X, Y, W, H int }

func (b box) center() (int, int) { return b.X + b.W/2, b.Y + b.H/2 }

type window struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	App   string `json:"app"`
	PID   int    `json:"pid,omitempty"`
	Rect  box    `json:"-"`
	Front bool   `json:"front,omitempty"`
}

func (w window) public() map[string]any {
	return map[string]any{"id": w.ID, "title": w.Title, "app": w.App, "x": w.Rect.X, "y": w.Rect.Y, "w": w.Rect.W, "h": w.Rect.H, "front": w.Front}
}

// control is one element read from another app's window.
type control struct {
	Role     string
	Name     string
	Value    string
	Ident    string
	Rect     box
	Password bool
	Enabled  bool
	Focused  bool
	Depth    int
}

func (c control) labels() []string {
	var l []string
	for _, s := range []string{c.Name, c.Ident} {
		if s != "" {
			l = append(l, s)
		}
	}
	return l
}

// shot is a captured image plus where it sits: Origin and UnitW/UnitH are in input units.
type shot struct {
	Img    image.Image
	Origin image.Point
	UnitW  int
	UnitH  int
}

// span maps output cell k of n onto the source range [lo, hi) of a side `full` long starting at `base` (never empty).
func span(k, n, full, base int) (int, int) {
	lo, hi := base+k*full/n, base+(k+1)*full/n
	return lo, max(hi, lo+1)
}

// shrink scales an image down to at most limit pixels wide; each output pixel is the mean of the source pixels it covers.
func shrink(src image.Image, limit int) image.Image {
	area := src.Bounds()
	inW, inH := area.Dx(), area.Dy()
	if limit < 1 || inW <= limit {
		return src
	}
	outW, outH := limit, max(1, inH*limit/inW)
	out := image.NewRGBA(image.Rect(0, 0, outW, outH))
	// raw 8-bit RGBA rows can be read directly (alpha is ignored: screenshots are opaque)
	var raw []byte
	var pitch int
	if im, ok := src.(*image.RGBA); ok {
		raw, pitch = im.Pix, im.Stride
	} else if im, ok := src.(*image.NRGBA); ok {
		raw, pitch = im.Pix, im.Stride
	}
	var sum [3]uint32
	for oy := 0; oy < outH; oy++ {
		top, bottom := span(oy, outH, inH, area.Min.Y)
		for ox := 0; ox < outW; ox++ {
			left, right := span(ox, outW, inW, area.Min.X)
			sum = [3]uint32{}
			count := uint32((bottom - top) * (right - left))
			for sy := top; sy < bottom; sy++ {
				if raw == nil {
					for sx := left; sx < right; sx++ {
						cr, cg, cb, _ := src.At(sx, sy).RGBA()
						sum[0] += cr >> 8
						sum[1] += cg >> 8
						sum[2] += cb >> 8
					}
					continue
				}
				at := (sy-area.Min.Y)*pitch + (left-area.Min.X)*4
				for k := 0; k < right-left; k++ {
					px := raw[at+4*k : at+4*k+3]
					sum[0] += uint32(px[0])
					sum[1] += uint32(px[1])
					sum[2] += uint32(px[2])
				}
			}
			out.Pix[oy*out.Stride+ox*4], out.Pix[oy*out.Stride+ox*4+1], out.Pix[oy*out.Stride+ox*4+2], out.Pix[oy*out.Stride+ox*4+3] =
				uint8(sum[0]/count), uint8(sum[1]/count), uint8(sum[2]/count), 255
		}
	}
	return out
}

func encodeImage(img image.Image, asPNG bool, quality int) ([]byte, string, error) {
	var buf bytes.Buffer
	if asPNG {
		err := png.Encode(&buf, img)
		return buf.Bytes(), "image/png", err
	}
	err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
	return buf.Bytes(), "image/jpeg", err
}
