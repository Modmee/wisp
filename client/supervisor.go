package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultPort = 47380

// supervisor keeps the bundled server running: <install>/runtime/node <install>/server/launch.js --data <dir> --port <p>.
// It is started hidden, restarted when it dies (waiting longer each time it dies quickly) and asked to stop on quit.
// When a server for the same data folder is already up (started by hand), it is used and left alone.
type supervisor struct {
	mu       sync.Mutex
	child    *exec.Cmd
	exited   chan struct{}
	external bool
	note     string
}

// serverFiles finds node and launch.js next to this program; node may also come from the PATH.
func serverFiles() (node, launch string, err error) {
	dir := installDir()
	launch = filepath.Join(dir, "server", "launch.js")
	if !fileExists(launch) {
		return "", "", fmt.Errorf("the server files are missing (%s)", launch)
	}
	exe := "node"
	if runtime.GOOS == "windows" {
		exe = "node.exe"
	}
	node = filepath.Join(dir, "runtime", exe)
	if fileExists(node) {
		return node, launch, nil
	}
	if p, err := exec.LookPath("node"); err == nil {
		return p, launch, nil
	}
	return "", "", errors.New("no Node runtime next to the program and none on the PATH")
}

// serverUp says whether the server named in local-pair.json is alive and answering.
func serverUp(ctx context.Context) (localLink, bool) {
	l, err := readLink()
	if err != nil || l.PID == 0 {
		return l, false
	}
	code, _, err := localGet(ctx, l.URL+"/api/health", 4*time.Second)
	return l, err == nil && code == http.StatusOK
}

func portFree(p int) bool {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

func forgetPort() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	free := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_, _ = updatePrefs(func(x *prefs) { x.Port = free })
}

// pickPort keeps the saved port while it is free; otherwise it takes any free one and remembers it.
func pickPort() int {
	p := loadPrefs().Port
	if v, err := strconv.Atoi(os.Getenv(envName("PORT"))); err == nil && v > 0 && v < 65536 {
		p = v // a fixed port asked for in the environment
	}
	if p <= 0 {
		p = defaultPort
	}
	if portFree(p) {
		return p
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return p
	}
	free := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_, _ = updatePrefs(func(x *prefs) { x.Port = free })
	return free
}

func openLog(name string) *os.File {
	dir := ownFile("logs")
	_ = os.MkdirAll(dir, 0o700)
	f := filepath.Join(dir, name)
	if st, err := os.Stat(f); err == nil && st.Size() > 8<<20 {
		_ = os.Rename(f, f+".old")
	}
	out, err := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	return out
}

// run keeps the server going until ctx ends, then stops it.
func (s *supervisor) run(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		if _, up := serverUp(ctx); up {
			s.set(true, "")
			select { // someone else's server: look again later
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
			continue
		}
		s.set(false, "")
		began := time.Now()
		if err := s.spawn(); err != nil {
			s.set(false, err.Error())
			log.Printf("server not started: %v", err)
		} else {
			select {
			case <-ctx.Done():
				s.stop()
				return
			case <-s.exited:
				log.Printf("the server stopped after %s", time.Since(began).Round(time.Second))
				if s.child != nil && s.child.ProcessState != nil && s.child.ProcessState.ExitCode() == 3 {
					forgetPort() // the port was taken after all: next start takes a free one
				}
			}
		}
		if time.Since(began) > time.Minute {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if wait < 30*time.Second {
			wait *= 2
		}
	}
}

func (s *supervisor) set(external bool, note string) {
	s.mu.Lock()
	s.external, s.note = external, note
	s.mu.Unlock()
}

func (s *supervisor) spawn() error {
	node, launch, err := serverFiles()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		return err
	}
	c := exec.Command(node, launch, "--data", dataDir(), "--port", strconv.Itoa(pickPort()))
	c.Dir = filepath.Dir(launch)
	hideConsole(c)
	if lf := openLog("server.log"); lf != nil {
		c.Stdout, c.Stderr = lf, lf
		defer lf.Close() // the child has its own copy of the handle
	}
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	s.mu.Lock()
	s.child, s.exited = c, done
	s.mu.Unlock()
	go func() {
		_ = c.Wait()
		close(done)
	}()
	return nil
}

// stop asks the server to shut down cleanly, then ends its whole process tree if it is still there after ten seconds.
func (s *supervisor) stop() {
	s.mu.Lock()
	c, done := s.child, s.exited
	s.mu.Unlock()
	if c == nil || c.Process == nil {
		return
	}
	askShutdown()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		stopTree(c.Process, false)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

// askShutdown sends the stop request to the server named in local-pair.json (it needs the local token).
func askShutdown() bool {
	l, err := readLink()
	if err != nil || l.PID == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", l.URL+"/api/shutdown", strings.NewReader("{}"))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+l.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := loopClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// waitForServer waits until local-pair.json names a live server that answers.
func waitForServer(ctx context.Context, limit time.Duration) (localLink, error) {
	end := time.Now().Add(limit)
	for {
		if l, up := serverUp(ctx); up {
			return l, nil
		}
		if time.Now().After(end) {
			return localLink{}, errors.New("the server did not start; see " + ownFile(filepath.Join("logs", "server.log")))
		}
		select {
		case <-ctx.Done():
			return localLink{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *supervisor) status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string]any{"external": s.external}
	if s.child != nil && s.child.Process != nil {
		m["pid"] = s.child.Process.Pid
	}
	if s.note != "" {
		m["problem"] = s.note
	}
	return m
}
