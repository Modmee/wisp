package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func verdict(s step) string {
	r := judge(s)
	if r.Verdict == "never" {
		return "never:" + r.Reason
	}
	return r.Verdict
}

func TestGuardAlwaysRefused(t *testing.T) {
	for _, ask := range []bool{false, true} {
		cases := []struct {
			name string
			s    step
			want string
		}{
			{"typing into a password field", step{Action: "type", App: "chrome.exe", Title: "Sign in", Password: true, Text: "hunter2", AskFirst: ask}, "never:password_field"},
			{"pasting into a password field", step{Action: "key", App: "chrome.exe", Password: true, Keys: "ctrl+v", AskFirst: ask}, "never:password_field"},
			{"cmd+v into a password field", step{Action: "key", App: "Safari", Password: true, Keys: "Cmd+V", AskFirst: ask}, "never:password_field"},
			{"autofill a password", step{Action: "click", App: "chrome.exe", Labels: []string{"Use suggested password"}, AskFirst: ask}, "never:password_field"},
			{"blind typing on a sign-in window", step{Action: "type", App: "firefox", Title: "Sign in - Bank", Blind: true, Text: "x", AskFirst: ask}, "never:password_field"},
			{"pay now button", step{Action: "click", App: "chrome.exe", Title: "Checkout", Labels: []string{"Pay now"}, AskFirst: ask}, "never:payment"},
			{"place order by Enter", step{Action: "key", App: "chrome.exe", Labels: []string{"Place your order"}, Keys: "enter", AskFirst: ask}, "never:payment"},
			{"confirm purchase double click", step{Action: "double_click", Labels: []string{"Confirm purchase"}, AskFirst: ask}, "never:payment"},
			{"lock screen", step{Action: "click", App: "LockApp.exe", AskFirst: ask}, "never:lock_screen"},
			{"locked session", step{Action: "type", App: "notepad.exe", Locked: true, Text: "a", AskFirst: ask}, "never:lock_screen"},
			{"own window", step{Action: "click", App: "x", Own: true, AskFirst: ask}, "never:own_window"},
			{"UAC prompt", step{Action: "click", App: "consent.exe", Labels: []string{"Yes"}, AskFirst: ask}, "never:security_settings"},
			{"privacy settings page", step{Action: "click", App: "SystemSettings.exe", Title: "Settings Privacy & security", AskFirst: ask}, "never:security_settings"},
			{"macOS accessibility page", step{Action: "click", App: "System Settings", Labels: []string{"Accessibility"}, AskFirst: ask}, "never:security_settings"},
			{"open a settings URI", step{Action: "open", Target: "ms-settings:privacy-webcam", AskFirst: ask}, "never:security_settings"},
			{"password manager app", step{Action: "click", App: "1Password.exe", AskFirst: ask}, "never:password_manager"},
			{"password manager by title", step{Action: "observe", App: "chrome.exe", Title: "Bitwarden Web Vault", AskFirst: ask}, "never:password_manager"},
		}
		for _, c := range cases {
			if got := verdict(c.s); got != c.want {
				t.Errorf("ask=%v %s: got %s, want %s", ask, c.name, got, c.want)
			}
		}
	}
}

func TestGuardFullControlByDefault(t *testing.T) {
	cases := []step{
		{Action: "click", App: "chrome.exe", Title: "Gmail", Labels: []string{"Send"}},
		{Action: "key", App: "slack.exe", Title: "general", Keys: "enter"},
		{Action: "key", App: "slack.exe", Keys: "Return"},
		{Action: "type", App: "slack.exe", Text: "hello", Submit: true},
		{Action: "click", Labels: []string{"Delete"}},
		{Action: "key", Keys: "shift+delete"},
		{Action: "click", Labels: []string{"Post"}},
		{Action: "click", Labels: []string{"Uninstall"}},
		{Action: "type", App: "notepad.exe", Text: "plain text"},
		{Action: "click", App: "explorer.exe", Labels: []string{"OK"}},
		{Action: "type", App: "firefox", Title: "Search", Blind: true, Text: "weather"},
	}
	for _, s := range cases {
		if got := verdict(s); got != "go" {
			t.Errorf("default mode %+v: got %s, want go (no question)", s, got)
		}
	}
}

func TestGuardAskBeforeActing(t *testing.T) {
	asks := []step{
		{Action: "click", App: "chrome.exe", Title: "Gmail", Labels: []string{"Send"}, AskFirst: true},
		{Action: "key", App: "slack.exe", Title: "general", Keys: "enter", AskFirst: true},
		{Action: "type", App: "slack.exe", Text: "hi", Submit: true, AskFirst: true},
		{Action: "click", Labels: []string{"Delete"}, AskFirst: true},
		{Action: "key", Keys: "shift+delete", AskFirst: true},
		{Action: "key", Keys: "cmd+backspace", AskFirst: true},
		{Action: "click", Labels: []string{"Publish"}, AskFirst: true},
		{Action: "click", Labels: []string{"Book table"}, AskFirst: true},
		{Action: "right_click", Labels: []string{"Uninstall"}, AskFirst: true},
	}
	for _, s := range asks {
		r := judge(s)
		if r.Verdict != "ask" || r.Question == "" {
			t.Errorf("ask mode %+v: got %+v, want a question", s, r)
		}
	}
	goes := []step{
		{Action: "click", Labels: []string{"OK"}, AskFirst: true},
		{Action: "type", Text: "draft", AskFirst: true},
		{Action: "key", Keys: "enter", SearchBox: true, AskFirst: true},
		{Action: "key", Keys: "ctrl+c", AskFirst: true},
		{Action: "scroll", AskFirst: true},
	}
	for _, s := range goes {
		if got := verdict(s); got != "go" {
			t.Errorf("ask mode %+v: got %s, want go", s, got)
		}
	}
}

