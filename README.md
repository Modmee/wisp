# Wisp

A private assistant that lives on your own computer: a local server (Node 22, no dependencies) plus a desktop app that
gives it hands on Windows, macOS and Linux. It listens on 127.0.0.1 only and talks to nothing but the model provider you
pick (Anthropic, OpenAI, OpenRouter, Gemini or a local OpenAI-compatible server) and the web pages you ask it to use.

    server/          the server: agent loop, memory (SQLite FTS5), skills, wakeups/routines, pages, web, browser, files,
                     commands, desktop-app API, local web chat
    tools/           package.sh (desktop packages), test-linux.sh, win-smoke.ps1, scan.py, rename.sh
    API.md           the local API (server, desktop app, web chat)

Run from source: `node server/launch.js --data ./data --port 47380`, then open the `login_url` in `data/local-pair.json`.
Tests: `node server/test/unit.js`. Packages: `tools/package.sh` (needs Go for the desktop app in `client/`).
Rename everything: `tools/rename.sh NewName`. License: MIT.
