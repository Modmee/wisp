package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// capabilities: what this machine is and what this client can do here (sent in the hello and for pc_info).
func (wk *worker) capabilities() map[string]any {
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	p := loadPrefs()
	caps := map[string]any{
		"version": appVersion, "host": host, "user": name, "os": runtime.GOOS, "os_version": osVersion(), "arch": runtime.GOARCH,
		"cpus": runtime.NumCPU(), "home": home, "shell": defaultShellName(), "desktop_control": wk.desk.kind() != "none",
		"ui": wk.desk.kind() == "windows" || wk.desk.kind() == "macos", "trust": !p.AskBeforeActing, "ask_before_acting": p.AskBeforeActing,
		"full_control": !p.AskBeforeActing, "paused": false, "autostart": p.StartAtLogin, "ops": wk.opNames(),
		"gpus": gpuList(), "services": localServices(), "permissions": wk.desk.permissions(),
	}
	if runtime.GOOS == "darwin" {
		caps["device_kind"] = "mac"
	}
	return caps
}

func (wk *worker) opInfo(ctx context.Context, a args) (map[string]any, error) {
	return map[string]any{"caps": wk.capabilities()}, nil
}

var startedAt = time.Now()

// opStatus is the short answer: is the client up, which mode it is in, what it can do here.
func (wk *worker) opStatus(ctx context.Context, a args) (map[string]any, error) {
	p := loadPrefs()
	return map[string]any{
		"running": true, "version": appVersion, "os": runtime.GOOS, "desktop": wk.desk.kind(),
		"ask_before_acting": p.AskBeforeActing, "full_control": !p.AskBeforeActing, "uptime_s": int(time.Since(startedAt).Seconds()),
		"background_jobs": wk.jobs.count(),
	}, nil
}

func osVersion() string {
	switch runtime.GOOS {
	case "windows":
		out, _ := quietOutput("cmd.exe", "/d", "/c", "ver")
		return strings.TrimSpace(out)
	case "darwin":
		v, _ := quietOutput("sw_vers", "-productVersion")
		return "macOS " + strings.TrimSpace(v)
	default:
		if b, err := os.ReadFile("/etc/os-release"); err == nil {
			for _, ln := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(ln, "PRETTY_NAME=") {
					return strings.Trim(ln[len("PRETTY_NAME="):], `"`)
				}
			}
		}
		return "Linux"
	}
}

// quietOutput runs a helper program without a console window and returns its output.
func quietOutput(name string, argv ...string) (string, error) {
	c := exec.Command(name, argv...)
	hideConsole(c)
	var out bytes.Buffer
	c.Stdout = &out
	done := make(chan error, 1)
	if err := c.Start(); err != nil {
		return "", err
	}
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(20 * time.Second):
		_ = c.Process.Kill()
		return out.String(), context.DeadlineExceeded
	}
}

func gpuList() []any {
	smi, err := exec.LookPath("nvidia-smi")
	if err != nil {
		if runtime.GOOS != "windows" {
			return []any{}
		}
		smi = `C:\Windows\System32\nvidia-smi.exe`
		if !fileExists(smi) {
			return []any{}
		}
	}
	out, err := quietOutput(smi, "--query-gpu=name,memory.total,memory.used,memory.free,utilization.gpu,temperature.gpu,driver_version", "--format=csv,noheader,nounits")
	if err != nil {
		return []any{}
	}
	num := func(s string) any {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return f
		}
		return nil
	}
	list := []any{}
	for _, ln := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(ln, ",")
		if len(f) < 7 {
			continue
		}
		list = append(list, map[string]any{"name": strings.TrimSpace(f[0]), "vram_total_mb": num(f[1]), "vram_used_mb": num(f[2]), "vram_free_mb": num(f[3]),
			"util_percent": num(f[4]), "temp_c": num(f[5]), "driver": strings.TrimSpace(f[6])})
	}
	return list
}

// ---- loopback HTTP ---------------------------------------------------------------------------------------------------------

var loopClient = &http.Client{Transport: &http.Transport{Proxy: nil}}

func localGet(ctx context.Context, u string, timeout time.Duration) (int, []byte, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, "GET", u, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := loopClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, b, err
}

