//go:build windows

package main

import (
	"encoding/base64"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

const createNoWindow = 0x08000000

// hideConsole: children never flash a console window.
func hideConsole(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.HideWindow = true
	c.SysProcAttr.CreationFlags |= createNoWindow
}

func detachGroup(c *exec.Cmd) {
	hideConsole(c)
	c.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

// stopTree ends a process and its children (taskkill walks the tree).
func stopTree(p *os.Process, graceful bool) {
	if p == nil {
		return
	}
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid))
	hideConsole(k)
	if k.Run() != nil {
		_ = p.Kill()
	}
}

// psEncoded turns a script into PowerShell's -EncodedCommand form (UTF-16LE, base64): no quoting problems.
func psEncoded(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

const psPrelude = "$ProgressPreference='SilentlyContinue';[Console]::OutputEncoding=[Text.Encoding]::UTF8;$OutputEncoding=[Text.Encoding]::UTF8;"

// shellFor picks PowerShell by default; "pwsh" and "cmd" may be asked for.
func shellFor(name, script string) (*exec.Cmd, string) {
	switch name {
	case "cmd":
		c := exec.Command("cmd.exe")
		c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + script + `"`}
		return c, "cmd"
	case "pwsh":
		if p, err := exec.LookPath("pwsh.exe"); err == nil {
			return exec.Command(p, "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", psEncoded(psPrelude+script)), "pwsh"
		}
	}
	return exec.Command("powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", psEncoded(psPrelude+script)), "powershell"
}

func defaultShellName() string { return "powershell" }

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}
