//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// setAutostart writes (or removes) an XDG autostart entry that starts the program in the background at login.
func setAutostart(on bool) error {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	f := filepath.Join(base, "autostart", brandCommand+".desktop")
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
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return err
	}
	body := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=%s\nExec=\"%s\" --background\nX-GNOME-Autostart-enabled=true\nNoDisplay=true\n", brandName, exe)
	return os.WriteFile(f, []byte(body), 0o600)
}

func autostartOn() bool {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	return fileExists(filepath.Join(base, "autostart", brandCommand+".desktop"))
}