func localServices() map[string]any {
	v := map[string]any{"running": false}
	if st, b, err := localGet(context.Background(), "http://127.0.0.1:11434/api/tags", 2*time.Second); err == nil && st == 200 {
		var tags struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		_ = json.Unmarshal(b, &tags)
		names := []string{}
		for _, m := range tags.Models {
			names = append(names, m.Name)
		}
		v = map[string]any{"running": true, "info": map[string]any{"models": names}}
	}
	return map[string]any{"ollama": v}
}

// local_http: one request to a service on this machine (never anywhere else).
func (wk *worker) opLocalHTTP(ctx context.Context, a args) (map[string]any, error) {
	u := a.str("url")
	if !loopbackURL(u) {
		return nil, fail("not_local", "only addresses on this machine (127.0.0.1, ::1, localhost)")
	}
	method := strings.ToUpper(firstOf(a.str("method"), "GET"))
	var body io.Reader
	ctype := ""
	switch v := a["body"].(type) {
	case nil:
	case string:
		body, ctype = strings.NewReader(v), "text/plain; charset=utf-8"
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fail("bad_args", err.Error())
		}
		body, ctype = bytes.NewReader(b), "application/json"
	}
	timeout := time.Duration(clampInt(a.integer("timeout", 60), 1, 1800)) * time.Second
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, method, u, body)
	if err != nil {
		return nil, fail("bad_args", err.Error())
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if h := a.sub("headers"); h != nil {
		for k := range h {
			req.Header.Set(k, h.str(k))
		}
	}
	resp, err := loopClient.Do(req)
	if err != nil {
		return nil, fail("unreachable", err.Error())
	}
	defer resp.Body.Close()
	const max = 4 << 20
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, max+1))
	res := map[string]any{"status": resp.StatusCode, "content_type": resp.Header.Get("Content-Type"), "truncated": len(raw) > max}
	if len(raw) > max {
		raw = raw[:max]
	}
	var j any
	if json.Unmarshal(raw, &j) == nil {
		res["json"] = j
	} else {
		res["body"] = strings.ToValidUTF8(string(raw), "\uFFFD")
	}
	return res, nil
}

// ---- local model apps ------------------------------------------------------------------------------------------------------

func (wk *worker) opModelApp(ctx context.Context, a args) (map[string]any, error) {
	if a.has("custom_url") {
		u := strings.TrimRight(strings.TrimSpace(a.str("custom_url")), "/")
		if u != "" && !loopbackURL(u) {
			return nil, fail("not_local", "the model app must be on this machine")
		}
		if _, err := updatePrefs(func(p *prefs) { p.ModelAppURL = u }); err != nil {
			return nil, err
		}
	}
	return map[string]any{"custom_url": loadPrefs().ModelAppURL}, nil
}

type modelServer struct{ name, base, list string }

func (wk *worker) opModelList(ctx context.Context, a args) (map[string]any, error) {
	wait := time.Duration(clampInt(a.integer("timeout", 6), 1, 60)) * time.Second
	servers := []modelServer{{"ollama", "http://127.0.0.1:11434", "/api/tags"}, {"llamacpp", "http://127.0.0.1:8080", "/v1/models"}, {"lmstudio", "http://127.0.0.1:1234", "/v1/models"}}
	if u := loadPrefs().ModelAppURL; u != "" {
		servers = append(servers, modelServer{"custom", u, "/v1/models"})
	}
	outServers, models := []any{}, []any{}
	for _, s := range servers {
		st, b, err := localGet(ctx, s.base+s.list, wait)
		up := err == nil && st == 200
		outServers = append(outServers, map[string]any{"name": s.name, "base": s.base, "running": up})
		if !up {
			continue
		}
		var body struct {
			Models []struct {
				Name string  `json:"name"`
				Size float64 `json:"size"`
			} `json:"models"`
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(b, &body)
		for _, m := range body.Models {
			models = append(models, map[string]any{"server": s.name, "id": m.Name, "loaded": nil, "ctx": nil, "size_bytes": m.Size})
		}
		for _, m := range body.Data {
			models = append(models, map[string]any{"server": s.name, "id": m.ID, "loaded": nil, "ctx": nil})
		}
	}
	return map[string]any{"servers": outServers, "models": models}, nil
}
