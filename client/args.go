package main

import (
	"fmt"
	"strconv"
	"strings"
)

// args is one request's arguments as the server sent them (decoded JSON).
type args map[string]any

func (a args) str(k string) string {
	switch v := a[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func (a args) has(k string) bool { _, ok := a[k]; return ok && a[k] != nil }

func (a args) num(k string, def float64) float64 {
	switch v := a[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f
		}
	}
	return def
}

func (a args) integer(k string, def int) int { return int(a.num(k, float64(def))) }

func (a args) flag(k string) bool {
	switch v := a[k].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1" || v == "yes"
	case float64:
		return v != 0
	}
	return false
}

func (a args) sub(k string) args {
	if m, ok := a[k].(map[string]any); ok {
		return args(m)
	}
	return nil
}

func (a args) list(k string) []any {
	if l, ok := a[k].([]any); ok {
		return l
	}
	return nil
}

// failure is an op that did not do what was asked. Code is the short error the agent sees; Info goes along as the result.
type failure struct {
	Code string
	Info map[string]any
}

func (f *failure) Error() string {
	if n, ok := f.Info["note"].(string); ok && n != "" {
		return f.Code + ": " + n
	}
	return f.Code
}

func fail(code, note string) *failure {
	if note == "" {
		return &failure{Code: code, Info: map[string]any{}}
	}
	return &failure{Code: code, Info: map[string]any{"note": note}}
}

func failWith(code string, info map[string]any) *failure { return &failure{Code: code, Info: info} }

// clip shortens s to n bytes on a rune boundary.
func clip(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n], true
}
