package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// wire talks to the local server: the long-poll for work, results (in parts when large) and file transfers.
// It only ever dials the address in local-pair.json, which readLink has checked is this machine.
type wire struct {
	mu    sync.Mutex
	base  string
	token string
	hc    *http.Client
}

const (
	pollWaitSeconds = 55
	partBytes       = 900 * 1000 // the server takes parts up to 960 KB
)

func newWire(base, token string) *wire {
	tr := &http.Transport{Proxy: nil, MaxIdleConns: 8, IdleConnTimeout: 90 * time.Second}
	return &wire{base: strings.TrimRight(base, "/"), token: token, hc: &http.Client{Transport: tr}}
}

func (w *wire) setLink(base, token string) {
	w.mu.Lock()
	w.base, w.token = strings.TrimRight(base, "/"), token
	w.mu.Unlock()
}

func (w *wire) link() (string, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.base, w.token
}

// httpFail is a non-2xx answer from the server.
type httpFail struct {
	Status int
	Code   string
	Body   map[string]any
}

func (e *httpFail) Error() string { return fmt.Sprintf("server answered %d %s", e.Status, e.Code) }

var errAuth = errors.New("the local server did not accept the token")

func (w *wire) request(ctx context.Context, method, path string, body io.Reader, ctype string, hdr map[string]string) (*http.Response, error) {
	base, token := w.link()
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := w.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		f := &httpFail{Status: resp.StatusCode}
		var m map[string]any
		if json.Unmarshal(bytes.TrimSpace(raw), &m) == nil {
			f.Body = m
			switch v := m["error"].(type) {
			case string:
				f.Code = v
			case map[string]any:
				f.Code, _ = v["code"].(string)
			}
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w (%v)", errAuth, f)
		}
		return nil, f
	}
	return resp, nil
}

// jsonCall sends v as JSON (nil = no body) and decodes the answer into out (nil = ignore it).
func (w *wire) jsonCall(ctx context.Context, method, path string, v, out any) error {
	var body io.Reader
	ctype := ""
	if v != nil {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		body, ctype = bytes.NewReader(b), "application/json"
	}
	resp, err := w.request(ctx, method, path, body, ctype, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ---- work ----------------------------------------------------------------------------------------------------------------

// apiBase is where the server keeps the desktop client's routes.
const apiBase = "/api/hands"

// opItem is one piece of work: run op with args and post the result under id.
type opItem struct {
	ID     string         `json:"id"`
	Op     string         `json:"op"`
	Args   map[string]any `json:"args"`
	WaitMs int            `json:"wait_ms,omitempty"`
}

type opPage struct {
	Items []opItem `json:"items"`
	At    string   `json:"at"`
}

// poll waits up to pollWaitSeconds for queued ops. The server hands each op out once.
func (w *wire) poll(ctx context.Context) (opPage, error) {
	var page opPage
	cctx, cancel := context.WithTimeout(ctx, (pollWaitSeconds+30)*time.Second)
	defer cancel()
	err := w.jsonCall(cctx, "GET", apiBase+"/ops?wait="+strconv.Itoa(pollWaitSeconds), nil, &page)
	return page, err
}

func (w *wire) hello(ctx context.Context, caps map[string]any) (map[string]any, error) {
	var out map[string]any
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := w.jsonCall(cctx, "POST", apiBase+"/hello", map[string]any{"version": appVersion, "caps": caps}, &out)
	return out, err
}

// setControl tells the server about the switches the person set here (paused, trusted).
func (w *wire) setControl(ctx context.Context, paused, trusted bool) error {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return w.jsonCall(cctx, "PUT", apiBase+"/control", map[string]any{"paused": paused, "trusted": trusted}, nil)
}

// ticket asks for a one-use login for the chat page (it expires in two minutes).
func (w *wire) ticket(ctx context.Context) (string, error) {
	var out struct {
		Ticket string `json:"ticket"`
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := w.jsonCall(cctx, "POST", apiBase+"/ticket", map[string]any{}, &out); err != nil {
		return "", err
	}
	if out.Ticket == "" {
		return "", errors.New("no ticket in the answer")
	}
	return out.Ticket, nil
}

// outcome is what one op produced: on success the op's own fields next to ok:true; on failure ok:false, an error code and
// whatever detail the op gave (note, ...).
type outcome map[string]any

func success(fields map[string]any) outcome {
	o := outcome{}
	for k, v := range fields {
		o[k] = v
	}
	o["ok"] = true
	return o
}

func failed(code string, info map[string]any) outcome {
	o := outcome{}
	for k, v := range info {
		o[k] = v
	}
	o["ok"] = false
	o["error"] = code
	return o
}

// deliver posts an outcome; a body over the part size goes up in parts first, then the server checks size and checksum.
func (w *wire) deliver(ctx context.Context, id string, o outcome) error {
	raw, err := json.Marshal(o)
	if err != nil {
		raw, _ = json.Marshal(failed("result_not_json", map[string]any{"note": err.Error()}))
	}
	q := "?id=" + url.QueryEscape(id)
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if len(raw) <= partBytes {
			lastErr = w.rawPost(cctx, apiBase+"/result"+q, raw)
		} else {
			lastErr = w.deliverParts(cctx, q, raw)
		}
		cancel()
		if lastErr == nil {
			return nil
		}
		var f *httpFail
		if errors.As(lastErr, &f) && f.Status >= 400 && f.Status < 500 && f.Status != 408 && f.Status != 429 {
			return lastErr // the server stopped waiting or will not take it: retrying changes nothing
		}
	}
	return lastErr
}

func (w *wire) rawPost(ctx context.Context, path string, raw []byte) error {
	resp, err := w.request(ctx, "POST", path, bytes.NewReader(raw), "application/json", nil)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func (w *wire) deliverParts(ctx context.Context, q string, raw []byte) error {
	for off := 0; off < len(raw); off += partBytes {
		end := min(off+partBytes, len(raw))
		resp, err := w.request(ctx, "POST", apiBase+"/result/part"+q+"&offset="+strconv.Itoa(off), bytes.NewReader(raw[off:end]), "application/octet-stream", nil)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	sum := sha256.Sum256(raw)
	return w.jsonCall(ctx, "POST", apiBase+"/result"+q, map[string]any{"parts": map[string]any{"size": len(raw), "sha256": hex.EncodeToString(sum[:])}}, nil)
}

// expectedOffset reads a 409 answer to an upload, which says where the next piece has to start: either a number field
// ("expected") or a message like "expected offset 1234".
func expectedOffset(err error) (int, bool) {
	var f *httpFail
	if !errors.As(err, &f) || f.Status != 409 || f.Body == nil {
		return 0, false
	}
	if n, ok := f.Body["expected"].(float64); ok {
		return int(n), true
	}
	if msg, ok := f.Body["message"].(string); ok {
		if i := strings.LastIndex(msg, " "); i >= 0 {
			if n, err := strconv.Atoi(msg[i+1:]); err == nil && n >= 0 {
				return n, true
			}
		}
	}
	return 0, false
}
