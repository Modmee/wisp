package main

// Every user-visible name of the product lives here and nowhere else. The rename tool rewrites only this file.

const (
	brandName    = "Wisp"  // shown in the tray, dialogs and the chat window title
	brandFolder  = "Wisp"  // the data folder name (%LOCALAPPDATA%\<folder>\data, ~/Library/Application Support/<folder>)
	brandCommand = "wisp"  // the command name, the Linux data folder (~/.local/share/<command>) and env prefix (<COMMAND>_DATA_DIR)
	appVersion   = "1.0.0" // reported to the local server in the hello
)
