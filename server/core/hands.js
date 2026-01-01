'use strict';
// The desktop client ("hands"): pairing, the op queue it long-polls, results (in parts when big), file transfers, and the
// `pc` tool the agent uses to act through it. Protocol: API.md. Everything here is served on 127.0.0.1 only.
const fs = require('fs');
const path = require('path');
const crypto = require('crypto');
const { rid, sha256, now, iso, clip, HttpError } = require('./util');
const { refusal } = require('./tools/exec');

const PART_MAX = 1024 * 1024;           // one result part (client sends <= 900 KiB)
const RESULT_MAX = 64 * 1024 * 1024;     // one whole result
const CODE_TTL = 10 * 60 * 1000;
const ONLINE_MS = 90 * 1000;
const XFER_TTL = 3 * 3600 * 1000;

const CLIENT_OPS = ['status', 'info', 'exec', 'read', 'write', 'edit', 'ls', 'glob', 'grep', 'apply_patch', 'undo', 'checkpoints',
  'bg_start', 'bg_read', 'bg_kill', 'bg_list', 'screenshot', 'open', 'clipboard_get', 'clipboard_set', 'notify', 'windows',
  'focus', 'input', 'ui', 'local_http'];
const RISKY_OPS = new Set(['exec', 'write', 'edit', 'apply_patch', 'undo', 'bg_start', 'bg_kill', 'input', 'clipboard_set', 'open', 'push', 'local_http']);

