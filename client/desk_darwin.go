//go:build darwin

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// macDesk works through osascript (JavaScript for Automation): System Events for windows and controls, the CoreGraphics
// bridge for the pointer and keys, screencapture for pictures. Input units are points (a Retina picture has twice as many
// pixels as there are points).
type macDesk struct {
	mu    sync.Mutex
	cache []control // the front window's controls, read for pointAt
	from  string
	at    time.Time
}

func newDesktop() desktop { return &macDesk{} }

func (*macDesk) kind() string { return "macos" }

// jxa runs a JavaScript for Automation script; its run(argv) gets p (the JSON of params) and returns a JSON string.
func jxa(script string, p any, wait time.Duration, out any) error {
	raw, _ := json.Marshal(p)
	res, err := helper(wait, "function run(argv){var p=JSON.parse(argv[0]);"+script+"}", "osascript", "-l", "JavaScript", "-", string(raw))
	if err != nil {
		return macHint(err)
	}
	if out == nil {
		return nil
	}
	res = strings.TrimSpace(res)
	if res == "" {
		return errors.New("no answer from osascript")
	}
	return json.Unmarshal([]byte(res), out)
}

// macHint turns the usual permission errors into a sentence the person can act on.
func macHint(err error) error {
	m := err.Error()
	switch {
	case strings.Contains(m, "-1719") || strings.Contains(m, "-25211") || strings.Contains(m, "assistive"):
		return fmt.Errorf("%s needs Accessibility permission: System Settings > Privacy & Security > Accessibility (%v)", brandName, err)
	case strings.Contains(m, "-1743"):
		return fmt.Errorf("%s needs Automation permission for System Events: System Settings > Privacy & Security > Automation (%v)", brandName, err)
	}
	return err
}

// ---- screen ----

func (d *macDesk) capture(display string, region *box) (shot, error) {
	dir, err := os.MkdirTemp("", "shot")
	if err != nil {
		return shot{}, err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "s.png")
	argv := []string{"-x", "-t", "png"}
	if region != nil {
		argv = append(argv, "-R", fmt.Sprintf("%d,%d,%d,%d", region.X, region.Y, region.W, region.H))
	} else if n, err := strconv.Atoi(display); err == nil && n > 0 {
		argv = append(argv, "-D", strconv.Itoa(n))
	}
	if _, err := helper(30*time.Second, "", "screencapture", append(argv, f)...); err != nil {
		return shot{}, err
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return shot{}, errors.New("no picture was made; " + brandName + " may need Screen Recording permission (System Settings > Privacy & Security)")
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return shot{}, err
	}
	s := shot{Img: img}
	if region != nil {
		s.Origin.X, s.Origin.Y, s.UnitW, s.UnitH = region.X, region.Y, region.W, region.H
		return s, nil
	}
	var size [2]float64
	if err := jxa(`ObjC.import('AppKit');var f=$.NSScreen.mainScreen.frame;return JSON.stringify([f.size.width,f.size.height]);`, nil, 10*time.Second, &size); err != nil || size[0] <= 0 {
		s.UnitW, s.UnitH = img.Bounds().Dx(), img.Bounds().Dy()
		return s, nil
	}
	s.UnitW, s.UnitH = int(size[0]), int(size[1])
	return s, nil
}

// ---- windows ----

