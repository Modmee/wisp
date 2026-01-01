package main

import (
	"bufio"
	"bytes"
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	readLineCap   = 2000
	readByteCap   = 2 << 20
	listCap       = 2000
	grepHitCap    = 500
	grepFileLimit = 10 << 20
)

func looksBinary(b []byte) bool {
	if len(b) > 8192 {
		b = b[:8192]
	}
	return bytes.IndexByte(b, 0) >= 0
}

func (wk *worker) opRead(ctx context.Context, a args) (map[string]any, error) {
	p := expandHome(a.str("path"))
	if a.str("path") == "" {
		return nil, fail("bad_args", "path is required")
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, fail("not_found", err.Error())
	}
	if st.IsDir() {
		return nil, fail("is_folder", p+" is a folder (use ls)")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fail("open_failed", err.Error())
	}
	defer f.Close()
	head := make([]byte, 8192)
	n, _ := f.Read(head)
	if looksBinary(head[:n]) {
		return nil, failWith("binary", map[string]any{"path": p, "size": st.Size(), "note": "binary file; use pull to fetch it"})
	}
	_, _ = f.Seek(0, 0)
	start := clampInt(a.integer("offset", 1), 1, 1<<30)
	limit := clampInt(a.integer("limit", readLineCap), 1, 20000)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	var sb strings.Builder
	line, taken, cut := 0, 0, false
	for sc.Scan() {
		line++
		if line < start {
			continue
		}
		if taken >= limit || sb.Len() > readByteCap {
			cut = true
			continue
		}
		t := sc.Text()
		if c, short := clip(t, 4000); short {
			t = c + " [line cut]"
		}
		sb.WriteString(t)
		sb.WriteByte('\n')
		taken++
	}
	res := map[string]any{"path": p, "content": strings.ToValidUTF8(sb.String(), "�"), "start_line": start, "lines": taken, "total_lines": line, "size": st.Size()}
	if cut {
		res["truncated"] = true
		res["note"] = "more lines follow; read again with offset"
	}
	return res, nil
}

func (wk *worker) opWrite(ctx context.Context, a args) (map[string]any, error) {
	if a.str("path") == "" {
		return nil, fail("bad_args", "path is required")
	}
	if !a.has("content") {
		return nil, fail("bad_args", "content is required")
	}
	p := expandHome(a.str("path"))
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return nil, fail("is_folder", p+" is a folder")
	}
	_, existed := os.Stat(p)
	mark, err := wk.marks.save("write", []string{p})
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, fail("write_failed", err.Error())
	}
	data := []byte(a.str("content"))
	if err := writeKeepingMode(p, data); err != nil {
		return nil, fail("write_failed", err.Error())
	}
	return map[string]any{"path": p, "bytes": len(data), "created": existed != nil, "checkpoint": mark}, nil
}

// writeKeepingMode replaces a file's bytes through a temporary file next to it, keeping its permission bits.
func writeKeepingMode(p string, data []byte) error {
	mode := fs.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	tmp := p + ".wisp-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return os.WriteFile(p, data, mode)
	}
	return nil
}

type replacement struct {
	Old, New string
	All      bool
}

func (wk *worker) opEdit(ctx context.Context, a args) (map[string]any, error) {
	if a.str("path") == "" {
		return nil, fail("bad_args", "path is required")
	}
	p := expandHome(a.str("path"))
	var reps []replacement
	if l := a.list("edits"); l != nil {
		for _, e := range l {
			m, ok := e.(map[string]any)
			if !ok {
				return nil, fail("bad_args", "edits must be objects {old, new, all?}")
			}
			ea := args(m)
			reps = append(reps, replacement{ea.str("old"), ea.str("new"), ea.flag("all")})
		}
	} else {
		reps = append(reps, replacement{a.str("old"), a.str("new"), a.flag("all")})
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fail("not_found", err.Error())
	}
	text := string(raw)
	crlf := strings.Contains(text, "\r\n")
	total := 0
	for i, r := range reps {
		if r.Old == "" {
			return nil, failWith("bad_args", map[string]any{"edit": i, "note": "old must not be empty"})
		}
		old, nw := r.Old, r.New
		if crlf && !strings.Contains(text, old) && !strings.Contains(old, "\r\n") {
			old, nw = strings.ReplaceAll(old, "\n", "\r\n"), strings.ReplaceAll(nw, "\n", "\r\n")
		}
		n := strings.Count(text, old)
		switch {
		case n == 0:
			return nil, failWith("no_match", map[string]any{"edit": i, "note": "old text not found in " + p + "; read the file again"})
		case n > 1 && !r.All:
			return nil, failWith("ambiguous", map[string]any{"edit": i, "count": n, "note": "old text occurs more than once; add context or pass all:true"})
		}
		if r.All {
			text = strings.ReplaceAll(text, old, nw)
		} else {
			text = strings.Replace(text, old, nw, 1)
		}
		total += n
	}
	mark, err := wk.marks.save("edit", []string{p})
	if err != nil {
		return nil, err
	}
	if err := writeKeepingMode(p, []byte(text)); err != nil {
		return nil, fail("write_failed", err.Error())
	}
	return map[string]any{"path": p, "replaced": total, "checkpoint": mark}, nil
}

