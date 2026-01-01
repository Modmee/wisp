//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// runUI: macOS and Linux have no tray here; the program runs until `<command> stop`, Ctrl+C or a signal.
func runUI(a *appState) { <-a.ctx.Done() }

func onSignal(quit func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-ch
		quit()
	}()
}

func attachConsole()   {}
func hasConsole() bool { return true }

func showMessage(title, text string) { fmt.Fprintln(os.Stderr, text) }