type macWin struct {
	App   string  `json:"app"`
	PID   int     `json:"pid"`
	Index int     `json:"index"`
	Title string  `json:"title"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
	Front bool    `json:"front"`
}

func (m macWin) window() window {
	return window{ID: fmt.Sprintf("%d:%d", m.PID, m.Index), Title: m.Title, App: m.App, PID: m.PID, Front: m.Front,
		Rect: box{int(m.X), int(m.Y), int(m.W), int(m.H)}}
}

const jsWindows = `
var se=Application('System Events');var out=[];
var procs=se.processes.whose({visible:true})();
for(var i=0;i<procs.length;i++){var pr=procs[i];var front=false,name='',pid=0;
 try{name=pr.name();pid=pr.unixId();front=pr.frontmost();}catch(e){continue;}
 if(p.frontOnly&&!front)continue;
 var ws=[];try{ws=pr.windows();}catch(e){}
 for(var k=0;k<ws.length&&k<30;k++){var w=ws[k];
  try{var pos=w.position(),sz=w.size();out.push({app:name,pid:pid,index:k,title:w.name()||'',x:pos[0],y:pos[1],w:sz[0],h:sz[1],front:front&&k===0});}catch(e){}}
 if(p.frontOnly&&ws.length===0)out.push({app:name,pid:pid,index:-1,title:'',x:0,y:0,w:0,h:0,front:true});
}
return JSON.stringify(out);`

func (d *macDesk) windows() ([]window, error) {
	var list []macWin
	if err := jxa(jsWindows, map[string]any{"frontOnly": false}, 30*time.Second, &list); err != nil {
		return nil, err
	}
	out := make([]window, 0, len(list))
	for _, m := range list {
		out = append(out, m.window())
	}
	return out, nil
}

const jsLocked = `
ObjC.import('CoreGraphics');var locked=false;
try{var d=ObjC.castRefToObject($.CGSessionCopyCurrentDictionary());var v=d.objectForKey('CGSSessionScreenIsLocked');locked=!!(v&&v.boolValue);}catch(e){}
return JSON.stringify(locked);`

func (d *macDesk) front() (window, bool, error) {
	var locked bool
	_ = jxa(jsLocked, nil, 10*time.Second, &locked)
	var list []macWin
	if err := jxa(jsWindows, map[string]any{"frontOnly": true}, 20*time.Second, &list); err != nil {
		return window{}, locked, err
	}
	if len(list) == 0 {
		return window{}, locked, errors.New("no app is in front")
	}
	w := list[0].window()
	if strings.EqualFold(w.App, "loginwindow") || strings.EqualFold(w.App, "ScreenSaverEngine") {
		locked = true
	}
	return w, locked, nil
}

const jsFocus = `
var se=Application('System Events');var hit=null;
var procs=se.processes.whose({visible:true})();
for(var i=0;i<procs.length&&!hit;i++){var pr=procs[i];var pid=0;try{pid=pr.unixId();}catch(e){continue;}
 var ws=[];try{ws=pr.windows();}catch(e){}
 for(var k=0;k<ws.length;k++){var t='';try{t=ws[k].name()||'';}catch(e){}
  if((p.pid&&pid===p.pid&&k===p.index)||(!p.pid&&p.title&&t.toLowerCase().indexOf(p.title)>=0)){
   pr.frontmost=true;try{ws[k].actions.byName('AXRaise').perform();}catch(e){}
   var pos=ws[k].position(),sz=ws[k].size();hit={app:pr.name(),pid:pid,index:k,title:t,x:pos[0],y:pos[1],w:sz[0],h:sz[1],front:true};break;}}}
return JSON.stringify(hit);`

func (d *macDesk) focus(id, title string) (window, error) {
	p := map[string]any{"title": strings.ToLower(title)}
	if pid, idx, ok := strings.Cut(id, ":"); ok {
		p["pid"], _ = strconv.Atoi(pid)
		p["index"], _ = strconv.Atoi(idx)
	}
	var hit *macWin
	if err := jxa(jsFocus, p, 20*time.Second, &hit); err != nil {
		return window{}, err
	}
	if hit == nil {
		return window{}, errors.New("no window like that")
	}
	return hit.window(), nil
}

// ---- pointer and keys (CoreGraphics events) ----

const jsMouse = `
ObjC.import('CoreGraphics');
var pt={x:p.x,y:p.y};var post=function(t,b){var e=$.CGEventCreateMouseEvent(null,t,pt,b);if(p.clicks>1)$.CGEventSetIntegerValueField(e,$.kCGMouseEventClickState,p.n);$.CGEventPost($.kCGHIDEventTap,e);};
var kinds={left:[$.kCGEventLeftMouseDown,$.kCGEventLeftMouseUp,$.kCGMouseButtonLeft],right:[$.kCGEventRightMouseDown,$.kCGEventRightMouseUp,$.kCGMouseButtonRight],middle:[$.kCGEventOtherMouseDown,$.kCGEventOtherMouseUp,$.kCGMouseButtonCenter]};
var e0=$.CGEventCreateMouseEvent(null,$.kCGEventMouseMoved,pt,$.kCGMouseButtonLeft);$.CGEventPost($.kCGHIDEventTap,e0);
if(p.button){var k=kinds[p.button];for(var i=1;i<=p.clicks;i++){p.n=i;delay(0.02);post(k[0],k[2]);if(p.hold>0)delay(p.hold/1000);else delay(0.03);post(k[1],k[2]);}}
return 'true';`

func (d *macDesk) pointer(action string, x, y int, holdMs int) error {
	button, clicks := map[string]string{"click": "left", "double_click": "left", "right_click": "right", "middle_click": "middle"}[action], 1
	if action == "double_click" {
		clicks, holdMs = 2, 0
	}
	return jxa(jsMouse, map[string]any{"x": x, "y": y, "button": button, "clicks": clicks, "hold": holdMs}, 20*time.Second, nil)
}

const jsScroll = `
ObjC.import('CoreGraphics');
if(p.at){var m=$.CGEventCreateMouseEvent(null,$.kCGEventMouseMoved,{x:p.x,y:p.y},$.kCGMouseButtonLeft);$.CGEventPost($.kCGHIDEventTap,m);delay(0.05);}
for(var i=0;i<p.n;i++){var e=p.horizontal?$.CGEventCreateScrollWheelEvent2(null,0,2,0,p.step,0):$.CGEventCreateScrollWheelEvent2(null,0,1,p.step,0,0);$.CGEventPost($.kCGHIDEventTap,e);delay(0.03);}
return 'true';`

func (d *macDesk) scroll(x, y int, at bool, amount int, horizontal bool) error {
	step := -1 // CoreGraphics: positive lines scroll up / left
	if amount < 0 {
		step = 1
	}
	return jxa(jsScroll, map[string]any{"x": x, "y": y, "at": at, "n": clampInt(abs(amount), 1, 50), "step": step, "horizontal": horizontal}, 20*time.Second, nil)
}

// macKeyCodes: virtual key codes of a US layout.
var macKeyCodes = map[string]int{
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12, "w": 13, "e": 14, "r": 15,
	"y": 16, "t": 17, "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25, "7": 26, "-": 27, "8": 28, "0": 29,
	"]": 30, "o": 31, "u": 32, "[": 33, "i": 34, "p": 35, "enter": 36, "l": 37, "j": 38, "'": 39, "k": 40, ";": 41, "\\": 42,
	",": 43, "/": 44, "n": 45, "m": 46, ".": 47, "tab": 48, "space": 49, "`": 50, "backspace": 51, "escape": 53,
	"meta": 55, "shift": 56, "capslock": 57, "alt": 58, "ctrl": 59, "volumeup": 72, "volumedown": 73, "volumemute": 74,
	"insert": 114, "home": 115, "pageup": 116, "delete": 117, "end": 119, "pagedown": 121,
	"left": 123, "right": 124, "down": 125, "up": 126,
}

