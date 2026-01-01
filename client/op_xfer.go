package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// xfer_get: the server offers a file at /api/pc/xfer/:id; it is fetched (resuming with Range), checked and moved into place.
func (wk *worker) opXferGet(ctx context.Context, a args) (map[string]any, error) {
	id := a.str("xfer")
	if id == "" || a.str("dest") == "" {
		return nil, fail("bad_args", "xfer and dest are required")
	}
	dest := expandHome(a.str("dest"))
	if strings.HasSuffix(a.str("dest"), "/") || strings.HasSuffix(a.str("dest"), `\`) {
		return nil, fail("bad_dest", "dest must be a file path, not a folder")
	}
	if st, err := os.Stat(dest); err == nil && st.IsDir() {
		return nil, fail("bad_dest", dest+" is a folder; give the full file path")
	}
	want := int64(a.num("size", -1))
	wantSum := strings.ToLower(a.str("sha256"))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, fail("write_failed", err.Error())
	}
	part := dest + ".part"
	os.Remove(part)
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fail("write_failed", err.Error())
	}
	h := sha256.New()
	var have int64
	for tries := 0; tries < 6; tries++ {
		n, done, err := wk.fetchFrom(ctx, id, have, io.MultiWriter(f, h))
		have += n
		if done && err == nil {
			break
		}
		if ctx.Err() != nil {
			f.Close()
			os.Remove(part)
			return nil, ctx.Err()
		}
		if err != nil && tries == 5 {
			f.Close()
			os.Remove(part)
			return nil, fail("download_failed", err.Error())
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(part)
		return nil, fail("write_failed", err.Error())
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if want >= 0 && have != want {
		os.Remove(part)
		return nil, fail("size_mismatch", fmt.Sprintf("got %d of %d bytes", have, want))
	}
	if wantSum != "" && sum != wantSum {
		os.Remove(part)
		return nil, fail("checksum_mismatch", "the file changed on the way")
	}
	final := dest
	if _, err := os.Stat(dest); err == nil {
		if a.flag("overwrite") {
			if _, err := wk.marks.save("xfer_get", []string{dest}); err != nil {
				os.Remove(part)
				return nil, err
			}
			os.Remove(dest)
		} else {
			final = freeName(dest)
		}
	}
	if err := os.Rename(part, final); err != nil {
		os.Remove(part)
		return nil, fail("write_failed", err.Error())
	}
	return map[string]any{"path": final, "size": have, "sha256": sum}, nil
}

// freeName: "report.pdf" -> "report (1).pdf" (the first name not taken).
func freeName(p string) string {
	ext := filepath.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	for i := 1; ; i++ {
		c := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if _, err := os.Stat(c); os.IsNotExist(err) {
			return c
		}
	}
}

// fetchFrom streams the transfer from byte off into out; done is true when the whole file arrived.
func (wk *worker) fetchFrom(ctx context.Context, id string, off int64, out io.Writer) (int64, bool, error) {
	hdr := map[string]string{}
	if off > 0 {
		hdr["Range"] = fmt.Sprintf("bytes=%d-", off)
	}
	resp, err := wk.w.request(ctx, "GET", apiBase+"/xfer/"+url.PathEscape(id), nil, "", hdr)
	if err != nil {
		var f *httpFail
		if errors.As(err, &f) && f.Status == 416 {
			return 0, true, nil
		}
		return 0, false, err
	}
	defer resp.Body.Close()
	if off > 0 && resp.StatusCode != 206 {
		return 0, false, errors.New("the server ignored the resume point")
	}
	n, err := io.Copy(out, resp.Body)
	if err != nil {
		return n, false, err
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return n, false, io.ErrUnexpectedEOF
	}
	return n, true, nil
}

// xfer_put: a file on this machine goes up to /api/pc/xfer/:id in parts.
func (wk *worker) opXferPut(ctx context.Context, a args) (map[string]any, error) {
	id := a.str("xfer")
	if id == "" || a.str("path") == "" {
		return nil, fail("bad_args", "xfer and path are required")
	}
	p := expandHome(a.str("path"))
	st, err := os.Stat(p)
	if err != nil {
		return nil, fail("not_found", err.Error())
	}
	if !st.Mode().IsRegular() {
		return nil, fail("not_a_file", p+" is not a file (zip a folder first)")
	}
	if max := a.num("max_size", 0); max > 0 && float64(st.Size()) > max {
		return nil, fail("too_large", fmt.Sprintf("%d bytes is over the %d byte limit", st.Size(), int64(max)))
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fail("open_failed", err.Error())
	}
	defer f.Close()
	size := st.Size()
	buf := make([]byte, partBytes)
	var off int64
	for stalls := 0; ; {
		n, rerr := f.ReadAt(buf, off)
		if rerr != nil && rerr != io.EOF {
			return nil, fail("read_failed", rerr.Error())
		}
		next, err := wk.putPart(ctx, id, off, buf[:n])
		if err != nil {
			return nil, fail("upload_failed", err.Error())
		}
		if next == off && n > 0 {
			if stalls++; stalls > 3 {
				return nil, fail("upload_failed", "the server keeps asking for the same part")
			}
		}
		off = next
		if off >= size {
			break
		}
		if n == 0 {
			return nil, fail("read_failed", "the file got shorter while it was sent")
		}
	}
	sum, err := fileSHA(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": p, "size": off, "sha256": sum}, nil
}

func fileSHA(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// putPart sends one part and returns how many bytes the server holds now.
func (wk *worker) putPart(ctx context.Context, id string, off int64, chunk []byte) (int64, error) {
	var lastErr error
	for tries := 0; tries < 4; tries++ {
		resp, err := wk.w.request(ctx, "PUT", fmt.Sprintf("%s/xfer/%s?offset=%d", apiBase, url.PathEscape(id), off), bytes.NewReader(chunk), "application/octet-stream", nil)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			return off + int64(len(chunk)), nil
		}
		if n, ok := expectedOffset(err); ok {
			return int64(n), nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return off, lastErr
}
