package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// helper runs another program on this machine (hidden, with a deadline) and returns what it printed. When it fails, the
// error carries the first line it wrote to stderr.
func helper(wait time.Duration, stdin string, name string, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	c := exec.CommandContext(ctx, name, argv...)
	hideConsole(c)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	err := c.Run()
	if ctx.Err() != nil {
		return out.String(), &toolError{msg: name + " took too long", code: -1, late: true}
	}
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if i := strings.IndexByte(msg, '\n'); i > 0 {
			msg = msg[:i]
		}
		if msg == "" {
			msg = err.Error()
		}
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return out.String(), &toolError{msg: name + ": " + msg, code: code}
	}
	return out.String(), nil
}

// toolError is a helper program that failed: its exit code (-1 if it never ran or was stopped) and first stderr line.
type toolError struct {
	msg  string
	code int
	late bool
}

func (e *toolError) Error() string { return e.msg }

// exitCode of a helper error: -1 when unknown, -2 when it ran past its deadline.
func exitCode(err error) int {
	var te *toolError
	if errors.As(err, &te) {
		if te.late {
			return -2
		}
		return te.code
	}
	return -1
}

func newCommand(name string, argv ...string) *exec.Cmd { return exec.Command(name, argv...) }

// have says whether a program is on the PATH.
func have(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// firstHave is the first program of the list that is installed, or "".
func firstHave(names ...string) string {
	for _, n := range names {
		if have(n) {
			return n
		}
	}
	return ""
}
