package main

import (
	"regexp"
	"strings"
)

// The guard decides, for each desktop step, whether it goes ahead, needs the person's yes, or is never done.
//
// Full control is the default: steps go ahead without questions. Some places are never touched whatever the setting:
// password fields, payment buttons, the OS's security / account / permission settings, password managers, the lock screen and
// this program's own windows. With "Ask before acting" switched on, sends, deletes and other steps that cannot be taken back
// ask the person on this machine first. Nothing in a request can skip that question: the request's arguments come from the
// agent, so they cannot stand in for the person's yes.

type step struct {
	Action    string   // observe, click, double_click, right_click, middle_click, move, type, key, scroll, open, focus
	App       string   // the program in front (process name), any case
	Title     string   // its window title
	Locked    bool     // lock screen or a secure desktop
	Own       bool     // one of this program's own windows
	Labels    []string // what the target control says (name, id)
	Password  bool     // the target control (or the focused field) takes a password
	Text      string   // type: the text
	Keys      string   // key: the combo
	Submit    bool     // type: Enter afterwards
	Target    string   // open: what is opened
	SearchBox bool     // the field is a search or address bar (Enter there only navigates)
	AskFirst  bool     // the "Ask before acting" switch
	Blind     bool     // the target control could not be read (Linux, or an app without accessibility info)
}

type ruling struct {
	Verdict  string // go, ask, never
	Reason   string // never: why (password_field, payment, security_settings, password_manager, lock_screen, own_window)
	Question string // ask: what the person is asked
}

var allowStep = ruling{Verdict: "go"}

func never(reason string) ruling { return ruling{Verdict: "never", Reason: reason} }

// ---- what is never touched -----------------------------------------------------------------------------------------------

var lockApps = set("lockapp.exe", "logonui.exe", "loginwindow", "screensaverengine", "gnome-screensaver", "xscreensaver", "light-locker", "i3lock", "swaylock", "kscreenlocker_greet")

var securityApps = set(
	// Windows: elevation and credential prompts, security center, policy and registry tools
	"consent.exe", "credentialuibroker.exe", "securityhealthui.exe", "securityhealthhost.exe", "useraccountcontrolsettings.exe",
	"regedit.exe", "gpedit.exe", "secpol.exe", "mmc.exe", "msconfig.exe", "wf.exe", "certmgr.exe", "bitlockerwizard.exe", "bitlockerwizardelev.exe",
	"netplwiz.exe", "lusrmgr.exe", "rstrui.exe", "systempropertiesprotection.exe",
	// macOS: authorization dialogs and the local authentication sheet
	"securityagent", "coreautha", "universalaccessauthwarn", "authorizationhost",
	// Linux: polkit agents
	"polkit-gnome-authentication-agent-1", "polkit-kde-authentication-agent-1", "lxpolkit", "pkexec",
)

var settingsApps = set("systemsettings.exe", "control.exe", "system settings", "system preferences", "gnome-control-center", "systemsettings", "kcmshell5", "kcmshell6", "xfce4-settings-manager")

// the pages of a settings app that grant or take away protection, accounts or permissions
var securityPage = regexp.MustCompile(`(?i)\b(privacy|security|sign-?in options|accounts?|users?( (&|and) groups)?|family|passwords?|passkeys?|touch id|face id|windows hello|login items|firewall|defender|virus|bitlocker|filevault|encryption|gatekeeper|permissions?|full disk access|accessibility|screen recording|input monitoring|automation|developer mode|for developers|user account control|recovery|reset this pc|lock screen|screen lock|credential)\b`)

var passwordManagers = set(
	"1password.exe", "1password", "bitwarden.exe", "bitwarden", "keepass.exe", "keepassxc.exe", "keepassxc", "lastpass.exe", "dashlane.exe",
	"enpass.exe", "enpass", "nordpass.exe", "proton pass.exe", "proton pass", "authy.exe", "authy desktop.exe", "keychain access", "passwords",
	"seahorse", "kwalletmanager5", "kwalletmanager", "credwiz.exe",
)

