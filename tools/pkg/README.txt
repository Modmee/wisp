Wisp @VERSION@ - a private assistant that lives on your own computer
=====================================================================

Wisp runs on this computer only. It listens on 127.0.0.1 (nothing else on your network can reach it), keeps its
memory, chats and keys in your own user folder, and talks to nothing except the AI provider you pick and the web
pages or searches you ask it for. No account, no telemetry, no update checks.


1. Install
----------
Unpack this folder anywhere you like (for example your Documents or Applications folder) and keep its parts together:
@CLIENT@ (the desktop app), runtime/ (Node.js), server/ (the assistant).

  Windows   double-click Wisp.exe. If SmartScreen says "Windows protected your PC", choose More info > Run anyway
            (the app is not code-signed).
  macOS     double-click Wisp. The app is not signed with an Apple certificate, so the first time: right-click >
            Open > Open, or in Terminal:  xattr -dr com.apple.quarantine <this folder>
            Desktop control needs Accessibility and Screen Recording permission (System Settings > Privacy &
            Security); macOS asks the first time it is used.
  Linux     run ./Wisp . Desktop control on Linux needs an X11 session (xdotool, xclip and a screenshot tool such
            as scrot or gnome-screenshot); files, commands and the chat work everywhere.

The app starts the assistant in the background and opens the chat in your browser. Without the app you can start
the assistant alone: start-server.cmd (Windows) or ./start-server.sh (macOS, Linux); it prints the address to open.

Data folder (memory, chats, keys, logs):
  Windows   %LOCALAPPDATA%\Wisp\data
  macOS     ~/Library/Application Support/Wisp
  Linux     ~/.local/share/wisp   (or $XDG_DATA_HOME/wisp)


2. Pick an engine
-----------------
The first time the chat opens it shows Settings. Pick one engine and paste its key:
  Anthropic (Claude)     ANTHROPIC_API_KEY   console.anthropic.com
  OpenAI                 OPENAI_API_KEY      platform.openai.com
  OpenRouter             OPENROUTER_API_KEY  openrouter.ai (many models with one key)
  Google Gemini          GEMINI_API_KEY      aistudio.google.com
  Local                  any OpenAI-compatible server on your machine, e.g. LM Studio (http://127.0.0.1:1234/v1)
                         or Ollama (http://127.0.0.1:11434/v1); a key is usually not needed
Press "Load models" to pick a model. Keys are stored only in keys.json in your data folder (readable only by you),
never in this program folder. Instead you can set the same names as environment variables; those are never written
to disk. Signing in with a Claude or ChatGPT subscription is not supported; use an API key or a local model.


3. What it can do on your computer
----------------------------------
Wisp has full control of your desktop through the app: it can run commands (PowerShell on Windows, the shell on
macOS/Linux), read, write and edit files, take screenshots, click and type in other programs, use the clipboard,
open programs and links, drive its own browser window, search the web, remember things you tell it, keep skills,
make small web pages, and wake itself up later or on a schedule.

Approvals: in Settings, "Ask first" (the default) makes it wait for your OK in the chat before it runs a command,
changes a file, types or clicks, or opens something. "Trusted" lets it act without asking.

It still refuses, whatever the setting:
  - commands that wipe or format disks or erase the whole system or home folder (rm -rf /, format, diskpart,
    Format-Volume, mkfs, dd to a disk, deleting shadow copies or backups), turning off the firewall, virus
    protection, boot security or System Integrity Protection, and fork bombs
  - in other programs: typing into password fields, pressing payment buttons, changing the operating system's
    security, account or permission settings, password managers, the lock screen, and its own windows
  - storing passwords or keys in its memory
The app's own switches (Pause, Ask before acting) are in its window; Pause stops all desktop actions at once.


4. Rename it
------------
Everything is called "Wisp" only because of one setting. To give it another name, get the source and run
  tools/rename.sh NewName
then build the packages again (tools/package.sh). In the chat you can also give the assistant itself any name
(Settings > Assistant name).


5. Uninstall
------------
  1. Quit the app (or stop the server: runtime/node server/launch.js --stop).
  2. Delete this folder.
  3. Delete the data folder listed above to remove memory, chats and keys as well.
Nothing else is installed: no services, no registry entries, no login items unless you added one yourself.
