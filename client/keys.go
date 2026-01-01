package main

import (
	"strings"
)

// chord is a parsed key combination: "ctrl+shift+s" -> mods [ctrl shift], key "s". Names are the same on every OS; "meta" is
// the Windows key on Windows, Command on macOS and Super on Linux (cmd, win and super all mean it).
type chord struct {
	Mods []string
	Key  string
}

var modAliases = map[string]string{
	"ctrl": "ctrl", "control": "ctrl", "ctl": "ctrl",
	"alt": "alt", "option": "alt", "opt": "alt", "altgr": "alt",
	"shift": "shift",
	"cmd":   "meta", "command": "meta", "win": "meta", "windows": "meta", "super": "meta", "meta": "meta",
}

var keyAliases = map[string]string{
	"return": "enter", "esc": "escape", "del": "delete", "bksp": "backspace", "back": "backspace", "ins": "insert",
	"pgup": "pageup", "page_up": "pageup", "pgdn": "pagedown", "page_down": "pagedown",
	"arrowup": "up", "arrowdown": "down", "arrowleft": "left", "arrowright": "right",
	"spacebar": "space", " ": "space", "plus": "+", "minus": "-", "printscreen": "print", "prtsc": "print",
	"capslock": "capslock", "caps": "capslock", "menu": "apps", "context": "apps",
}

var namedKeys = set("enter", "tab", "escape", "space", "backspace", "delete", "insert", "home", "end", "pageup", "pagedown",
	"up", "down", "left", "right", "print", "capslock", "apps", "pause", "numlock", "scrolllock",
	"volumeup", "volumedown", "volumemute", "mediaplay", "medianext", "mediaprev")

// parseChord accepts "ctrl+c", "Cmd+Shift+4", "enter", "f5", "alt+f4", "ctrl++" (the plus key).
func parseChord(s string) (chord, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return chord{}, false
	}
	var parts []string
	if strings.HasSuffix(s, "++") {
		parts = append(strings.Split(strings.TrimSuffix(s, "++"), "+"), "+")
	} else if s == "+" {
		parts = []string{"+"}
	} else {
		parts = strings.Split(s, "+")
	}
	var c chord
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			return chord{}, false
		}
		last := i == len(parts)-1
		if m, ok := modAliases[p]; ok && !last {
			c.Mods = append(c.Mods, m)
			continue
		}
		if !last {
			return chord{}, false
		}
		if m, ok := modAliases[p]; ok { // a modifier pressed on its own ("win")
			c.Key = m
			continue
		}
		if a, ok := keyAliases[p]; ok {
			p = a
		}
		if !(namedKeys[p] || isFKey(p) || len([]rune(p)) == 1) {
			return chord{}, false
		}
		c.Key = p
	}
	return c, c.Key != ""
}

func isFKey(p string) bool {
	if len(p) < 2 || len(p) > 3 || p[0] != 'f' {
		return false
	}
	n := 0
	for _, r := range p[1:] {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	return n >= 1 && n <= 24
}

func fNumber(p string) int {
	n := 0
	for _, r := range p[1:] {
		n = n*10 + int(r-'0')
	}
	return n
}