function createHands({ db, P, brand, log, localToken }) {
  const codes = new Map();      // sha256(code) -> expiry
  const queues = new Map();     // deviceId -> [item]
  const waiters = new Map();    // deviceId -> Set(fn)
  const pending = new Map();    // qid -> { resolve, timer, deviceId, parts: Map(offset -> Buffer) }
  const xfers = new Map();      // xferId -> { deviceId, dir: 'out'|'in', path, size, sha256, expires }

  const localHash = sha256(localToken);
  // the local token (in local-pair.json) is also a device token for a client on this same computer
  if (!db.get('SELECT id FROM devices WHERE id = ?', 'local')) {
    db.run("INSERT INTO devices (id, name, token_hash, kind, created) VALUES ('local', 'This computer', ?, 'local', ?)", localHash, now());
  } else db.run("UPDATE devices SET token_hash = ? WHERE id = 'local'", localHash);

  function newCode() {
    const code = crypto.randomBytes(6).toString('base64url').replace(/[-_]/g, 'x').toUpperCase();
    codes.set(sha256(code), now() + CODE_TTL);
    return { code, expires: iso(now() + CODE_TTL) };
  }

  function redeem(body) {
    const code = String((body && body.code) || '').trim().toUpperCase();
    const h = sha256(code);
    const exp = codes.get(h);
    if (!code || !exp || exp < now()) throw new HttpError(403, 'bad_code', 'the pairing code is wrong or expired');
    codes.delete(h);
    const token = rid(32);
    const id = 'd_' + rid(6);
    const name = String(body.device_name || 'Desktop').slice(0, 80);
    db.run('INSERT INTO devices (id, name, token_hash, kind, created, last_seen) VALUES (?, ?, ?, ?, ?, ?)', id, name, sha256(token), String(body.kind || '').slice(0, 20), now(), now());
    log(`paired device ${id} (${name})`);
    return { token, device_id: id, agent_name: brand.name, server_name: brand.name, device_name: name };
  }

  function deviceFor(token) {
    if (!token) return null;
    return db.get('SELECT * FROM devices WHERE token_hash = ?', sha256(token)) || null;
  }

  function touch(dev) {
    db.run('UPDATE devices SET last_seen = ? WHERE id = ?', now(), dev.id);
  }

  function list() {
    return db.all('SELECT id, name, kind, created, last_seen, caps, paused, trusted FROM devices ORDER BY created').map((d) => ({
      id: d.id, name: d.name, kind: d.kind, online: !!d.last_seen && now() - d.last_seen < ONLINE_MS, last_seen: d.last_seen ? iso(d.last_seen) : null,
      paused: !!d.paused, trusted: !!d.trusted, caps: d.caps ? JSON.parse(d.caps) : null,
    })).filter((d) => d.id !== 'local' || d.last_seen);
  }

  function remove(id) {
    if (id === 'local') throw new HttpError(400, 'local', 'the local link is removed by deleting local-pair.json and restarting');
    return db.run('DELETE FROM devices WHERE id = ?', String(id)).changes > 0;
  }

  function wake(deviceId) {
    const w = waiters.get(deviceId);
    if (w) for (const fn of [...w]) fn();
  }

  // Queue an op for a device and wait for its result.
  function send(deviceId, op, args, { timeoutMs = 130000, waitMs } = {}) {
    const id = 'op_' + rid(9);
    const q = queues.get(deviceId) || [];
    q.push({ id, op, args: args || {}, wait_ms: waitMs || undefined, queued: now() });
    queues.set(deviceId, q);
    wake(deviceId);
    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        pending.delete(id);
        const qq = queues.get(deviceId) || [];
        const still = qq.findIndex((x) => x.id === id);
        if (still >= 0) qq.splice(still, 1);
        resolve({ ok: false, error: still >= 0 ? 'the desktop client did not pick this up (is it running?)' : 'no answer from the desktop client in time' });
      }, timeoutMs);
      pending.set(id, { resolve, timer, deviceId, parts: new Map() });
    });
  }

  async function poll(dev, waitS) {
    touch(dev);
    const take = () => {
      const q = queues.get(dev.id) || [];
      if (!q.length) return null;
      queues.set(dev.id, []);
      return q.map(({ id, op, args, wait_ms }) => ({ id, op, args, wait_ms }));
    };
    let items = take();
    if (!items && waitS > 0) {
      items = await new Promise((resolve) => {
        const set = waiters.get(dev.id) || new Set();
        waiters.set(dev.id, set);
        const done = (v) => { clearTimeout(t); set.delete(fn); resolve(v); };
        const fn = () => { const it = take(); if (it) done(it); };
        const t = setTimeout(() => done(null), Math.min(waitS, 55) * 1000);
        set.add(fn);
      });
      touch(dev);
    }
    return { items: items || [], at: iso() };
  }

  function part(dev, qid, offset, buf) {
    const p = pending.get(qid);
    if (!p || p.deviceId !== dev.id) throw new HttpError(404, 'unknown_op', 'no such op waiting');
    if (buf.length > PART_MAX) throw new HttpError(413, 'too_big', 'part too big');
    const total = [...p.parts.values()].reduce((n, b) => n + b.length, 0) + buf.length;
    if (total > RESULT_MAX) throw new HttpError(413, 'too_big', 'result too big');
    p.parts.set(Number(offset) || 0, buf);
  }

  function result(dev, qid, body) {
    const p = pending.get(qid);
    if (!p || p.deviceId !== dev.id) throw new HttpError(404, 'unknown_op', 'no such op waiting');
    let res = body;
    if (res && res.parts && typeof res.parts === 'object' && res.parts.size) {
      const offs = [...p.parts.keys()].sort((a, b) => a - b);
      const whole = Buffer.concat(offs.map((o) => p.parts.get(o)));
      if (whole.length !== Number(res.parts.size)) throw new HttpError(400, 'size', 'parts do not add up');
      if (res.parts.sha256 && crypto.createHash('sha256').update(whole).digest('hex') !== String(res.parts.sha256).toLowerCase()) throw new HttpError(400, 'sha256', 'parts checksum mismatch');
      res = JSON.parse(whole.toString('utf8'));
    }
    clearTimeout(p.timer);
    pending.delete(qid);
    p.resolve(res && typeof res === 'object' ? res : { ok: true, value: res });
  }

  function hello(dev, body) {
    const caps = (body && body.caps) || {};
    db.run('UPDATE devices SET caps = ?, last_seen = ?, paused = ?, trusted = ? WHERE id = ?', JSON.stringify(caps).slice(0, 20000), now(), caps.paused ? 1 : 0, caps.trusted ? 1 : 0, dev.id);
    return { ok: true, agent_name: brand.name, server_time: iso() };
  }

  function control(dev, body) {
    if (body) db.run('UPDATE devices SET paused = ?, trusted = ? WHERE id = ?', body.paused ? 1 : 0, body.trusted ? 1 : 0, dev.id);
    const d = db.get('SELECT paused, trusted FROM devices WHERE id = ?', dev.id);
    return { paused: !!d.paused, trusted: !!d.trusted };
  }

  // ---- transfers ----
  function stageOut(deviceId, file) {
    const st = fs.statSync(file);
    const sum = crypto.createHash('sha256').update(fs.readFileSync(file)).digest('hex');
    const id = 'x_' + rid(9);
    xfers.set(id, { deviceId, dir: 'out', path: file, size: st.size, sha256: sum, expires: now() + XFER_TTL });
    return { id, size: st.size, sha256: sum };
  }
  function stageIn(deviceId) {
    const id = 'x_' + rid(9);
    const file = path.join(P.xfer, `${id}.part`);
    xfers.set(id, { deviceId, dir: 'in', path: file, size: 0, expires: now() + XFER_TTL });
    return { id, file };
  }
  function xferGet(dev, id, range) {
    const x = xfers.get(id);
    if (!x || x.deviceId !== dev.id || x.dir !== 'out' || x.expires < now()) throw new HttpError(404, 'unknown_xfer', 'no such transfer');
    const from = range ? Number((String(range).match(/bytes=(\d+)-/) || [])[1] || 0) : 0;
    return { file: x.path, size: x.size, from };
  }
  function xferPut(dev, id, offset, buf) {
    const x = xfers.get(id);
    if (!x || x.deviceId !== dev.id || x.dir !== 'in' || x.expires < now()) throw new HttpError(404, 'unknown_xfer', 'no such transfer');
    const off = Number(offset) || 0;
    if (off !== x.size) throw new HttpError(409, 'offset', `expected offset ${x.size}`);
    if (x.size + buf.length > 2 * 1024 * 1024 * 1024) throw new HttpError(413, 'too_big', 'over 2 GB');
    fs.appendFileSync(x.path, buf);
    x.size += buf.length;
    return { size: x.size };
  }
  setInterval(() => {
    for (const [id, x] of xfers) if (x.expires < now()) { xfers.delete(id); if (x.dir === 'in') fs.rm(x.path, { force: true }, () => {}); }
    for (const [h, e] of codes) if (e < now()) codes.delete(h);
  }, 60000).unref();

  function pick(name) {
    const devs = list().filter((d) => d.online);
    if (name) {
      const d = list().find((x) => x.id === name || x.name.toLowerCase() === String(name).toLowerCase());
      if (!d) throw new Error(`no paired desktop client called ${name}`);
      return d;
    }
    if (!devs.length) throw new Error('No desktop client is connected. Start the desktop client (it pairs with this server by itself through local-pair.json), then try again.');
    return devs[0];
  }

  return { newCode, redeem, deviceFor, list, remove, send, poll, part, result, hello, control, stageOut, stageIn, xferGet, xferPut, pick, xfers };
}

