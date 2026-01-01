# Wisp local API (server ⇄ desktop client ⇄ web chat)

The server (`server/`) listens on **127.0.0.1 only** (default port 47380, `--port` to change, `0` = any free port).
Everything below is what `server/core/server.js` + `server/core/hands.js` implement. This file is the contract
between the server and the desktop client (`client/`); change it here first.

## 1. Discovery: `local-pair.json`

On every start the server writes `<data>/local-pair.json` (mode 0600 on macOS/Linux; inside the user's own
profile folder on Windows):

```json
{
  "url": "http://127.0.0.1:47380",
  "token": "<43-char random, base64url>",
  "created": "2026-01-01T00:00:00.000Z",
  "started": "2026-01-01T00:00:00.000Z",
  "pid": 12345,
  "pair_link": "http://127.0.0.1:47380/pair/<CODE>",
  "pair_expires": "2026-01-01T00:10:00.000Z",
  "login_url": "http://127.0.0.1:47380/#token=<token>"
}
```

- `token` is the **local token**. It stays the same across restarts (re-read from this file) and is accepted:
  as `Authorization: Bearer <token>` on every API route (web API and desktop-client API), and by `POST /api/login`.
  Whoever can read the file (this user on this machine) is the owner. Delete the file and restart to rotate it.
- `pid` is set to `null` (and `stopped` added) on a clean stop.
- `pair_link` holds a single-use code (10 min) for a client that pairs by code instead of reading the file.

Default data folder (server `core/paths.js`, client `paths.go` must agree):

| OS | folder |
|---|---|
| Windows | `%LOCALAPPDATA%\Wisp\data` |
| macOS | `~/Library/Application Support/Wisp` |
| Linux | `$XDG_DATA_HOME/wisp` or `~/.local/share/wisp` |

`WISP_DATA_DIR` (env) or `--data` overrides it on both sides.

## 2. Request rules

- `Host` must be `127.0.0.1:<port>`, `localhost:<port>` or `[::1]:<port>`; anything else gets **421** (stops
  DNS-rebinding pages).
- Auth: login cookie (`wisp_s`, HttpOnly, SameSite=Strict) **or** `Authorization: Bearer <local token | device token>`.
- Cookie-authenticated non-GET calls must send `Content-Type: application/json` (DELETE excepted) and, if an
  `Origin` header is present, it must be this server's own origin.
- Errors: JSON `{"error": "<code>", "message": "..."}` with a 4xx/5xx status. 401 = token not accepted.

## 3. Desktop client API

Base path `/api/hands`; every route is also served under `/api/pc` (same handlers).

| Method + path | Body / query | Answer |
|---|---|---|
| `POST /api/pair` (no auth) | `{code, device_name, kind, platform, app_version, os_version}` | `{token, device_id, agent_name, server_name, device_name}` — a device token of its own |
| `POST {base}/hello` | `{version, caps:{...}}` (caps: os, arch, host, user, home, shell, paused, trusted, desktop_control, ui, permissions, ...) | `{ok, agent_name, server_time}` |
| `GET {base}/ops?wait=<s>` | long poll, wait capped at 55 s | `{items:[{id, op, args, wait_ms?}], at}` — each op is handed out once |
| `POST {base}/result?id=<op id>` | the op's result JSON (`ok:false, error, note` on failure) | `{ok:true}` |
| `POST {base}/result/part?id=<op id>&offset=<n>` | raw bytes (≤ 1 MiB per part) of the result JSON | `{ok:true}`; then `POST {base}/result?id=` with `{"parts":{"size":N,"sha256":"<hex>"}}` and the server joins the parts, checks size + sha256 and parses them |
| `GET {base}/control` / `PUT {base}/control` | `{paused, trusted}` | `{paused, trusted}` — the client's own switches, shown to the agent |
| `POST {base}/ticket` | `{}` | `{ticket, path:"/"}` — single use, 2 min; open `<url>/#ticket=<ticket>` |
| `GET {base}/xfer/<id>` | `Range: bytes=<from>-` optional | file bytes (200 / 206; 416 when nothing is left) — server → desktop |
| `PUT {base}/xfer/<id>?offset=<n>` | raw bytes, offsets must follow on | `{size}` — desktop → server (≤ 2 GB) |

A device that polls is shown as online for 90 s after its last request.

### Ops the server sends (`op` + `args`)

`status`, `info`, `exec {cmd, cwd, timeout, shell}`, `read {path}`, `write {path, content}`, `edit {path, old, new}`,
`ls {path}`, `glob {pattern, path}`, `grep {pattern, path, glob}`, `apply_patch {patch}`, `undo {path}`,
`checkpoints {path}`, `bg_start {cmd}`, `bg_read {id}`, `bg_kill {id}`, `bg_list`, `screenshot {max_width, region, display}`
(result: `b64`, `mime`, `width`, `height`, `src_width`, `src_height`, `origin_x`, `origin_y`), `open {target, args}`,
`clipboard_get`, `clipboard_set {text}`, `notify {title, text}`, `windows`, `focus {title|hwnd}`, `input {...}`,
`ui {action, x, y, text, key, target, submit, direction, amount, owner_text, user_asked, agent_name}`,
`local_http {url, method, ...}`, `xfer_get {xfer, dest, size, sha256, overwrite}`, `xfer_put {xfer, path, max_size}`.