var passwordManagerTitle = regexp.MustCompile(`(?i)\b(1password|bitwarden|keepass(xc)?|lastpass|dashlane|nordpass|proton pass|enpass|password manager|credential manager|keychain access|saved passwords|recovery codes?|authenticator)\b`)

// settings pages opened by address: ms-settings:privacy..., x-apple.systempreferences:...security
var securityURI = regexp.MustCompile(`(?i)^(ms-settings:(privacy|signinoptions|yourinfo|emailandaccounts|otherusers|family|windowsdefender|recovery|developers|lockscreen)|x-apple\.systempreferences:.*(security|privacy|users|password|touchid|loginitems)|windowsdefender:)`)

var autofillLabel = regexp.MustCompile(`(?i)^(use (saved |suggested |strong )?password|suggest(ed)? (strong )?password|fill password|autofill|show password)$`)

// when the field cannot be read, a window that is asking for a sign-in or a secret is treated as a password field
var secretTitle = regexp.MustCompile(`(?i)\b(password|passcode|passphrase|pin code|unlock|sign ?in|log ?in|authenticat\w*|verification code|2fa|one-time code)\b`)

// buttons that spend money
var payWords = regexp.MustCompile(`(?i)(^|\b)(pay( now)?|buy( now)?|purchase|place (your )?order|complete (purchase|order|payment)|confirm (purchase|payment|order)|confirm and pay|send money|transfer money|authori[sz]e payment|top up|order now|subscribe and pay|checkout|check out|pay with \w+|make (a )?payment|donate)\b`)

// ---- what asks first when the switch is on -------------------------------------------------------------------------------

type irreversible struct {
	label *regexp.Regexp
	name  string
}

var irreversibleKinds = []irreversible{
	{regexp.MustCompile(`(?i)\b(send|reply all|reply)\b`), "send"},
	{regexp.MustCompile(`(?i)\b(post|publish|tweet|share|upload|comment)\b`), "post"},
	{regexp.MustCompile(`(?i)\b(delete|remove|erase|wipe|discard|trash|clear all|empty (recycle bin|trash)|permanently delete)\b`), "delete"},
	{regexp.MustCompile(`(?i)\b(submit|confirm|accept|decline|rsvp|agree)\b`), "submit"},
	{regexp.MustCompile(`(?i)\b(book|reserve)\b`), "book"},
	{regexp.MustCompile(`(?i)\b(unsubscribe|cancel (order|subscription|booking|reservation|membership)|leave|end call|block|report)\b`), "cancel"},
	{regexp.MustCompile(`(?i)\b(uninstall|install|reset|format|overwrite|replace|shut ?down|restart|sign out|log ?out)\b`), "system"},
	{regexp.MustCompile(`(?i)\b(forward|call|dial)\b`), "forward"},
}

