//go:build !linux && !windows && !darwin

package main

func newDesktop() desktop { return noDesk{} }