// Through the real ops: in the default mode a click on Send and an Enter go ahead with no question; with the switch on
// the person is asked, and a no stops it.
func TestStepsThroughOps(t *testing.T) {
	ctx := context.Background()
	send := control{Role: "Button", Name: "Send", Rect: box{100, 100, 40, 20}, Enabled: true}
	box1 := control{Role: "Edit", Name: "Message", Rect: box{0, 300, 600, 40}, Enabled: true, Focused: true}
	pw := control{Role: "Edit", Name: "Password", Rect: box{0, 200, 300, 30}, Enabled: true, Password: true}
	pay := control{Role: "Button", Name: "Pay now", Rect: box{400, 100, 80, 30}, Enabled: true}

	t.Run("default mode clicks and sends without asking", func(t *testing.T) {
		testHome(t, false)
		f, d := newFake()
		f.controls = []control{send, box1, pw, pay}
		f.keyFocus = box1
		wk := newWorker(newWire("", ""), d)
		obs := wk.run(ctx, "ui", args{"action": "observe"})
		if obs["ok"] != true {
			t.Fatalf("observe: %v", obs)
		}
		gen := obs["gen"]
		if o := wk.run(ctx, "ui", args{"action": "click", "i": 1.0, "gen": gen}); o["ok"] != true {
			t.Fatalf("click Send: %v", o)
		}
		if o := wk.run(ctx, "ui", args{"action": "type", "i": 2.0, "gen": gen, "text": "on my way", "submit": true}); o["ok"] != true {
			t.Fatalf("type+submit: %v", o)
		}
		if o := wk.run(ctx, "ui", args{"action": "key", "key": "enter"}); o["ok"] != true {
			t.Fatalf("enter: %v", o)
		}
		if len(f.asked) != 0 {
			t.Fatalf("asked %v in the default mode", f.asked)
		}
		did := strings.Join(f.done(), "|")
		for _, want := range []string{"click 120,110", "type on my way", "keys enter"} {
			if !strings.Contains(did, want) {
				t.Errorf("missing %q in %s", want, did)
			}
		}
	})

	t.Run("password field and payment refused", func(t *testing.T) {
		testHome(t, false)
		f, d := newFake()
		f.controls = []control{send, box1, pw, pay}
		wk := newWorker(newWire("", ""), d)
		gen := wk.run(ctx, "ui", args{"action": "observe"})["gen"]
		o := wk.run(ctx, "ui", args{"action": "type", "i": 3.0, "gen": gen, "text": "secret"})
		if o["ok"] != false || o["error"] != "refused" || o["code"] != "password_field" {
			t.Fatalf("password type: %v", o)
		}
		o = wk.run(ctx, "ui", args{"action": "click", "i": 4.0, "gen": gen})
		if o["ok"] != false || o["code"] != "payment" {
			t.Fatalf("pay click: %v", o)
		}
		// the same through raw input at the button's place
		lastMapping = mapping{Scale: 1}
		o = wk.run(ctx, "input", args{"action": "click", "x": 420.0, "y": 110.0})
		if o["ok"] != false || o["code"] != "payment" {
			t.Fatalf("pay by input: %v", o)
		}
		f.keyFocus = pw
		o = wk.run(ctx, "input", args{"action": "type", "text": "secret"})
		if o["ok"] != false || o["code"] != "password_field" {
			t.Fatalf("password by input: %v", o)
		}
		for _, d := range f.done() {
			if strings.Contains(d, "secret") || strings.HasPrefix(d, "click 420") || strings.HasPrefix(d, "click 440") {
				t.Fatalf("a refused step ran: %s", d)
			}
		}
	})

	t.Run("ask before acting asks, and no stops it", func(t *testing.T) {
		testHome(t, true)
		f, d := newFake()
		f.controls = []control{send, box1}
		f.answer = "no"
		wk := newWorker(newWire("", ""), d)
		gen := wk.run(ctx, "ui", args{"action": "observe"})["gen"]
		o := wk.run(ctx, "ui", args{"action": "click", "i": 1.0, "gen": gen})
		if o["ok"] != false || o["error"] != "declined" {
			t.Fatalf("declined click: %v", o)
		}
		if len(f.asked) != 1 || len(f.done()) != 0 {
			t.Fatalf("asked %v, did %v", f.asked, f.done())
		}
		// agent-supplied arguments cannot skip the question
		o = wk.run(ctx, "ui", args{"action": "click", "i": 1.0, "gen": gen, "allow_irreversible": true, "user_asked": "send it", "owner_text": "send it"})
		if o["error"] != "declined" {
			t.Fatalf("arguments skipped the question: %v", o)
		}
		f.answer = "yes"
		if o := wk.run(ctx, "ui", args{"action": "click", "i": 1.0, "gen": gen}); o["ok"] != true {
			t.Fatalf("allowed click: %v", o)
		}
		f.answer = ""
		if o := wk.run(ctx, "ui", args{"action": "key", "keys": "enter"}); o["error"] != "no_answer" {
			t.Fatalf("unanswered: %v", o)
		}
		// a step that is not irreversible does not ask
		before := len(f.asked)
		if o := wk.run(ctx, "ui", args{"action": "type", "i": 2.0, "gen": gen, "text": "draft"}); o["ok"] != true {
			t.Fatalf("plain type: %v", o)
		}
		if len(f.asked) != before {
			t.Fatalf("asked about a plain type")
		}
	})
}

func TestRefusalIsFailure(t *testing.T) {
	err := refusal(never("payment"), "Shop")
	var f *failure
	if !errors.As(err, &f) || f.Code != "refused" {
		t.Fatalf("got %v", err)
	}
}
