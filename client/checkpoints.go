package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// checkpoints keep each file's bytes from before a write, edit or patch, so undo can put them back.
type checkpoints struct {
	mu   sync.Mutex
	root string
	seq  int
}

type savedFile struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
	Blob    string `json:"blob,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}

type mark struct {
	ID    int         `json:"id"`
	At    string      `json:"at"`
	Op    string      `json:"op"`
	Files []savedFile `json:"files"`
}

const (
	keepMarks     = 200
	markFileLimit = 64 << 20
)

func newCheckpoints(root string) *checkpoints {
	c := &checkpoints{root: root}
	for _, id := range c.ids() {
		if id > c.seq {
			c.seq = id
		}
	}
	return c
}

func (c *checkpoints) ids() []int {
	ents, _ := os.ReadDir(c.root)
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil && e.IsDir() {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// save records how the paths look now and returns the checkpoint's number.
func (c *checkpoints) save(op string, paths []string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	dir := filepath.Join(c.root, strconv.Itoa(c.seq))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	m := mark{ID: c.seq, At: time.Now().UTC().Format(time.RFC3339), Op: op}
	for i, p := range paths {
		sf := savedFile{Path: p}
		st, err := os.Stat(p)
		if err == nil && st.Mode().IsRegular() {
			sf.Existed = true
			if st.Size() > markFileLimit {
				sf.Skipped = "too large to keep"
			} else if b, err := os.ReadFile(p); err == nil {
				sf.Blob = fmt.Sprintf("f%d", i)
				if err := os.WriteFile(filepath.Join(dir, sf.Blob), b, 0o600); err != nil {
					return 0, err
				}
			} else {
				sf.Skipped = err.Error()
			}
		} else if err == nil {
			sf.Existed, sf.Skipped = true, "not a regular file"
		}
		m.Files = append(m.Files, sf)
	}
	b, _ := json.MarshalIndent(m, "", " ")
	if err := os.WriteFile(filepath.Join(dir, "mark.json"), b, 0o600); err != nil {
		return 0, err
	}
	if ids := c.ids(); len(ids) > keepMarks {
		for _, id := range ids[:len(ids)-keepMarks] {
			os.RemoveAll(filepath.Join(c.root, strconv.Itoa(id)))
		}
	}
	return m.ID, nil
}

func (c *checkpoints) load(id int) (mark, error) {
	var m mark
	b, err := os.ReadFile(filepath.Join(c.root, strconv.Itoa(id), "mark.json"))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return m, err
}

// undo restores the newest n checkpoints, newest first, and forgets them.
func (c *checkpoints) undo(n int) ([]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := c.ids()
	var done []any
	for k := 0; k < n && len(ids) > 0; k++ {
		id := ids[len(ids)-1]
		ids = ids[:len(ids)-1]
		m, err := c.load(id)
		if err != nil {
			os.RemoveAll(filepath.Join(c.root, strconv.Itoa(id)))
			continue
		}
		var restored, problems []string
		for i := len(m.Files) - 1; i >= 0; i-- {
			f := m.Files[i]
			switch {
			case f.Skipped != "":
				problems = append(problems, f.Path+": "+f.Skipped)
			case !f.Existed:
				if err := os.Remove(f.Path); err != nil && !os.IsNotExist(err) {
					problems = append(problems, f.Path+": "+err.Error())
				} else {
					restored = append(restored, f.Path+" (removed again)")
				}
			default:
				b, err := os.ReadFile(filepath.Join(c.root, strconv.Itoa(id), f.Blob))
				if err == nil {
					_ = os.MkdirAll(filepath.Dir(f.Path), 0o755)
					err = writeKeepingMode(f.Path, b)
				}
				if err != nil {
					problems = append(problems, f.Path+": "+err.Error())
				} else {
					restored = append(restored, f.Path)
				}
			}
		}
		os.RemoveAll(filepath.Join(c.root, strconv.Itoa(id)))
		entry := map[string]any{"checkpoint": id, "op": m.Op, "restored": restored}
		if len(problems) > 0 {
			entry["problems"] = problems
		}
		done = append(done, entry)
	}
	return done, nil
}

func (wk *worker) opUndo(ctx context.Context, a args) (map[string]any, error) {
	n := clampInt(a.integer("n", 1), 1, keepMarks)
	done, err := wk.marks.undo(n)
	if err != nil {
		return nil, err
	}
	if len(done) == 0 {
		return nil, fail("nothing_to_undo", "no checkpoints left")
	}
	return map[string]any{"undone": done}, nil
}

func (wk *worker) opCheckpoints(ctx context.Context, a args) (map[string]any, error) {
	c := wk.marks
	c.mu.Lock()
	ids := c.ids()
	c.mu.Unlock()
	list := []any{}
	for i := len(ids) - 1; i >= 0 && len(list) < 50; i-- {
		m, err := c.load(ids[i])
		if err != nil {
			continue
		}
		var paths []string
		for _, f := range m.Files {
			paths = append(paths, f.Path)
		}
		list = append(list, map[string]any{"checkpoint": m.ID, "at": m.At, "op": m.Op, "files": paths})
	}
	return map[string]any{"checkpoints": list, "count": len(ids), "note": "undo {n} restores the newest n"}, nil
}
