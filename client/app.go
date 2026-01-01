package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// The program: `<command>` starts the server and the desktop hands (and opens the chat unless --background);
// `<command> stop` stops both. See usage().
func main() {
	os.Exit(cli(os.Args[1:]))
}

func usage() string {
	c := brandCommand
	return fmt.Sprintf(`%[1]s %[2]s

  %[3]s                 start %[1]s (the local server and the desktop hands) and open the chat
  %[3]s --background    start without opening the chat (used at login)
  %[3]s open            open the chat in the browser
  %[3]s stop            stop %[1]s
  %[3]s status          show whether it is running
  %[3]s ask on|off      Ask before acting: on = ask before sends, deletes and other steps that cannot be undone
                        (off by default: full control, no questions)
  %[3]s login on|off    start at login
  %[3]s version

Data folder: %[4]s
`, brandName, appVersion, c, dataDir())
}

func cli(argv []string) int {
	attachConsole()
	cmd, rest := "", []string{}
	background := false
	for _, a := range argv {
		switch {
		case a == "--background" || a == "-b":
			background = true
		case strings.HasPrefix(a, "-") && cmd == "":
			cmd = strings.TrimLeft(a, "-")
		case cmd == "":
			cmd = a
		default:
			rest = append(rest, a)
		}
	}
	switch cmd {
	case "", "start", "run":
		return runAll(!background)
	case "stop":
		return cmdStop()
	case "open":
		if err := openChat(); err != nil {
			say(err.Error())
			return 1
		}
		return 0
	case "status":
		return cmdStatus()
	case "ask":
		return cmdSwitch(rest, "Ask before acting", func(p *prefs, on bool) { p.AskBeforeActing = on })
	case "login":
		return cmdSwitch(rest, "Start at login", func(p *prefs, on bool) { p.StartAtLogin = on })
	case "version", "v":
		say(brandName + " " + appVersion)
		return 0
	case "help", "h":
		say(usage())
		return 0
	}
	say("unknown command " + cmd + "\n\n" + usage())
	return 2
}

// say prints to the terminal when there is one; the Windows build has no console of its own, so it shows a box instead.
func say(s string) {
	if !hasConsole() {
		showMessage(brandName, s)
		return
	}
	fmt.Println(strings.TrimRight(s, "\n"))
}

// ---- one copy at a time ----

type pidRecord struct {
	PID     int    `json:"pid"`
	Started string `json:"started"`
}

func pidPath() string  { return ownFile("client.pid") }
func stopPath() string { return ownFile("stop.request") }

// runningCopy is the pid of another live copy of this program, or 0.
func runningCopy() int {
	var r pidRecord
	b, err := os.ReadFile(pidPath())
	if err != nil || json.Unmarshal(b, &r) != nil || r.PID == os.Getpid() {
		return 0
	}
	if processAlive(r.PID) {
		return r.PID
	}
	return 0
}

func writePid() error {
	if err := os.MkdirAll(ownDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(pidRecord{PID: os.Getpid(), Started: time.Now().UTC().Format(time.RFC3339)})
	return os.WriteFile(pidPath(), b, 0o600)
}

// ---- the running program ----

type appState struct {
	ctx    context.Context
	cancel context.CancelFunc
	sup    *supervisor
	wk     *worker
	once   sync.Once
}

// quit ends everything: the hands stop taking work and the server is asked to stop.
func (a *appState) quit() { a.once.Do(a.cancel) }

func runAll(openIt bool) int {
	if pid := runningCopy(); pid != 0 {
		if openIt {
			if err := openChat(); err != nil {
				say(err.Error())
				return 1
			}
		}
		return 0
	}
	if err := writePid(); err != nil {
		say("cannot write to " + ownDir() + ": " + err.Error())
		return 1
	}
	defer os.Remove(pidPath())
	_ = os.Remove(stopPath())
	if lf := openLog("client.log"); lf != nil {
		var w io.Writer = lf
		if hasConsole() {
			w = io.MultiWriter(lf, os.Stderr)
		}
		log.SetOutput(w)
		defer lf.Close()
	}
	log.Printf("%s %s starting (data %s)", brandName, appVersion, dataDir())

	ctx, cancel := context.WithCancel(context.Background())
	a := &appState{ctx: ctx, cancel: cancel, sup: &supervisor{}}
	a.wk = newWorker(newWire("", ""), newDesktop())
	onSignal(a.quit)
	go watchStopRequest(ctx, a.quit)
	go a.watchPrefs()

	supDone := make(chan struct{})
	go func() {
		a.sup.run(ctx)
		close(supDone)
	}()
	go a.connect()
	if openIt {
		go func() {
			if _, err := waitForServer(ctx, 90*time.Second); err == nil {
				if err := openChat(); err != nil {
					log.Printf("open chat: %v", err)
				}
			}
		}()
	}

	runUI(a) // returns when the person quits (tray) or the context ends
	a.quit()
	select {
	case <-supDone:
	case <-time.After(20 * time.Second):
	}
	log.Printf("stopped")
	return 0
}

// connect finds the server, says hello and takes work, again and again for as long as the program runs.
func (a *appState) connect() {
	ctx := a.ctx
	for ctx.Err() == nil {
		l, err := waitForServer(ctx, 2*time.Minute)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("%v", err)
			}
			continue
		}
		a.wk.w.setLink(l.URL, l.Token)
		if err := a.announce(); err != nil {
			log.Printf("hello: %v", err)
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		log.Printf("connected to %s", l.URL)
		err = a.wk.serve(ctx)
		if ctx.Err() == nil {
			log.Printf("connection: %v", err)
			sleepCtx(ctx, 2*time.Second)
		}
	}
}

