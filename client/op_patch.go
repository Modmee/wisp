package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Two patch shapes are understood: the "*** Begin Patch" envelope (Add/Delete/Update File, @@ hunks, optional Move to) and an
// ordinary unified diff (--- / +++ / @@ -a,b +c,d @@). Either way every file is worked out in memory first; nothing is written
// unless every hunk found its place.

type fileChange struct {
	path   string
	moveTo string
	remove bool
	create bool
	body   []string // for create: the whole file
	chunks []chunk  // for update
}

type chunk struct {
	before []string
	after  []string
}

func (wk *worker) opPatch(ctx context.Context, a args) (map[string]any, error) {
	text := strings.ReplaceAll(a.str("patch"), "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return nil, fail("bad_args", "patch is required")
	}
	base := expandHome(a.str("cwd"))
	var changes []*fileChange
	var err error
	if strings.Contains(text, "*** Begin Patch") {
		changes, err = readEnvelope(text)
	} else {
		changes, err = readUnified(text)
	}
	if err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return nil, fail("bad_patch", "no file changes found in the patch")
	}
	resolve := func(p string) string {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, "~") || filepath.IsAbs(p) {
			return expandHome(p)
		}
		return filepath.Join(base, filepath.FromSlash(p))
	}
	type plan struct {
		from, to string
		data     []byte
		remove   bool
	}
	var plans []plan
	var touched []string
	for _, c := range changes {
		p := resolve(c.path)
		switch {
		case c.remove:
			if _, err := os.Stat(p); err != nil {
				return nil, fail("bad_patch", "cannot delete "+p+": it does not exist")
			}
			plans = append(plans, plan{from: p, remove: true})
			touched = append(touched, p)
		case c.create:
			body := strings.Join(c.body, "\n")
			if len(c.body) > 0 {
				body += "\n"
			}
			plans = append(plans, plan{to: p, data: []byte(body)})
			touched = append(touched, p)
		default:
			raw, err := os.ReadFile(p)
			if err != nil {
				return nil, fail("bad_patch", "cannot update "+p+": "+err.Error())
			}
			out, err := applyChunks(string(raw), c.chunks)
			if err != nil {
				return nil, failWith("hunk_failed", map[string]any{"file": p, "note": err.Error() + "; read the file again and redo the patch"})
			}
			to := p
			if c.moveTo != "" {
				to = resolve(c.moveTo)
				plans = append(plans, plan{from: p, remove: true})
				touched = append(touched, p)
			}
			plans = append(plans, plan{to: to, data: []byte(out)})
			touched = append(touched, to)
		}
	}
	mark, err := wk.marks.save("apply_patch", touched)
	if err != nil {
		return nil, err
	}
	var done []string
	for _, pl := range plans {
		if pl.remove {
			if err := os.Remove(pl.from); err != nil {
				return nil, failWith("write_failed", map[string]any{"file": pl.from, "note": err.Error(), "done": done, "checkpoint": mark})
			}
			done = append(done, "deleted "+pl.from)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(pl.to), 0o755); err == nil {
			err = writeKeepingMode(pl.to, pl.data)
		}
		if err != nil {
			return nil, failWith("write_failed", map[string]any{"file": pl.to, "note": err.Error(), "done": done, "checkpoint": mark})
		}
		done = append(done, "wrote "+pl.to)
	}
	return map[string]any{"changed": done, "checkpoint": mark}, nil
}

func readEnvelope(text string) ([]*fileChange, error) {
	lines := strings.Split(text, "\n")
	var out []*fileChange
	var cur *fileChange
	var ch *chunk
	closeChunk := func() {
		if cur != nil && ch != nil {
			trimBlankTail(ch)
			if len(ch.before) > 0 || len(ch.after) > 0 {
				cur.chunks = append(cur.chunks, *ch)
			}
		}
		ch = nil
	}
	for _, ln := range lines {
		switch {
		case strings.HasPrefix(ln, "*** Begin Patch"), strings.HasPrefix(ln, "*** End Patch"):
			closeChunk()
			cur = nil
		case strings.HasPrefix(ln, "*** Add File:"):
			closeChunk()
			cur = &fileChange{path: strings.TrimSpace(ln[len("*** Add File:"):]), create: true}
			out = append(out, cur)
		case strings.HasPrefix(ln, "*** Delete File:"):
			closeChunk()
			cur = &fileChange{path: strings.TrimSpace(ln[len("*** Delete File:"):]), remove: true}
			out = append(out, cur)
		case strings.HasPrefix(ln, "*** Update File:"):
			closeChunk()
			cur = &fileChange{path: strings.TrimSpace(ln[len("*** Update File:"):])}
			out = append(out, cur)
		case strings.HasPrefix(ln, "*** Move to:"):
			if cur != nil {
				cur.moveTo = strings.TrimSpace(ln[len("*** Move to:"):])
			}
		case strings.HasPrefix(ln, "*** End of File"):
			// the hunk ends at the end of the file: nothing more to do
		case cur == nil:
			// text before the first file header is ignored
		case cur.create:
			if strings.HasPrefix(ln, "+") {
				cur.body = append(cur.body, ln[1:])
			}
		case cur.remove:
		case strings.HasPrefix(ln, "@@"):
			closeChunk()
			ch = &chunk{}
		default:
			if ch == nil {
				ch = &chunk{}
			}
			addDiffLine(ch, ln)
		}
	}
	closeChunk()
	for _, c := range out {
		if c.path == "" {
			return nil, fail("bad_patch", "a file header has no path")
		}
	}
	return out, nil
}

