//go:build darwin

package main

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
)

func agentFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", "app."+brandCommand+".plist")
}

// setAutostart writes (or removes) a LaunchAgent that starts the program in the background at login.
func setAutostart(on bool) error {
	f := agentFile()
	if !on {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	body := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>app.%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>--background</string></array>
  <key>RunAtLoad</key><true/>
  <key>ProcessType</key><string>Interactive</string>
</dict>
</plist>
`, html.EscapeString(brandCommand), html.EscapeString(exe))
	return os.WriteFile(f, []byte(body), 0o644)
}

func autostartOn() bool { return fileExists(agentFile()) }
