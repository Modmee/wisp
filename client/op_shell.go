package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const outputCap = 1 << 20 // per stream, per exec

// capped keeps the first n bytes written to it and counts the rest.
type capped struct {
	mu    sync.Mutex
	buf   []byte
	limit int
	total int64
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total += int64(len(p))
	if room := c.limit - len(c.buf); room > 0 {
		if len(p) > room {
			c.buf = append(c.buf, p[:room]...)
		} else {
			c.buf = append(c.buf, p...)
		}
	}
	return len(p), nil
}

func (c *capped) text() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.ToValidUTF8(string(c.buf), "�"), c.total > int64(len(c.buf))
}

func workDir(a args) (string, error) {
	dir := expandHome(a.str("cwd"))
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return "", fail("bad_cwd", "no such folder: "+dir)
	}
	return dir, nil
}

func (wk *worker) opExec(ctx context.Context, a args) (map[string]any, error) {
	script := a.str("cmd")
	if strings.TrimSpace(script) == "" {
		return nil, fail("bad_args", "cmd is required")
	}
	dir, err := workDir(a)
	if err != nil {
		return nil, err
	}
	limit := time.Duration(clampInt(a.integer("timeout", 120), 1, 3600)) * time.Second
	c, shell := shellFor(a.str("shell"), script)
	c.Dir = dir
	detachGroup(c)
	out, errOut := &capped{limit: outputCap}, &capped{limit: outputCap}
	c.Stdout, c.Stderr = out, errOut
	if in := a.str("stdin"); in != "" {
		c.Stdin = strings.NewReader(in)
	}
	start := time.Now()
	if err := c.Start(); err != nil {
		return nil, fail("start_failed", err.Error())
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	timedOut := false
	select {
	case err = <-done:
	case <-time.After(limit):
		timedOut = true
		stopTree(c.Process, false)
		err = <-done
	case <-ctx.Done():
		stopTree(c.Process, false)
		err = <-done
		timedOut = true
	}
	code := processCode(err)
	so, soCut := out.text()
	se, seCut := errOut.text()
	res := map[string]any{"exit_code": code, "stdout": so, "stderr": se, "shell": shell, "cwd": dir, "ms": time.Since(start).Milliseconds()}
	if soCut || seCut {
		res["truncated"] = true
	}
	if timedOut {
		res["timed_out"] = true
		res["note"] = fmt.Sprintf("stopped after %s; use bg_start for long jobs", limit)
	}
	return res, nil
}

// ---- background jobs ----------------------------------------------------------------------------------------------------

type job struct {
	ID      string
	Cmd     string
	Dir     string
	Started time.Time
	Log     string
	proc    *os.Process
	mu      sync.Mutex
	ended   bool
	code    int
	endedAt time.Time
	readAt  int64
}

type jobTable struct {
	mu   sync.Mutex
	next int
	all  map[string]*job
	dir  string
}

func newJobTable() *jobTable { return &jobTable{all: map[string]*job{}, dir: ownFile("jobs")} }

func (t *jobTable) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.all)
}

func (t *jobTable) get(id string) (*job, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	j := t.all[id]
	if j == nil {
		return nil, fail("not_found", "no background job "+id+" (bg_list shows them)")
	}
	return j, nil
}

func (j *job) state() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	m := map[string]any{"id": j.ID, "cmd": j.Cmd, "cwd": j.Dir, "started": j.Started.UTC().Format(time.RFC3339), "running": !j.ended}
	if j.proc != nil {
		m["pid"] = j.proc.Pid
	}
	if j.ended {
		m["exit_code"] = j.code
		m["ended"] = j.endedAt.UTC().Format(time.RFC3339)
	}
	return m
}

func (wk *worker) opBgStart(ctx context.Context, a args) (map[string]any, error) {
	script := a.str("cmd")
	if strings.TrimSpace(script) == "" {
		return nil, fail("bad_args", "cmd is required")
	}
	dir, err := workDir(a)
	if err != nil {
		return nil, err
	}
	t := wk.jobs
	t.mu.Lock()
	t.next++
	id := fmt.Sprintf("job%d-%d", t.next, time.Now().Unix()%100000)
	t.mu.Unlock()
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return nil, err
	}
	logPath := filepath.Join(t.dir, id+".log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	c, _ := shellFor(a.str("shell"), script)
	c.Dir = dir
	detachGroup(c)
	c.Stdout, c.Stderr = f, f
	if err := c.Start(); err != nil {
		f.Close()
		return nil, fail("start_failed", err.Error())
	}
	j := &job{ID: id, Cmd: script, Dir: dir, Started: time.Now(), Log: logPath, proc: c.Process}
	t.mu.Lock()
	t.all[id] = j
	t.mu.Unlock()
	go func() {
		code := processCode(c.Wait())
		f.Close()
		j.mu.Lock()
		j.ended, j.code, j.endedAt = true, code, time.Now()
		j.mu.Unlock()
	}()
	return j.state(), nil
}

func (wk *worker) opBgRead(ctx context.Context, a args) (map[string]any, error) {
	j, err := wk.jobs.get(a.str("id"))
	if err != nil {
		return nil, err
	}
	j.mu.Lock()
	from := j.readAt
	j.mu.Unlock()
	if a.has("offset") {
		from = int64(a.num("offset", 0))
	}
	max := int64(clampInt(a.integer("max_bytes", 256*1024), 1024, 4<<20))
	f, err := os.Open(j.Log)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, _ := f.Stat()
	size := st.Size()
	if from > size || from < 0 {
		from = 0
	}
	_, _ = f.Seek(from, io.SeekStart)
	buf, _ := io.ReadAll(io.LimitReader(f, max))
	next := from + int64(len(buf))
	j.mu.Lock()
	j.readAt = next
	j.mu.Unlock()
	res := j.state()
	res["output"] = strings.ToValidUTF8(string(buf), "�")
	res["offset"] = from
	res["next_offset"] = next
	res["size"] = size
	res["more"] = next < size
	return res, nil
}

func (wk *worker) opBgKill(ctx context.Context, a args) (map[string]any, error) {
	j, err := wk.jobs.get(a.str("id"))
	if err != nil {
		return nil, err
	}
	j.mu.Lock()
	running := !j.ended
	p := j.proc
	j.mu.Unlock()
	if running {
		stopTree(p, false)
		for i := 0; i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
			j.mu.Lock()
			e := j.ended
			j.mu.Unlock()
			if e {
				break
			}
		}
	}
	res := j.state()
	res["killed"] = running
	return res, nil
}

func (wk *worker) opBgList(ctx context.Context, a args) (map[string]any, error) {
	t := wk.jobs
	t.mu.Lock()
	var js []*job
	for _, j := range t.all {
		js = append(js, j)
	}
	t.mu.Unlock()
	sort.Slice(js, func(i, k int) bool { return js[i].Started.Before(js[k].Started) })
	list := []any{}
	for _, j := range js {
		list = append(list, j.state())
	}
	return map[string]any{"jobs": list}, nil
}

// processCode is the status a finished process left behind: 0 on success, its own code when it failed, -1 when it never got that far.
func processCode(err error) int {
	if err == nil {
		return 0
	}
	if gone, ok := err.(*exec.ExitError); ok {
		return gone.ExitCode()
	}
	return -1
}