// ---- the `pc` tool ----------------------------------------------------------------------------------------------------
const pcTool = {
  name: 'pc',
  description: 'Act on this desktop through the desktop client: screenshot (see the screen), ui (observe/click/type/key/scroll/open/focus on apps, with the client\'s own safety checks), windows, focus, open (URL, file, app), clipboard_get/clipboard_set, notify, input, exec (a shell command in the user\'s session), read/write/edit/ls/glob/grep/apply_patch (files, with checkpoints and undo), bg_start/bg_read/bg_kill/bg_list (background jobs), status, info. Put the op\'s fields in args, e.g. {"op":"exec","args":{"cmd":"dir"}} or {"op":"ui","args":{"action":"observe"}}.',
  parameters: {
    type: 'object',
    properties: {
      op: { type: 'string', enum: [...CLIENT_OPS, 'push', 'pull'] },
      args: { type: 'object', description: 'op arguments: exec {cmd, cwd, timeout, shell}; read/ls {path}; write {path, content}; edit {path, old, new}; glob {pattern, path}; grep {pattern, path, glob}; screenshot {max_width, region, display}; open {target, args}; ui {action, x, y, text, key, target, submit, direction, amount}; focus {title|hwnd}; input {...}; clipboard_set {text}; notify {title, text}; bg_start {cmd}; bg_read/bg_kill {id}; push {src (server file), dest (desktop path)}; pull {path (desktop file), dest (server path)}' },
      device: { type: 'string', description: 'which paired desktop (default: the one online)' },
    },
    required: ['op'],
  },
  refuse(a) {
    const args = a.args || {};
    if (a.op === 'exec' || a.op === 'bg_start') return refusal(String(args.cmd || ''));
    return null;
  },
  risky(a) {
    if (!RISKY_OPS.has(a.op)) return null;
    const args = a.args || {};
    return `desktop ${a.op}: ${clip(args.cmd || args.path || args.target || args.text || JSON.stringify(args), 400)}`;
  },
  async run(a, ctx) {
    const hands = ctx.hands;
    const dev = hands.pick(a.device);
    const args = { ...(a.args || {}) };
    const op = String(a.op);
    if (op === 'push') {
      const src = path.resolve(ctx.P.workspace, String(args.src || ''));
      const x = hands.stageOut(dev.id, src);
      const r = await hands.send(dev.id, 'xfer_get', { xfer: x.id, dest: args.dest, size: x.size, sha256: x.sha256, overwrite: !!args.overwrite }, { timeoutMs: 3600000 });
      return JSON.stringify(r, null, 2);
    }
    if (op === 'pull') {
      const x = hands.stageIn(dev.id);
      const r = await hands.send(dev.id, 'xfer_put', { xfer: x.id, path: args.path, max_size: 2 * 1024 * 1024 * 1024 }, { timeoutMs: 3600000 });
      if (r.ok === false) return JSON.stringify(r, null, 2);
      const dest = path.resolve(ctx.P.workspace, String(args.dest || path.basename(String(args.path || 'file'))));
      fs.mkdirSync(path.dirname(dest), { recursive: true });
      fs.renameSync(x.file, dest);
      return `copied ${args.path} from ${dev.name} to ${dest} (${r.size} bytes)`;
    }
    if (!CLIENT_OPS.includes(op)) throw new Error(`unknown op ${op}`);
    if (op === 'ui') {
      args.owner_text = args.owner_text || ctx.userText || '';
      args.user_asked = args.user_asked || ctx.userText || '';
      args.agent_name = ctx.brand.name;
    }
    const timeoutMs = op === 'exec' ? (Math.min(3600, Number(args.timeout) || 120) + 15) * 1000 : op === 'ui' ? 120000 : 90000;
    const r = await hands.send(dev.id, op, args, { timeoutMs });
    if (r && r.b64 && r.mime) {
      const { b64, mime, ...rest } = r;
      return { text: `${op} from ${dev.name}: ${JSON.stringify(rest)}`, images: [{ mime, b64 }] };
    }
    if (r && r.ok === false) return { text: `${op} failed on ${dev.name}: ${r.error || JSON.stringify(r)}${r.note ? ` (${r.note})` : ''}`, is_error: true };
    const out = typeof r.output === 'string' ? `${r.output}\n${JSON.stringify({ ...r, output: undefined })}` : JSON.stringify(r, null, 2);
    return clip(out, 60000);
  },
};

module.exports = { createHands, pcTool, CLIENT_OPS };
