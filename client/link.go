package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// localLink is what the local server writes to <data>/local-pair.json each time it starts. Nobody types a code: whoever can
// read that file (this user, on this machine) is the owner.
type localLink struct {
	URL      string `json:"url"`
	Token    string `json:"token"`
	Created  string `json:"created"`
	PID      int    `json:"pid,omitempty"`       // 0 once the server has stopped cleanly
	LoginURL string `json:"login_url,omitempty"` // the chat page with the token in its fragment
}

func linkPath() string { return filepath.Join(dataDir(), "local-pair.json") }

// readLink loads local-pair.json and refuses anything that is not a loopback address.
func readLink() (localLink, error) {
	var l localLink
	b, err := os.ReadFile(linkPath())
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, err
	}
	l.URL = strings.TrimRight(strings.TrimSpace(l.URL), "/")
	if l.Token == "" || l.URL == "" {
		return l, errors.New("local-pair.json has no url or token")
	}
	if !loopbackURL(l.URL) {
		return l, errors.New("local-pair.json points away from this machine; ignored")
	}
	return l, nil
}

// loopbackURL: http(s) to 127.0.0.0/8, ::1 or localhost only.
func loopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// chatAddress is the page "Open chat" shows when no one-use ticket could be had: the server's own address, logged in with
// the local token. The token goes in the fragment, which a browser never sends to any server.
func (l localLink) chatAddress() string {
	if l.LoginURL != "" && loopbackURL(l.LoginURL) && strings.HasPrefix(l.LoginURL, l.URL+"/") {
		return l.LoginURL
	}
	return l.URL + "/#token=" + url.QueryEscape(l.Token)
}

// ticketAddress logs the chat page in with a one-use ticket instead of the long-lived token.
func (l localLink) ticketAddress(ticket string) string {
	return l.URL + "/#ticket=" + url.QueryEscape(ticket)
}
