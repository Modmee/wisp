package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer answers the desktop client's routes the way the local server does: ops handed out once by a long poll,
// results posted whole or in parts (size and checksum checked), and file transfers both ways.
type fakeServer struct {
	t       *testing.T
	token   string
	mu      sync.Mutex
	queue   []map[string]any
	results map[string]map[string]any
	parts   map[string]map[int][]byte
	got     chan string
	hello   map[string]any
	control map[string]any
	outFile []byte            // what xfer GET serves
	in      map[string][]byte // what xfer PUT received
	partHit int
}

func newFakeServer(t *testing.T) (*fakeServer, *httptest.Server) {
	f := &fakeServer{t: t, token: "tok_" + strings.Repeat("a", 30), results: map[string]map[string]any{}, parts: map[string]map[int][]byte{},
		got: make(chan string, 100), in: map[string][]byte{}}
	return f, httptest.NewServer(f)
}

func (f *fakeServer) push(id, op string, a map[string]any) {
	f.mu.Lock()
	f.queue = append(f.queue, map[string]any{"id": id, "op": op, "args": a})
	f.mu.Unlock()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	p := r.URL.Path
	const base = "/api/hands"
	switch {
	case r.Method == "POST" && p == base+"/hello":
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		f.hello = b
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "agent_name": "Test", "server_time": time.Now().UTC().Format(time.RFC3339)})
	case p == base+"/control":
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		f.control = b
		f.mu.Unlock()
		writeJSON(w, 200, b)
	case r.Method == "POST" && p == base+"/ticket":
		writeJSON(w, 200, map[string]any{"ticket": "tkt", "path": "/"})
	case r.Method == "GET" && p == base+"/ops":
		wait, _ := strconv.Atoi(r.URL.Query().Get("wait"))
		end := time.Now().Add(time.Duration(min(wait, 2)) * time.Second)
		for {
			f.mu.Lock()
			items := f.queue
			f.queue = nil
			f.mu.Unlock()
			if len(items) > 0 || time.Now().After(end) {
				if items == nil {
					items = []map[string]any{}
				}
				writeJSON(w, 200, map[string]any{"items": items, "at": time.Now().UTC().Format(time.RFC3339)})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	case r.Method == "POST" && p == base+"/result/part":
		id := r.URL.Query().Get("id")
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		b, _ := io.ReadAll(r.Body)
		if len(b) > 1024*1024 {
			writeJSON(w, 413, map[string]any{"error": "too_big"})
			return
		}
		f.mu.Lock()
		if f.parts[id] == nil {
			f.parts[id] = map[int][]byte{}
		}
		f.parts[id][off] = b
		f.partHit++
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
	case r.Method == "POST" && p == base+"/result":
		id := r.URL.Query().Get("id")
		raw, _ := io.ReadAll(r.Body)
		var res map[string]any
		if err := json.Unmarshal(raw, &res); err != nil {
			writeJSON(w, 400, map[string]any{"error": "bad_json"})
			return
		}
		if ps, ok := res["parts"].(map[string]any); ok {
			f.mu.Lock()
			pm := f.parts[id]
			f.mu.Unlock()
			var offs []int
			for o := range pm {
				offs = append(offs, o)
			}
			sort.Ints(offs)
			var whole []byte
			for _, o := range offs {
				whole = append(whole, pm[o]...)
			}
			sum := sha256.Sum256(whole)
			if float64(len(whole)) != ps["size"] || hex.EncodeToString(sum[:]) != ps["sha256"] {
				writeJSON(w, 400, map[string]any{"error": "size", "message": "parts do not add up"})
				return
			}
			res = nil
			if err := json.Unmarshal(whole, &res); err != nil {
				writeJSON(w, 400, map[string]any{"error": "bad_json"})
				return
			}
		}
		f.mu.Lock()
		f.results[id] = res
		f.mu.Unlock()
		f.got <- id
		writeJSON(w, 200, map[string]any{"ok": true})
	case r.Method == "GET" && strings.HasPrefix(p, base+"/xfer/"):
		from := 0
		if rg := r.Header.Get("Range"); rg != "" {
			fmt.Sscanf(rg, "bytes=%d-", &from)
		}
		if from >= len(f.outFile) && len(f.outFile) > 0 {
			w.WriteHeader(416)
			return
		}
		code := 200
		if from > 0 {
			code = 206
		}
		w.Header().Set("content-length", strconv.Itoa(len(f.outFile)-from))
		w.WriteHeader(code)
		_, _ = w.Write(f.outFile[from:])
	case r.Method == "PUT" && strings.HasPrefix(p, base+"/xfer/"):
		id := strings.TrimPrefix(p, base+"/xfer/")
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if off != len(f.in[id]) {
			writeJSON(w, 409, map[string]any{"error": "offset", "message": fmt.Sprintf("expected offset %d", len(f.in[id]))})
			return
		}
		f.in[id] = append(f.in[id], b...)
		writeJSON(w, 200, map[string]any{"size": len(f.in[id])})
	default:
		writeJSON(w, 404, map[string]any{"error": "not_found"})
	}
}