var macFKeys = []int{122, 120, 99, 118, 96, 97, 98, 100, 101, 109, 103, 111, 105, 107, 113, 106, 64, 79, 80, 90}

var macFlags = map[string]int64{"shift": 0x20000, "ctrl": 0x40000, "alt": 0x80000, "meta": 0x100000}

const jsKey = `
ObjC.import('CoreGraphics');
var down=$.CGEventCreateKeyboardEvent(null,p.code,true),up=$.CGEventCreateKeyboardEvent(null,p.code,false);
$.CGEventSetFlags(down,p.flags);$.CGEventSetFlags(up,p.flags);
$.CGEventPost($.kCGHIDEventTap,down);delay(p.hold>0?p.hold/1000:0.02);$.CGEventPost($.kCGHIDEventTap,up);
return 'true';`

func (d *macDesk) keys(combo string, holdMs int) error {
	c, ok := parseChord(combo)
	if !ok {
		return errors.New("could not read the key combination " + combo)
	}
	var flags int64
	for _, m := range c.Mods {
		flags |= macFlags[m]
	}
	code, ok := macKeyCodes[c.Key]
	if !ok && isFKey(c.Key) && fNumber(c.Key) <= len(macFKeys) {
		code, ok = macFKeys[fNumber(c.Key)-1], true
	}
	if !ok && c.Key == "+" {
		code, ok, flags = 24, true, flags|macFlags["shift"]
	}
	if !ok {
		return errors.New("this key is not known on macOS: " + c.Key)
	}
	return jxa(jsKey, map[string]any{"code": code, "flags": flags, "hold": holdMs}, 20*time.Second, nil)
}

// typeText: System Events types plain text; anything else goes through the clipboard (then the old clipboard comes back).
const jsType = `Application('System Events').keystroke(p.text);return 'true';`

func (d *macDesk) typeText(s string) error {
	plain := true
	for _, r := range s {
		if r > 126 || (r < 32 && r != '\n' && r != '\t') {
			plain = false
			break
		}
	}
	if plain && len(s) <= 400 {
		for _, part := range strings.SplitAfter(s, "\n") {
			line := strings.TrimSuffix(part, "\n")
			if line != "" {
				if err := jxa(jsType, map[string]any{"text": line}, time.Duration(20+len(line)/10)*time.Second, nil); err != nil {
					return err
				}
			}
			if strings.HasSuffix(part, "\n") {
				if err := d.keys("enter", 0); err != nil {
					return err
				}
			}
		}
		return nil
	}
	old, _ := d.clipGet()
	if err := d.clipSet(s); err != nil {
		return err
	}
	err := d.keys("meta+v", 0)
	time.Sleep(300 * time.Millisecond)
	_ = d.clipSet(old)
	return err
}

