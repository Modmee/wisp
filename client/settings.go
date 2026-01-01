package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// prefs are the switches the person controls: on Windows from the tray, elsewhere with `wisp ask on|off` and `wisp login on|off`.
type prefs struct {
	AskBeforeActing bool   `json:"ask_before_acting"` // off by default: full control, no per-step questions
	StartAtLogin    bool   `json:"start_at_login"`
	Port            int    `json:"port,omitempty"`          // the local server's port (picked once, then kept)
	ModelAppURL     string `json:"model_app_url,omitempty"` // one more OpenAI-compatible model app on this machine (llm_config)
}

var prefsMu sync.Mutex

func prefsPath() string { return ownFile("settings.json") }

func loadPrefs() prefs {
	prefsMu.Lock()
	defer prefsMu.Unlock()
	var p prefs
	if b, err := os.ReadFile(prefsPath()); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	return p
}

// updatePrefs reads, changes and writes the settings in one step.
func updatePrefs(change func(*prefs)) (prefs, error) {
	prefsMu.Lock()
	defer prefsMu.Unlock()
	var p prefs
	if b, err := os.ReadFile(prefsPath()); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	change(&p)
	b, _ := json.MarshalIndent(p, "", "  ")
	if err := os.MkdirAll(filepath.Dir(prefsPath()), 0o700); err != nil {
		return p, err
	}
	tmp := prefsPath() + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return p, err
	}
	return p, os.Rename(tmp, prefsPath())
}

func askMode() bool { return loadPrefs().AskBeforeActing }