// trimBlankTail drops empty context lines at a chunk's end (blank lines between file sections, not real context).
func trimBlankTail(ch *chunk) {
	for len(ch.before) > 0 && len(ch.after) > 0 && ch.before[len(ch.before)-1] == "" && ch.after[len(ch.after)-1] == "" {
		ch.before, ch.after = ch.before[:len(ch.before)-1], ch.after[:len(ch.after)-1]
	}
}

func addDiffLine(ch *chunk, ln string) {
	switch {
	case strings.HasPrefix(ln, "+"):
		ch.after = append(ch.after, ln[1:])
	case strings.HasPrefix(ln, "-"):
		ch.before = append(ch.before, ln[1:])
	case strings.HasPrefix(ln, " "):
		ch.before = append(ch.before, ln[1:])
		ch.after = append(ch.after, ln[1:])
	case ln == "":
		// an empty context line whose leading space was lost
		ch.before = append(ch.before, "")
		ch.after = append(ch.after, "")
	case strings.HasPrefix(ln, `\`):
		// "\ No newline at end of file"
	}
}

func diffPath(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if s == "/dev/null" {
		return s
	}
	if strings.HasPrefix(s, "a/") || strings.HasPrefix(s, "b/") {
		s = s[2:]
	}
	return s
}

func readUnified(text string) ([]*fileChange, error) {
	lines := strings.Split(text, "\n")
	var out []*fileChange
	var cur *fileChange
	var ch *chunk
	closeChunk := func() {
		if cur != nil && ch != nil {
			trimBlankTail(ch)
			if len(ch.before) > 0 || len(ch.after) > 0 {
				cur.chunks = append(cur.chunks, *ch)
			}
		}
		ch = nil
	}
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		if strings.HasPrefix(ln, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") {
			closeChunk()
			from, to := diffPath(ln[4:]), diffPath(lines[i+1][4:])
			i++
			cur = &fileChange{path: to}
			switch {
			case from == "/dev/null":
				cur.create = true
			case to == "/dev/null":
				cur.path, cur.remove = from, true
			case from != to:
				cur.path, cur.moveTo = from, to
			}
			out = append(out, cur)
			continue
		}
		if cur == nil || strings.HasPrefix(ln, "diff ") || strings.HasPrefix(ln, "index ") {
			continue
		}
		if strings.HasPrefix(ln, "@@") {
			closeChunk()
			ch = &chunk{}
			continue
		}
		if ch == nil {
			continue
		}
		if cur.create {
			if strings.HasPrefix(ln, "+") {
				cur.body = append(cur.body, ln[1:])
			}
			continue
		}
		addDiffLine(ch, ln)
	}
	closeChunk()
	return out, nil
}

// applyChunks finds each chunk's old lines (in order, exact first, then ignoring trailing and then all outer whitespace).
func applyChunks(content string, chunks []chunk) (string, error) {
	crlf := strings.Contains(content, "\r\n")
	body := strings.ReplaceAll(content, "\r\n", "\n")
	endsNL := strings.HasSuffix(body, "\n")
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if body == "" {
		lines = nil
	}
	pos := 0
	for n, c := range chunks {
		if len(c.before) == 0 {
			lines = append(lines, c.after...)
			pos = len(lines)
			continue
		}
		at := -1
		for _, norm := range []func(string) string{func(s string) string { return s }, func(s string) string { return strings.TrimRight(s, " \t") }, strings.TrimSpace} {
			if at = findBlock(lines, c.before, pos, norm); at < 0 {
				at = findBlock(lines, c.before, 0, norm)
			}
			if at >= 0 {
				break
			}
		}
		if at < 0 {
			return "", fail("hunk_failed", "hunk "+strconv.Itoa(n+1)+" does not match the file")
		}
		merged := append([]string{}, lines[:at]...)
		merged = append(merged, c.after...)
		merged = append(merged, lines[at+len(c.before):]...)
		lines = merged
		pos = at + len(c.after)
	}
	out := strings.Join(lines, "\n")
	if endsNL || len(lines) > 0 && body == "" {
		out += "\n"
	}
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}

func findBlock(lines, want []string, from int, norm func(string) string) int {
	for i := from; i+len(want) <= len(lines); i++ {
		ok := true
		for k := range want {
			if norm(lines[i+k]) != norm(want[k]) {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}