For `ui` the server fills `owner_text` and `user_asked` with the user's latest chat message and `agent_name` with the
product name; the client's own safety check decides whether to act, ask on screen, or refuse.

Server-side gates before an op is queued (see `hands.js`):
- `exec` / `bg_start` commands matching the refusal list (`core/tools/exec.js` `REFUSE`) are refused, in every mode.
- With approvals set to **ask** (the default), `exec, write, edit, apply_patch, undo, bg_start, bg_kill, input,
  clipboard_set, open, push, local_http` wait for the user's OK in the web chat.

## 4. Web chat API (cookie or local token)

| Method + path | Notes |
|---|---|
| `GET /` (and `/pair/<code>`) | the chat page (static, CSP `script-src 'self'`) |
| `POST /api/login` | `{token}` or `{ticket}` → sets the cookie |
| `POST /api/logout` | |
| `POST /api/shutdown` | **local token only** (bearer); clean stop. `node launch.js --stop` uses it |
| `GET /api/health` | no auth: `{ok, name, version}` |
| `GET /api/state` | engine ready?, running chats, open approvals, devices, memory counts |
| `GET/PUT /api/settings` | `{engine, model, local_base_url, approvals: ask|trusted, agent_name, max_steps}`; GET also lists engines and which keys are set (never the values) |
| `PUT /api/keys` | `{name: ANTHROPIC_API_KEY|OPENAI_API_KEY|OPENROUTER_API_KEY|GEMINI_API_KEY|LOCAL_API_KEY, value}` (empty value deletes) → `<data>/keys.json` (0600) |
| `GET /api/models?engine=` | asks that engine's `/models` |
| `GET/POST /api/chats`, `PATCH/DELETE /api/chats/<id>` | |
| `GET /api/chats/<id>/messages?after=<msg id>` | `{messages, running}` |
| `POST /api/chats/<id>/send` | `{text, images?:[{mime, b64}]}` → `{message_id, queued}`; the turn runs in the background |
| `POST /api/chats/<id>/stop` | |
| `GET /api/events` | Server-Sent Events, one JSON per event: `message`, `delta` (streamed text), `tool_start`, `tool_end`, `approval`, `approval_done`, `turn_start`, `turn_end` (each has `chat_id`) |
| `GET /api/approvals`, `POST /api/approvals/<id>` | `{allow: true|false}` |
| `GET /api/memory?q=`, `DELETE /api/memory/<fact id>` | |
| `GET /api/schedule`, `DELETE /api/wakeups/<id>`, `PATCH/DELETE /api/routines/<id>` | |
| `GET /api/pages`, `GET /pages/<id>` | pages are served with CSP `sandbox` (no access to the API) |
| `GET /api/devices`, `POST /api/devices/pair-code`, `DELETE /api/devices/<id>` | |
| `GET /media/<file>` | pictures from tool results |

## 5. Outbound connections

The server itself only connects to: the engine picked in Settings (its `/chat/completions`, `/messages` or `/models`),
and — only when the agent uses them for the user — web_search (html.duckduckgo.com), web_fetch (the URL asked for),
and the locally installed browser (started with background networking, sync and component updates switched off).
No update checks, telemetry or analytics. The desktop client only dials the loopback URL in `local-pair.json`.

## 6. Package layout and starting the server (for the desktop client)

`tools/package.sh` builds one archive per OS. Unpacked:

    Wisp-desktop-<ver>-<os>/
      Wisp(.exe)            the desktop client (Windows: built with -H windowsgui, no console)
      runtime/node(.exe)    official Node 22 LTS binary from nodejs.org (checked against SHASUMS256.txt) + its LICENSE
      server/               launch.js, core/, package.json  (no node_modules: zero dependencies)
      start-server.cmd | start-server.sh   start the server alone, in a terminal (for people without the client)
      README.txt, LICENSE

The client starts the server as a child process from its own folder (`installDir()`):

    <install>/runtime/node(.exe) <install>/server/launch.js --data <dataDir> --port <port>

- `--port 0` picks any free port; the real URL is always in `<data>/local-pair.json` once the server is up (poll for
  the file with a `pid` equal to the child's pid, or for `GET /api/health` → 200).
- Exit codes: `0` clean stop, `1` start failed (message on stderr), `2` bad arguments, `3` the port is in use
  (start again with another port or `0`).
- Stop: `POST /api/shutdown` with `Authorization: Bearer <local token>` (what `launch.js --stop --data <dir>` does);
  SIGTERM / SIGINT / CTRL_BREAK also stop it cleanly. The server exits within 8 s at most.
- Windows: start it with `CREATE_NO_WINDOW` so no console appears. The server writes its log to `<data>/logs/server.log`.
