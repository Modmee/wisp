//go:build !linux && !darwin && !windows

package main

import "errors"

func setAutostart(on bool) error { return errors.New("start at login is not supported on this system") }
func autostartOn() bool          { return false }
