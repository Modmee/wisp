package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// envName is this product's environment variable for one setting, e.g. <COMMAND>_DATA_DIR.
func envName(k string) string { return strings.ToUpper(brandCommand) + "_" + k }

// dataDir is where the server keeps its data and where this program keeps its own small files. It is the same folder the
// server picks by itself when started without --data.
func dataDir() string {
	if v := os.Getenv(envName("DATA_DIR")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		if v := os.Getenv("LOCALAPPDATA"); v != "" {
			return filepath.Join(v, brandFolder, "data")
		}
		return filepath.Join(home, "AppData", "Local", brandFolder, "data")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", brandFolder)
	default:
		if v := os.Getenv("XDG_DATA_HOME"); v != "" {
			return filepath.Join(v, brandCommand)
		}
		return filepath.Join(home, ".local", "share", brandCommand)
	}
}

// installDir is the folder this executable sits in (runtime/ and server/ are next to it).
func installDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return filepath.Dir(exe)
}

// ownFiles: this program's own state, kept apart from the server's files.
func ownDir() string { return filepath.Join(dataDir(), "desktop") }

func ownFile(name string) string { return filepath.Join(ownDir(), name) }

// expandHome turns a leading ~ into the user's home folder and makes relative paths start at the home folder.
func expandHome(p string) string {
	home, _ := os.UserHomeDir()
	p = strings.TrimSpace(p)
	switch {
	case p == "" || p == "~":
		return home
	case strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`):
		return filepath.Join(home, p[2:])
	case !filepath.IsAbs(p) && !(runtime.GOOS == "windows" && strings.HasPrefix(p, `\\`)):
		return filepath.Join(home, p)
	}
	return filepath.Clean(p)
}