// announce tells the server what this machine can do and which switches are set. It runs again whenever a switch changes.
func (a *appState) announce() error {
	_, err := a.wk.w.hello(a.ctx, a.wk.capabilities())
	if err != nil {
		return err
	}
	return a.wk.w.setControl(a.ctx, false, !askMode())
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// watchStopRequest: `<command> stop` from another terminal (or the installer) leaves a file; the running copy sees it.
func watchStopRequest(ctx context.Context, quit func()) {
	for ctx.Err() == nil {
		if fileExists(stopPath()) {
			_ = os.Remove(stopPath())
			log.Printf("stop requested")
			quit()
			return
		}
		sleepCtx(ctx, time.Second)
	}
}

// watchPrefs re-announces when the switches change from the command line (the tray calls announce itself).
func (a *appState) watchPrefs() {
	last := modTime(prefsPath())
	for a.ctx.Err() == nil {
		sleepCtx(a.ctx, 3*time.Second)
		if m := modTime(prefsPath()); !m.Equal(last) {
			last = m
			if err := a.announce(); err != nil {
				log.Printf("announce: %v", err)
			}
		}
	}
}

func modTime(p string) time.Time {
	if st, err := os.Stat(p); err == nil {
		return st.ModTime()
	}
	return time.Time{}
}

// ---- commands ----

func cmdStop() int {
	pid := runningCopy()
	if pid == 0 {
		if askShutdown() {
			say("stopping the server")
			return 0
		}
		say(brandName + " is not running")
		return 0
	}
	if err := os.WriteFile(stopPath(), []byte("stop"), 0o600); err != nil {
		say(err.Error())
		return 1
	}
	for i := 0; i < 60; i++ {
		if !processAlive(pid) {
			say(brandName + " stopped")
			return 0
		}
		time.Sleep(500 * time.Millisecond)
	}
	say(brandName + " is still stopping")
	return 1
}

func cmdStatus() int {
	l, up := serverUp(context.Background())
	p := loadPrefs()
	lines := []string{}
	if pid := runningCopy(); pid != 0 {
		lines = append(lines, fmt.Sprintf("desktop hands: running (pid %d)", pid))
	} else {
		lines = append(lines, "desktop hands: not running")
	}
	if up {
		lines = append(lines, "server: running at "+l.URL)
	} else {
		lines = append(lines, "server: not running")
	}
	mode := "full control (no questions)"
	if p.AskBeforeActing {
		mode = "ask before sends, deletes and steps that cannot be undone"
	}
	lines = append(lines, "mode: "+mode, fmt.Sprintf("start at login: %v", p.StartAtLogin), "data: "+dataDir())
	say(strings.Join(lines, "\n"))
	return 0
}

func cmdSwitch(rest []string, name string, set func(*prefs, bool)) int {
	if len(rest) != 1 || (rest[0] != "on" && rest[0] != "off") {
		say("say on or off")
		return 2
	}
	on := rest[0] == "on"
	p, err := updatePrefs(func(p *prefs) { set(p, on) })
	if err != nil {
		say(err.Error())
		return 1
	}
	if name == "Start at login" {
		if err := setAutostart(p.StartAtLogin); err != nil {
			say(err.Error())
			return 1
		}
	}
	say(name + ": " + rest[0] + noteRestart())
	return 0
}

func noteRestart() string {
	if runningCopy() != 0 {
		return " (the running copy picks it up in a few seconds)"
	}
	return ""
}

// openChat opens the chat page logged in: with a one-use ticket when the server gives one, else with the local token.
func openChat() error {
	l, up := serverUp(context.Background())
	if !up {
		return errors.New(brandName + " is not running; start it with: " + brandCommand)
	}
	addr := l.chatAddress()
	w := newWire(l.URL, l.Token)
	if t, err := w.ticket(context.Background()); err == nil {
		addr = l.ticketAddress(t)
	}
	return openBrowser(addr)
}

func openBrowser(u string) error {
	switch runtime.GOOS {
	case "windows":
		return newDesktop().open(u, nil)
	case "darwin":
		_, err := helper(20*time.Second, "", "open", u)
		return err
	}
	opener := firstHave("xdg-open", "gio", "sensible-browser")
	if opener == "" {
		return errors.New("no browser opener found; open the chat page from " + filepath.Join(dataDir(), "local-pair.json"))
	}
	argv := []string{u}
	if opener == "gio" {
		argv = []string{"open", u}
	}
	c := newCommand(opener, argv...)
	detachGroup(c)
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}