// TestProtocolRoundTrip replays every op the agent's pc tool can send and checks each answer comes back whole.
func TestProtocolRoundTrip(t *testing.T) {
	testHome(t, false)
	srv, hs := newFakeServer(t)
	defer hs.Close()
	fd, d := newFake()
	fd.controls = []control{{Role: "Button", Name: "Save", Rect: box{10, 10, 50, 20}, Enabled: true}}
	wk := newWorker(newWire(hs.URL, srv.token), d)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := &appState{ctx: ctx, cancel: cancel, wk: wk}
	if err := a.announce(); err != nil {
		t.Fatalf("hello: %v", err)
	}
	caps, _ := srv.hello["caps"].(map[string]any)
	if caps == nil || caps["os"] != runtime.GOOS || caps["full_control"] != true {
		t.Fatalf("hello caps: %v", srv.hello)
	}
	if srv.control["trusted"] != true || srv.control["paused"] != false {
		t.Fatalf("control: %v", srv.control)
	}
	if tk, err := wk.w.ticket(ctx); err != nil || tk != "tkt" {
		t.Fatalf("ticket: %q %v", tk, err)
	}

	go wk.serve(ctx)

	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	big := filepath.Join(dir, "big.txt")
	var sb strings.Builder
	for i := 0; sb.Len() < 2_500_000; i++ {
		fmt.Fprintf(&sb, "line %d of a long file with some text so the answer needs several parts\n", i)
	}
	if err := os.WriteFile(big, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.outFile = bytes.Repeat([]byte("pushed-bytes "), 200000) // 2.6 MB
	pushSum := sha256.Sum256(srv.outFile)
	pullSrc := filepath.Join(dir, "pull-me.bin")
	_ = os.WriteFile(pullSrc, bytes.Repeat([]byte{7, 8, 9}, 700000), 0o600)

	echo := "echo hello"
	if runtime.GOOS == "windows" {
		echo = "Write-Output hello"
	}
	patch := "*** Begin Patch\n*** Update File: notes.txt\n@@\n-beta\n+gamma\n*** End Patch\n"

	type check func(map[string]any) string
	hasKey := func(keys ...string) check {
		return func(r map[string]any) string {
			for _, k := range keys {
				if _, ok := r[k]; !ok {
					return "missing " + k
				}
			}
			return ""
		}
	}
	steps := []struct {
		op   string
		args map[string]any
		ok   bool
		chk  check
	}{
		{"status", map[string]any{}, true, hasKey("running", "version", "full_control")},
		{"info", map[string]any{}, true, hasKey("caps")},
		{"exec", map[string]any{"cmd": echo, "timeout": 30.0}, true, func(r map[string]any) string {
			if !strings.Contains(fmt.Sprint(r["stdout"]), "hello") || r["exit_code"] != 0.0 {
				return fmt.Sprint("exec gave ", r)
			}
			return ""
		}},
		{"write", map[string]any{"path": file, "content": "alpha\nbeta\n"}, true, hasKey("path")},
		{"read", map[string]any{"path": file}, true, func(r map[string]any) string {
			if !strings.Contains(fmt.Sprint(r["content"]), "beta") {
				return fmt.Sprint("read gave ", r)
			}
			return ""
		}},
		{"edit", map[string]any{"path": file, "old": "alpha", "new": "ALPHA"}, true, nil},
		{"apply_patch", map[string]any{"cwd": dir, "patch": patch}, true, nil},
		{"read", map[string]any{"path": file}, true, func(r map[string]any) string {
			if c := fmt.Sprint(r["content"]); !strings.Contains(c, "ALPHA") || !strings.Contains(c, "gamma") {
				return "edit/patch not applied: " + c
			}
			return ""
		}},
		{"checkpoints", map[string]any{}, true, nil},
		{"undo", map[string]any{}, true, nil},
		{"ls", map[string]any{"path": dir}, true, nil},
		{"glob", map[string]any{"path": dir, "pattern": "*.txt"}, true, nil},
		{"grep", map[string]any{"path": dir, "pattern": "ALPHA|alpha", "glob": "*.txt"}, true, nil},
		{"read", map[string]any{"path": big, "limit": 100000.0}, true, hasKey("content")}, // over a part: goes up in parts
		{"bg_start", map[string]any{"cmd": echo}, true, hasKey("id")},
		{"bg_list", map[string]any{}, true, hasKey("jobs")},
		{"screenshot", map[string]any{"max_width": 300.0}, true, func(r map[string]any) string {
			if r["mime"] != "image/jpeg" || r["b64"] == "" || r["width"] != 300.0 || r["src_width"] != 800.0 {
				return fmt.Sprint("screenshot: ", r["mime"], r["width"], r["src_width"])
			}
			return ""
		}},
		{"windows", map[string]any{}, true, hasKey("windows")},
		{"focus", map[string]any{"title": "notes"}, true, nil},
		{"open", map[string]any{"target": "https://example.org"}, true, nil},
		{"clipboard_set", map[string]any{"text": "copied"}, true, nil},
		{"clipboard_get", map[string]any{}, true, func(r map[string]any) string {
			if fmt.Sprint(r["text"]) != "copied" {
				return fmt.Sprint("clipboard: ", r)
			}
			return ""
		}},
		{"notify", map[string]any{"title": "t", "text": "done"}, true, nil},
		{"input", map[string]any{"action": "move", "x": 10.0, "y": 10.0}, true, nil},
		{"input", map[string]any{"action": "click", "x": 30.0, "y": 15.0, "hold_ms": 300.0}, true, nil},
		{"input", map[string]any{"action": "key", "keys": "ctrl+s", "hold_ms": 50.0}, true, nil},
		{"input", map[string]any{"action": "scroll", "amount": 3.0}, true, nil},
		{"input", map[string]any{"action": "type", "text": "hello"}, true, nil},
		{"ui", map[string]any{"action": "observe", "owner_text": "save it", "user_asked": "save it", "agent_name": "Test"}, true, hasKey("controls", "gen")},
		{"ui", map[string]any{"action": "click", "i": 1.0, "owner_text": "save it", "agent_name": "Test"}, true, nil},
		{"ui", map[string]any{"action": "scroll", "direction": "up", "amount": 2.0}, true, nil},
		{"ui", map[string]any{"action": "key", "key": "escape"}, true, nil},
		{"local_http", map[string]any{"url": "http://example.org/"}, false, nil}, // not this machine: refused
		{"xfer_get", map[string]any{"xfer": "x_in", "dest": filepath.Join(dir, "pushed.bin"), "size": float64(len(srv.outFile)), "sha256": hex.EncodeToString(pushSum[:])}, true, hasKey("path")},
		{"xfer_put", map[string]any{"xfer": "x_out", "path": pullSrc, "max_size": 2e9}, true, hasKey("size", "sha256")},
		{"no_such_op", map[string]any{}, false, nil},
	}
	if runtime.GOOS != "windows" {
		steps = append(steps, struct {
			op   string
			args map[string]any
			ok   bool
			chk  check
		}{"exec", map[string]any{"cmd": "echo hi", "shell": "sh"}, true, nil})
	}

	results := map[string]map[string]any{}
	for i, s := range steps {
		id := fmt.Sprintf("op_%02d", i)
		srv.push(id, s.op, s.args)
		select {
		case got := <-srv.got:
			if got != id {
				t.Fatalf("result for %s came back for %s", got, id)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("no result for %s %v", s.op, s.args)
		}
		srv.mu.Lock()
		r := srv.results[id]
		srv.mu.Unlock()
		results[id] = r
		if ok, _ := r["ok"].(bool); ok != s.ok {
			t.Errorf("%s %v: ok=%v (%v %v)", s.op, s.args, r["ok"], r["error"], r["note"])
			continue
		}
		if !s.ok {
			if r["error"] == nil || r["error"] == "" {
				t.Errorf("%s: failure without an error code: %v", s.op, r)
			}
			continue
		}
		if s.chk != nil {
			if msg := s.chk(r); msg != "" {
				t.Errorf("%s: %s", s.op, msg)
			}
		}
	}
	if srv.partHit < 2 {
		t.Errorf("the big read did not go up in parts (%d parts)", srv.partHit)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pushed.bin")); err != nil || !bytes.Equal(b, srv.outFile) {
		t.Errorf("pushed file differs (%v)", err)
	}
	want, _ := os.ReadFile(pullSrc)
	if !bytes.Equal(srv.in["x_out"], want) {
		t.Errorf("pulled file differs: %d vs %d bytes", len(srv.in["x_out"]), len(want))
	}
	// the hold went through to the pointer
	if !strings.Contains(strings.Join(fd.done(), "|"), "hold=300") {
		t.Errorf("hold_ms lost: %v", fd.done())
	}
	// every op the server's pc tool lists is known to the client
	for _, op := range []string{"status", "info", "exec", "read", "write", "edit", "ls", "glob", "grep", "apply_patch", "undo", "checkpoints",
		"bg_start", "bg_read", "bg_kill", "bg_list", "screenshot", "open", "clipboard_get", "clipboard_set", "notify", "windows",
		"focus", "input", "ui", "local_http", "xfer_get", "xfer_put"} {
		if wk.ops[op] == nil {
			t.Errorf("op %s is not handled", op)
		}
	}
}

// A wrong token makes serve stop with errAuth so the program reads local-pair.json again.
func TestProtocolBadToken(t *testing.T) {
	testHome(t, false)
	srv, hs := newFakeServer(t)
	defer hs.Close()
	_, d := newFake()
	wk := newWorker(newWire(hs.URL, "wrong"), d)
	_ = srv
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := wk.serve(ctx); err == nil || !strings.Contains(err.Error(), errAuth.Error()) {
		t.Fatalf("serve with a bad token: %v", err)
	}
}

func TestLinkIsLoopbackOnly(t *testing.T) {
	testHome(t, false)
	_ = os.MkdirAll(dataDir(), 0o700)
	write := func(v any) {
		b, _ := json.Marshal(v)
		_ = os.WriteFile(linkPath(), b, 0o600)
	}
	write(map[string]any{"url": "http://10.0.0.5:47380", "token": "abc"})
	if _, err := readLink(); err == nil {
		t.Fatal("a link to another machine was accepted")
	}
	write(map[string]any{"url": "http://127.0.0.1:47380", "token": "abc", "pid": 12, "login_url": "http://127.0.0.1:47380/#token=abc"})
	l, err := readLink()
	if err != nil || l.chatAddress() != "http://127.0.0.1:47380/#token=abc" || l.ticketAddress("t1") != "http://127.0.0.1:47380/#ticket=t1" {
		t.Fatalf("link %+v %v", l, err)
	}
}

func TestChords(t *testing.T) {
	for in, want := range map[string]string{"ctrl+s": "ctrl|s", "Cmd+Shift+4": "meta,shift|4", "enter": "|enter", "Return": "|enter", "alt+f4": "alt|f4", "ctrl++": "ctrl|+", "win": "|meta"} {
		c, ok := parseChord(in)
		got := strings.Join(c.Mods, ",") + "|" + c.Key
		if !ok || got != want {
			t.Errorf("%s: got %s (%v), want %s", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "ctrl+", "foo+bar", "ctrl+nosuchkey"} {
		if _, ok := parseChord(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}