// ---- clipboard, notices, opening things, questions ----

func (d *macDesk) clipGet() (string, error) { return helperUTF8("pbpaste", "") }

func (d *macDesk) clipSet(s string) error {
	_, err := helperUTF8("pbcopy", s)
	return err
}

// helperUTF8 runs pbcopy/pbpaste with a UTF-8 locale so text other than ASCII survives.
func helperUTF8(name, stdin string) (string, error) {
	c := exec.Command(name)
	c.Env = append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	return out.String(), err
}

func (d *macDesk) notify(title, text string) error {
	return jxa(`var a=Application.currentApplication();a.includeStandardAdditions=true;a.displayNotification(p.text,{withTitle:p.title});return 'true';`,
		map[string]any{"title": title, "text": text}, 15*time.Second, nil)
}

func (d *macDesk) open(target string, extra []string) error {
	argv := []string{target}
	isApp := strings.HasSuffix(strings.ToLower(target), ".app") || (!strings.Contains(target, "/") && !strings.Contains(target, ":") && !strings.Contains(target, "."))
	if isApp {
		argv = []string{"-a", target}
	}
	if len(extra) > 0 {
		argv = append(argv, "--args")
		argv = append(argv, extra...)
	}
	_, err := helper(30*time.Second, "", "open", argv...)
	return err
}

const jsAsk = `
var a=Application.currentApplication();a.includeStandardAdditions=true;a.activate();
try{var r=a.displayDialog(p.text,{withTitle:p.title,buttons:['No','Yes'],defaultButton:'Yes',givingUpAfter:p.secs});
 return JSON.stringify(r.gaveUp?'none':(r.buttonReturned==='Yes'?'yes':'no'));}catch(e){return JSON.stringify('no');}`

func (d *macDesk) ask(title, text string, wait time.Duration) string {
	var ans string
	if err := jxa(jsAsk, map[string]any{"title": title, "text": text, "secs": int(wait.Seconds())}, wait+10*time.Second, &ans); err != nil {
		return "none"
	}
	return ans
}

// ---- reading other apps' controls ----

