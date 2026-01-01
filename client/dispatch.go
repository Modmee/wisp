package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sort"
	"sync"
	"time"
)

// handler runs one op. A *failure becomes {ok:false, error:code, ...info}; any other error becomes {ok:false, error:"failed", note}.
type handler func(ctx context.Context, a args) (map[string]any, error)

// worker answers the server's requests on this machine.
type worker struct {
	w    *wire
	desk desktop
	ops  map[string]handler

	jobs  *jobTable
	marks *checkpoints
	view  *viewCache

	seenMu sync.Mutex
	seen   map[string]time.Time
}

func newWorker(w *wire, d desktop) *worker {
	wk := &worker{w: w, desk: d, jobs: newJobTable(), marks: newCheckpoints(ownFile("checkpoints")), view: &viewCache{}, seen: map[string]time.Time{}}
	wk.ops = map[string]handler{
		// shell and files
		"exec": wk.opExec, "bg_start": wk.opBgStart, "bg_read": wk.opBgRead, "bg_kill": wk.opBgKill, "bg_list": wk.opBgList,
		"read": wk.opRead, "write": wk.opWrite, "edit": wk.opEdit, "ls": wk.opList, "glob": wk.opGlob, "grep": wk.opGrep,
		"apply_patch": wk.opPatch, "undo": wk.opUndo, "checkpoints": wk.opCheckpoints,
		// transfers and this machine
		"xfer_get": wk.opXferGet, "xfer_put": wk.opXferPut, "local_http": wk.opLocalHTTP, "info": wk.opInfo, "pc_info": wk.opInfo, "status": wk.opStatus,
		"llm_config": wk.opModelApp, "llm_list": wk.opModelList,
		// desktop
		"screenshot": wk.opScreenshot, "open": wk.opOpen, "clipboard_get": wk.opClipGet, "clipboard_set": wk.opClipSet,
		"notify": wk.opNotify, "windows": wk.opWindows, "focus": wk.opFocus, "input": wk.opInput, "ui": wk.opUI,
	}
	return wk
}

func (wk *worker) opNames() []string {
	var n []string
	for k := range wk.ops {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// run executes one op and never panics.
func (wk *worker) run(ctx context.Context, op string, a args) (o outcome) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("op %s crashed: %v\n%s", op, r, debug.Stack())
			o = failed("crashed", map[string]any{"note": fmt.Sprint(r)})
		}
	}()
	h, ok := wk.ops[op]
	if !ok {
		return failed("unknown_op", map[string]any{"note": "this client does not know op " + op, "ops": wk.opNames()})
	}
	if a == nil {
		a = args{}
	}
	res, err := h(ctx, a)
	if err != nil {
		var f *failure
		if errors.As(err, &f) {
			return failed(f.Code, f.Info)
		}
		return failed("failed", map[string]any{"note": err.Error()})
	}
	return success(res)
}

// fresh says whether a request id is new (the same item is never run twice).
func (wk *worker) fresh(id string) bool {
	wk.seenMu.Lock()
	defer wk.seenMu.Unlock()
	now := time.Now()
	for k, t := range wk.seen {
		if now.Sub(t) > time.Hour {
			delete(wk.seen, k)
		}
	}
	if _, dup := wk.seen[id]; dup {
		return false
	}
	wk.seen[id] = now
	return true
}

var errLost = errors.New("lost the local server")

// opDeadline: how long one op may take before it is cut off.
func opDeadline(op string, a args) time.Duration {
	switch op {
	case "exec":
		return time.Duration(clampInt(a.integer("timeout", 120), 1, 3600)+15) * time.Second
	case "xfer_get", "xfer_put":
		return 30 * time.Minute
	case "local_http", "llm_list":
		return time.Duration(clampInt(a.integer("timeout", 60), 1, 1800)+10) * time.Second
	}
	return 3 * time.Minute
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// serve long-polls the server and runs each op it hands out. It returns errAuth when the token stopped working.
func (wk *worker) serve(ctx context.Context) error {
	pause := time.Second
	misses := 0
	for ctx.Err() == nil {
		page, err := wk.w.poll(ctx)
		if err != nil {
			if errors.Is(err, errAuth) {
				return err
			}
			if ctx.Err() != nil {
				break
			}
			if misses++; misses >= 4 {
				return errLost // the server went away; the caller looks for it again (it may be on a new port)
			}
			select {
			case <-ctx.Done():
			case <-time.After(pause):
			}
			if pause < 20*time.Second {
				pause *= 2
			}
			continue
		}
		pause, misses = time.Second, 0
		for _, it := range page.Items {
			if it.ID == "" || !wk.fresh(it.ID) {
				continue
			}
			go wk.answer(ctx, it.ID, it.Op, args(it.Args))
		}
	}
	return ctx.Err()
}

func (wk *worker) answer(ctx context.Context, id, op string, a args) {
	octx, cancel := context.WithTimeout(ctx, opDeadline(op, a))
	o := wk.run(octx, op, a)
	cancel()
	if err := wk.w.deliver(ctx, id, o); err != nil {
		log.Printf("result for %s (%s) not delivered: %v", id, op, err)
	}
}
