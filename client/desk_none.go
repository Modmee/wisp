package main

import "time"

// noDesk is the desktop when there is no screen to act on (a server without a display, or tests): every desktop op answers
// "unsupported", the shell and file ops still work.
type noDesk struct{}

func (noDesk) kind() string                              { return "none" }
func (noDesk) capture(string, *box) (shot, error)        { return shot{}, errUnsupported }
func (noDesk) windows() ([]window, error)                { return nil, errUnsupported }
func (noDesk) front() (window, bool, error)              { return window{}, false, errUnsupported }
func (noDesk) focus(string, string) (window, error)      { return window{}, errUnsupported }
func (noDesk) pointer(string, int, int, int) error       { return errUnsupported }
func (noDesk) scroll(int, int, bool, int, bool) error    { return errUnsupported }
func (noDesk) keys(string, int) error                    { return errUnsupported }
func (noDesk) typeText(string) error                     { return errUnsupported }
func (noDesk) clipGet() (string, error)                  { return "", errUnsupported }
func (noDesk) clipSet(string) error                      { return errUnsupported }
func (noDesk) notify(string, string) error               { return errUnsupported }
func (noDesk) open(string, []string) error               { return errUnsupported }
func (noDesk) observe(window, int) ([]control, error)    { return nil, errUnsupported }
func (noDesk) pointAt(int, int) (control, window, error) { return control{}, window{}, errUnsupported }
func (noDesk) focused() (control, error)                 { return control{}, errUnsupported }
func (noDesk) ask(string, string, time.Duration) string  { return "none" }
func (noDesk) permissions() map[string]any               { return map[string]any{} }