type macEl struct {
	Role    string  `json:"role"`
	Sub     string  `json:"sub"`
	Name    string  `json:"name"`
	Desc    string  `json:"desc"`
	Value   string  `json:"value"`
	Ident   string  `json:"ident"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	W       float64 `json:"w"`
	H       float64 `json:"h"`
	Enabled bool    `json:"enabled"`
	Focused bool    `json:"focused"`
	Depth   int     `json:"depth"`
}

func (e macEl) control() control {
	name := e.Name
	if name == "" {
		name = e.Desc
	}
	c := control{Role: strings.TrimPrefix(e.Role, "AX"), Name: name, Value: e.Value, Ident: e.Ident, Enabled: e.Enabled,
		Focused: e.Focused, Depth: e.Depth, Rect: box{int(e.X), int(e.Y), int(e.W), int(e.H)}}
	c.Password = e.Sub == "AXSecureTextField" || e.Role == "AXSecureTextField"
	if c.Password {
		c.Value = ""
	}
	return c
}

const jsElementFields = `
var attr=function(el,n){try{return el.attributes.byName(n).value();}catch(e){return null;}};
var info=function(el,depth){var r={role:'',sub:'',name:'',desc:'',value:'',ident:'',x:0,y:0,w:0,h:0,enabled:true,focused:false,depth:depth};
 try{r.role=el.role()||'';}catch(e){}
 r.sub=attr(el,'AXSubrole')||'';
 try{r.name=el.name()||'';}catch(e){} if(!r.name)r.name=attr(el,'AXTitle')||'';
 try{r.desc=el.description()||'';}catch(e){} if(r.desc===r.role.replace('AX','').toLowerCase())r.desc='';
 r.ident=attr(el,'AXIdentifier')||'';
 if(r.sub!=='AXSecureTextField'){var v=attr(el,'AXValue');if(v!==null&&typeof v!=='object')r.value=String(v).slice(0,200);}
 try{var pos=el.position(),sz=el.size();r.x=pos[0];r.y=pos[1];r.w=sz[0];r.h=sz[1];}catch(e){}
 try{r.enabled=el.enabled();}catch(e){}
 r.focused=!!attr(el,'AXFocused');
 return r;};`

const jsObserve = jsElementFields + `
var se=Application('System Events');var pr=null;
if(p.pid){var l=se.processes.whose({unixId:p.pid})();if(l.length)pr=l[0];}
if(!pr){var f=se.processes.whose({frontmost:true})();if(f.length)pr=f[0];}
if(!pr)return JSON.stringify([]);
var ws=pr.windows();var w=ws[p.index>=0&&p.index<ws.length?p.index:0];if(!w)return JSON.stringify([]);
var out=[];var t0=Date.now();
var walk=function(el,depth){if(out.length>=p.max||depth>p.depth||Date.now()-t0>p.ms)return;
 var kids=[];try{kids=el.uiElements();}catch(e){return;}
 for(var i=0;i<kids.length&&out.length<p.max;i++){var r=info(kids[i],depth);
  if(r.w>0&&r.h>0&&(r.name||r.desc||r.value||r.ident||p.roles.indexOf(r.role)>=0))out.push(r);
  walk(kids[i],depth+1);}};
walk(w,0);
return JSON.stringify(out);`

var macActionRoles = []string{"AXButton", "AXTextField", "AXTextArea", "AXCheckBox", "AXRadioButton", "AXPopUpButton", "AXMenuButton", "AXLink", "AXComboBox", "AXSearchField", "AXSlider", "AXTab", "AXMenuItem", "AXCell", "AXSecureTextField"}

func (d *macDesk) readControls(w window, max int) ([]control, error) {
	p := map[string]any{"max": clampInt(max, 1, 600), "depth": 25, "ms": 20000, "roles": macActionRoles, "index": 0}
	if pid, idx, ok := strings.Cut(w.ID, ":"); ok {
		p["pid"], _ = strconv.Atoi(pid)
		p["index"], _ = strconv.Atoi(idx)
	}
	var els []macEl
	if err := jxa(jsObserve, p, 40*time.Second, &els); err != nil {
		return nil, err
	}
	out := make([]control, 0, len(els))
	for _, e := range els {
		out = append(out, e.control())
	}
	d.mu.Lock()
	d.cache, d.from, d.at = out, w.ID, time.Now()
	d.mu.Unlock()
	return out, nil
}

func (d *macDesk) observe(w window, max int) ([]control, error) { return d.readControls(w, max) }

// pointAt: the smallest control of the front window that covers the point (macOS has no hit test through osascript).
func (d *macDesk) pointAt(x, y int) (control, window, error) {
	w, _, err := d.front()
	if err != nil {
		return control{}, window{}, err
	}
	d.mu.Lock()
	items, fresh := d.cache, d.from == w.ID && time.Since(d.at) < 5*time.Second
	d.mu.Unlock()
	if !fresh {
		if items, err = d.readControls(w, 400); err != nil {
			return control{}, w, nil // the window is still known; the guard works with that
		}
	}
	best, found := control{}, false
	for _, c := range items {
		r := c.Rect
		if x >= r.X && y >= r.Y && x < r.X+r.W && y < r.Y+r.H && (!found || r.W*r.H < best.Rect.W*best.Rect.H) {
			best, found = c, true
		}
	}
	return best, w, nil
}

const jsFocused = jsElementFields + `
var se=Application('System Events');var f=se.processes.whose({frontmost:true})();if(!f.length)return JSON.stringify(null);
var el=null;try{el=f[0].attributes.byName('AXFocusedUIElement').value();}catch(e){}
return JSON.stringify(el?info(el,0):null);`

func (d *macDesk) focused() (control, error) {
	var e *macEl
	if err := jxa(jsFocused, nil, 15*time.Second, &e); err != nil {
		return control{}, err
	}
	if e == nil {
		return control{}, errors.New("nothing has the keyboard focus")
	}
	return e.control(), nil
}

const jsTrust = `
ObjC.import('ApplicationServices');ObjC.import('CoreGraphics');
var r={accessibility:false,screen_recording:false};
try{r.accessibility=!!$.AXIsProcessTrusted();}catch(e){}
try{r.screen_recording=!!$.CGPreflightScreenCaptureAccess();}catch(e){}
return JSON.stringify(r);`

func (d *macDesk) permissions() map[string]any {
	var r map[string]any
	if err := jxa(jsTrust, nil, 10*time.Second, &r); err != nil || r == nil {
		r = map[string]any{"error": "could not read the permission state"}
	}
	r["ui_read"] = true
	r["where"] = "System Settings > Privacy & Security > Accessibility and Screen Recording"
	return r
}