func (wk *worker) opList(ctx context.Context, a args) (map[string]any, error) {
	p := expandHome(a.str("path"))
	ents, err := os.ReadDir(p)
	if err != nil {
		return nil, fail("not_found", err.Error())
	}
	sort.SliceStable(ents, func(i, k int) bool {
		if ents[i].IsDir() != ents[k].IsDir() {
			return ents[i].IsDir()
		}
		return strings.ToLower(ents[i].Name()) < strings.ToLower(ents[k].Name())
	})
	out := []any{}
	for i, e := range ents {
		if i >= listCap {
			break
		}
		m := map[string]any{"name": e.Name(), "type": "file"}
		if e.IsDir() {
			m["type"] = "dir"
		} else if e.Type()&fs.ModeSymlink != 0 {
			m["type"] = "link"
		}
		if info, err := e.Info(); err == nil {
			if !e.IsDir() {
				m["size"] = info.Size()
			}
			m["modified"] = info.ModTime().UTC().Format(time.RFC3339)
		}
		out = append(out, m)
	}
	res := map[string]any{"path": p, "entries": out, "count": len(ents)}
	if len(ents) > listCap {
		res["truncated"] = true
	}
	return res, nil
}

// skipDir: folders a search walks past unless the pattern names them.
func skipDir(name, pattern string) bool {
	switch name {
	case ".git", "node_modules", "__pycache__", ".venv", "$RECYCLE.BIN", "System Volume Information":
		return !strings.Contains(pattern, name)
	}
	return false
}

// globMatch matches a slash-separated relative path against a pattern where ** spans folders.
func globMatch(pattern, rel string) bool {
	return segMatch(strings.Split(pattern, "/"), strings.Split(rel, "/"))
}

func segMatch(pat, parts []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for len(pat) > 1 && pat[1] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(parts); i++ {
				if segMatch(pat[1:], parts[i:]) {
					return true
				}
			}
			return false
		}
		if len(parts) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], parts[0])
		if err != nil {
			ok = pat[0] == parts[0]
		}
		if !ok && runtime.GOOS == "windows" { // names on Windows ignore case
			ok, _ = path.Match(strings.ToLower(pat[0]), strings.ToLower(parts[0]))
		}
		if !ok {
			return false
		}
		pat, parts = pat[1:], parts[1:]
	}
	return len(parts) == 0
}

func (wk *worker) opGlob(ctx context.Context, a args) (map[string]any, error) {
	root := expandHome(a.str("path"))
	pattern := filepath.ToSlash(strings.TrimSpace(a.str("pattern")))
	if pattern == "" {
		return nil, fail("bad_args", "pattern is required")
	}
	if !strings.Contains(pattern, "/") && !strings.HasPrefix(pattern, "**") {
		pattern = "**/" + pattern
	}
	var hits []string
	cut := false
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == root {
			return nil
		}
		if d.IsDir() && skipDir(d.Name(), pattern) {
			return fs.SkipDir
		}
		rel, _ := filepath.Rel(root, p)
		if globMatch(pattern, filepath.ToSlash(rel)) {
			if len(hits) >= listCap {
				cut = true
				return fs.SkipAll
			}
			hits = append(hits, p)
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		return nil, fail("walk_failed", err.Error())
	}
	sort.Strings(hits)
	res := map[string]any{"path": root, "pattern": pattern, "matches": hits, "count": len(hits)}
	if cut || ctx.Err() != nil {
		res["truncated"] = true
	}
	return res, nil
}

func (wk *worker) opGrep(ctx context.Context, a args) (map[string]any, error) {
	root := expandHome(a.str("path"))
	expr := a.str("pattern")
	if expr == "" {
		return nil, fail("bad_args", "pattern is required")
	}
	if a.flag("i") {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fail("bad_pattern", err.Error())
	}
	filter := filepath.ToSlash(a.str("glob"))
	hits := []any{}
	files, cut := 0, false
	scan := func(p string) {
		st, err := os.Stat(p)
		if err != nil || st.Size() > grepFileLimit {
			return
		}
		b, err := os.ReadFile(p)
		if err != nil || looksBinary(b) {
			return
		}
		files++
		for n, line := range strings.Split(string(b), "\n") {
			if re.MatchString(line) {
				if len(hits) >= grepHitCap {
					cut = true
					return
				}
				t, _ := clip(strings.TrimRight(line, "\r"), 400)
				hits = append(hits, map[string]any{"file": p, "line": n + 1, "text": t})
			}
		}
	}
	st, err := os.Stat(root)
	if err != nil {
		return nil, fail("not_found", err.Error())
	}
	if !st.IsDir() {
		scan(root)
	} else {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil || cut {
				return fs.SkipAll
			}
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != root && skipDir(d.Name(), filter) {
					return fs.SkipDir
				}
				return nil
			}
			if filter != "" {
				rel, _ := filepath.Rel(root, p)
				rel = filepath.ToSlash(rel)
				ok, _ := path.Match(filter, d.Name())
				if !ok && !globMatch(filter, rel) && !globMatch("**/"+filter, rel) {
					return nil
				}
			}
			scan(p)
			return nil
		})
	}
	res := map[string]any{"path": root, "matches": hits, "count": len(hits), "files_searched": files}
	if cut || ctx.Err() != nil {
		res["truncated"] = true
	}
	return res, nil
}
