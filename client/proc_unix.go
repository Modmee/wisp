//go:build !windows

package main

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// detachGroup puts the child in its own process group so the whole tree can be stopped at once.
func detachGroup(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Setpgid = true
}

// stopTree ends a child and everything it started. graceful sends SIGTERM first.
func stopTree(p *os.Process, graceful bool) {
	if p == nil {
		return
	}
	sig := syscall.SIGKILL
	if graceful {
		sig = syscall.SIGTERM
	}
	if err := syscall.Kill(-p.Pid, sig); err != nil {
		_ = p.Signal(sig)
	}
}

// shellFor picks the shell for exec: zsh on macOS, sh elsewhere; "bash", "sh" or "zsh" may be asked for by name.
func shellFor(name, script string) (*exec.Cmd, string) {
	pick := "/bin/sh"
	if runtime.GOOS == "darwin" {
		pick = "/bin/zsh"
	}
	switch name {
	case "bash", "sh", "zsh":
		if p, err := exec.LookPath(name); err == nil {
			pick = p
		}
	}
	if _, err := os.Stat(pick); err != nil {
		pick = "/bin/sh"
	}
	return exec.Command(pick, "-c", script), pick
}

func defaultShellName() string {
	if runtime.GOOS == "darwin" {
		return "zsh"
	}
	return "sh"
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func hideConsole(c *exec.Cmd) { detachGroup(c) }