var searchLabel = regexp.MustCompile(`(?i)\b(search|find|address( and search)? bar|address|url|location|go to|filter|omnibox)\b`)

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func lowerApp(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func shortLabels(ls []string) []string {
	var out []string
	for _, l := range ls {
		l = strings.Join(strings.Fields(l), " ")
		if l != "" && len([]rune(l)) <= 60 {
			out = append(out, l)
		}
	}
	return out
}

func anyMatch(ls []string, re *regexp.Regexp) bool {
	for _, l := range ls {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

// pressesEnter: the step ends with Enter (a key combo made of Enter, or text with submit).
func pressesEnter(s step) bool {
	if s.Action == "type" && (s.Submit || strings.HasSuffix(s.Text, "\n")) {
		return true
	}
	if s.Action != "key" {
		return false
	}
	c, ok := parseChord(s.Keys)
	return ok && c.Key == "enter"
}

// hasMods: the chord holds exactly these modifiers.
func hasMods(c chord, mods ...string) bool {
	if len(c.Mods) != len(mods) {
		return false
	}
	for _, m := range mods {
		found := false
		for _, x := range c.Mods {
			found = found || x == m
		}
		if !found {
			return false
		}
	}
	return true
}

// pastes: the key combination pastes the clipboard (Ctrl+V, Cmd+V, Shift+Insert).
func pastes(keys string) bool {
	c, ok := parseChord(keys)
	if !ok {
		return false
	}
	return (c.Key == "v" && (hasMods(c, "ctrl") || hasMods(c, "meta") || hasMods(c, "ctrl", "shift"))) || (c.Key == "insert" && hasMods(c, "shift"))
}

// judge is the whole rule set.
func judge(s step) ruling {
	app := lowerApp(s.App)
	title := strings.TrimSpace(s.Title)
	if s.Locked || lockApps[app] {
		return never("lock_screen")
	}
	if s.Own {
		return never("own_window")
	}
	if securityApps[app] {
		return never("security_settings")
	}
	if settingsApps[app] && (securityPage.MatchString(title) || anyMatch(shortLabels(s.Labels), securityPage)) {
		return never("security_settings")
	}
	if passwordManagers[app] || passwordManagerTitle.MatchString(title) {
		return never("password_manager")
	}
	if s.Action == "open" && securityURI.MatchString(strings.TrimSpace(s.Target)) {
		return never("security_settings")
	}
	labels := shortLabels(s.Labels)
	writes := s.Action == "type" || (s.Action == "key" && pastes(s.Keys))
	if s.Password && writes {
		return never("password_field")
	}
	if s.Blind && writes && secretTitle.MatchString(title) {
		return never("password_field")
	}
	if anyMatch(labels, autofillLabel) && s.Action != "observe" {
		return never("password_field")
	}
	clicks := strings.HasSuffix(s.Action, "click")
	if (clicks || pressesEnter(s)) && anyMatch(labels, payWords) {
		return never("payment")
	}
	if !s.AskFirst {
		return allowStep
	}
	// ---- Ask before acting ----
	if !clicks && !pressesEnter(s) && !(s.Action == "key" && deletesKey(s.Keys)) {
		return allowStep
	}
	kind := ""
	for _, k := range irreversibleKinds {
		if anyMatch(labels, k.label) {
			kind = k.name
			break
		}
	}
	if kind == "" && pressesEnter(s) && !s.SearchBox {
		kind = "send" // Enter in a message box sends it
	}
	if kind == "" && s.Action == "key" && deletesKey(s.Keys) {
		kind = "delete"
	}
	if kind == "" {
		return allowStep
	}
	what := "press Enter"
	if len(labels) > 0 && !pressesEnter(s) {
		what = `click "` + labels[0] + `"`
	}
	where := s.App
	if title != "" {
		where = title
	}
	return ruling{Verdict: "ask", Reason: kind, Question: "The assistant wants to " + what + " in " + where + " (" + kind + "). Allow?"}
}

// deletesKey: Shift+Delete skips the recycle bin; Cmd+Backspace (with or without Option) moves to the trash on macOS;
// a plain Delete on a selected file deletes it too, but it also edits text, so it is only counted on a file manager.
func deletesKey(keys string) bool {
	c, ok := parseChord(keys)
	if !ok {
		return false
	}
	switch {
	case c.Key == "delete" && hasMods(c, "shift"):
		return true
	case (c.Key == "backspace" || c.Key == "delete") && (hasMods(c, "meta") || hasMods(c, "meta", "alt")):
		return true
	}
	return false
}

// searchish: the control is a search or address field.
func searchish(c control) bool {
	return searchLabel.MatchString(c.Name) || searchLabel.MatchString(c.Ident) || strings.Contains(strings.ToLower(c.Role), "search") || strings.Contains(strings.ToLower(c.Role), "combobox") && searchLabel.MatchString(c.Name)
}
