'use strict';
// HTTP on 127.0.0.1 only: the web chat, its API, and the desktop client's API. Every request must name this computer's
// loopback address in its Host header (stops DNS-rebinding pages), and every API call needs either the login cookie or a
// bearer token (the local token from local-pair.json, or a paired client's own token).
const fs = require('fs');
const path = require('path');
const http = require('http');
const { rid, sha256, now, iso, HttpError, safeEqual } = require('./util');
const { ENGINES, listModels } = require('./providers');
const { KEY_NAMES } = require('./settings');
const pages = require('./tools/pages');

const WEB_DIR = path.join(__dirname, 'web');
const STATIC = {
  '/': ['index.html', 'text/html; charset=utf-8'],
  '/index.html': ['index.html', 'text/html; charset=utf-8'],
  '/app.js': ['app.js', 'text/javascript; charset=utf-8'],
  '/style.css': ['style.css', 'text/css; charset=utf-8'],
  '/icon.svg': ['icon.svg', 'image/svg+xml'],
};
const SESSION_DAYS = 30;
const COOKIE = 'wisp_s';

function createServer(app) {
  const { db, P, settings, agent, hands, memory, brand, log, localToken } = app;
  const tickets = new Map(); // ticket -> expiry
  const routes = [];
  const route = (method, pattern, auth, fn) => {
    const keys = [];
    const re = new RegExp('^' + pattern.replace(/:(\w+)/g, (_, k) => { keys.push(k); return '([^/]+)'; }) + '$');
    routes.push({ method, re, keys, auth, fn });
  };

  // ---- helpers ----
  const readBody = (req, max) => new Promise((resolve, reject) => {
    const chunks = [];
    let n = 0;
    req.on('data', (c) => {
      n += c.length;
      if (n > max) { reject(new HttpError(413, 'too_big', 'request body too big')); req.destroy(); return; }
      chunks.push(c);
    });
    req.on('end', () => resolve(Buffer.concat(chunks)));
    req.on('error', reject);
  });
  const readJson = async (req, max = 4 * 1024 * 1024) => {
    const b = await readBody(req, max);
    if (!b.length) return {};
    try { return JSON.parse(b.toString('utf8')); } catch { throw new HttpError(400, 'bad_json', 'body is not JSON'); }
  };
  const send = (res, status, obj, headers = {}) => {
    const body = JSON.stringify(obj);
    res.writeHead(status, { 'content-type': 'application/json; charset=utf-8', 'cache-control': 'no-store', ...headers });
    res.end(body);
  };
  const cookies = (req) => Object.fromEntries(String(req.headers.cookie || '').split(';').map((c) => c.trim().split('=')).filter((x) => x[0]).map(([k, ...v]) => [k, decodeURIComponent(v.join('='))]));

  function newSession(res) {
    const s = rid(32);
    db.run('INSERT INTO sessions (hash, created, last_seen) VALUES (?, ?, ?)', sha256(s), now(), now());
    res.setHeader('set-cookie', `${COOKIE}=${s}; HttpOnly; SameSite=Strict; Path=/; Max-Age=${SESSION_DAYS * 86400}`);
  }
  function sessionOk(req) {
    const s = cookies(req)[COOKIE];
    if (!s) return false;
    const row = db.get('SELECT * FROM sessions WHERE hash = ?', sha256(s));
    if (!row || now() - row.last_seen > SESSION_DAYS * 86400000) return false;
    if (now() - row.last_seen > 60000) db.run('UPDATE sessions SET last_seen = ? WHERE hash = ?', now(), row.hash);
    return true;
  }
  const bearer = (req) => { const m = String(req.headers.authorization || '').match(/^Bearer\s+(.+)$/i); return m ? m[1].trim() : ''; };

  // ---- public ----
  route('GET', '/api/health', 'none', () => ({ ok: true, name: brand.name, version: brand.version }));
  route('POST', '/api/login', 'none', async ({ req, res }) => {
    const b = await readJson(req, 4096);
    let ok = false;
    if (b.token && safeEqual(String(b.token).trim(), localToken)) ok = true;
    if (b.ticket) {
      const exp = tickets.get(String(b.ticket));
      tickets.delete(String(b.ticket));
      ok = !!exp && exp > now();
    }
    if (!ok) throw new HttpError(403, 'bad_login', 'that token is not right');
    newSession(res);
    return { ok: true };
  });
  route('POST', '/api/shutdown', 'none', ({ req }) => {
    const m = String(req.headers.authorization || '').match(/^Bearer\s+(.+)$/i);
    if (!m || !safeEqual(m[1].trim(), localToken)) throw new HttpError(403, 'forbidden', 'needs the local token');
    setTimeout(() => app.onShutdown && app.onShutdown(), 100);
    return { ok: true, stopping: true };
  });
  route('POST', '/api/pair', 'none', async ({ req }) => hands.redeem(await readJson(req, 16384)));

  // ---- web (cookie or local token) ----
  route('POST', '/api/logout', 'web', ({ req, res }) => {
    const s = cookies(req)[COOKIE];
    if (s) db.run('DELETE FROM sessions WHERE hash = ?', sha256(s));
    res.setHeader('set-cookie', `${COOKIE}=; HttpOnly; SameSite=Strict; Path=/; Max-Age=0`);
    return { ok: true };
  });
  route('GET', '/api/state', 'web', () => {
    const s = settings.read();
    return {
      name: brand.name, version: brand.version, agent_name: s.agent_name || brand.name, platform: process.platform,
      engine: s.engine, model: s.model, ready: !!(s.engine && s.model && (ENGINES[s.engine] && (ENGINES[s.engine].keyOptional || settings.key(ENGINES[s.engine].key)))),
      running: agent.runningChats(), approvals: agent.pendingApprovals(), devices: hands.list(), memory: memory.count(),
    };
  });
  route('GET', '/api/settings', 'web', () => ({
    settings: settings.read(), keys: settings.keyStatus(),
    engines: Object.fromEntries(Object.entries(ENGINES).map(([k, e]) => [k, { label: e.label, key: e.key, keyOptional: !!e.keyOptional }])),
    data_dir: P.data,
  }));
  route('PUT', '/api/settings', 'web', async ({ req }) => {
    const b = await readJson(req, 65536);
    if (b.engine && !ENGINES[b.engine]) throw new HttpError(400, 'engine', 'unknown engine');
    if (b.local_base_url && !/^https?:\/\//i.test(b.local_base_url)) throw new HttpError(400, 'url', 'the local server address must start with http:// or https://');
    return { settings: settings.update(b) };
  });
  route('PUT', '/api/keys', 'web', async ({ req }) => {
    const b = await readJson(req, 65536);
    if (!KEY_NAMES.includes(b.name)) throw new HttpError(400, 'name', 'unknown key name');
    settings.setKey(b.name, b.value || '');
    return { keys: settings.keyStatus() };
  });
  route('GET', '/api/models', 'web', async ({ url }) => {
    try { return { models: await listModels(settings, url.searchParams.get('engine') || settings.read().engine) }; }
    catch (e) { throw new HttpError(502, 'models', e.message); }
  });
  route('GET', '/api/chats', 'web', () => ({ chats: db.all('SELECT * FROM chats ORDER BY updated DESC LIMIT 500') }));
  route('POST', '/api/chats', 'web', async ({ req }) => {
    const b = await readJson(req, 4096);
    const id = agent.ensureChat(null, String(b.title || 'New chat').slice(0, 100));
    return { chat: db.get('SELECT * FROM chats WHERE id = ?', id) };
  });
  route('PATCH', '/api/chats/:id', 'web', async ({ req, params }) => {
    const b = await readJson(req, 4096);
    if (b.title) db.run('UPDATE chats SET title = ? WHERE id = ?', String(b.title).slice(0, 100), params.id);
    return { chat: db.get('SELECT * FROM chats WHERE id = ?', params.id) };
  });
  route('DELETE', '/api/chats/:id', 'web', ({ params }) => {
    agent.stop(params.id);
    db.run('DELETE FROM messages WHERE chat_id = ?', params.id);
    db.run('DELETE FROM chats WHERE id = ?', params.id);
    db.run('DELETE FROM routines WHERE chat_id = ?', params.id);
    db.run("UPDATE wakeups SET state = 'cancelled' WHERE chat_id = ? AND state = 'waiting'", params.id);
    return { ok: true };
  });
  route('GET', '/api/chats/:id/messages', 'web', ({ params, url }) => {
    const after = Number(url.searchParams.get('after') || 0);
    const list = agent.rows(params.id, 1000).filter((m) => m.id > after).map(agent.publicMessage);
    return { messages: list, running: agent.isRunning(params.id) };
  });
  route('POST', '/api/chats/:id/send', 'web', async ({ req, params }) => {
    const b = await readJson(req, 12 * 1024 * 1024);
    const images = Array.isArray(b.images) ? b.images.slice(0, 4).filter((im) => /^image\/(png|jpeg|gif|webp)$/.test(im.mime) && typeof im.b64 === 'string') : undefined;
    try { return agent.send(params.id, b.text, { images }); } catch (e) { throw new HttpError(400, 'send', e.message); }
  });
  route('POST', '/api/chats/:id/stop', 'web', ({ params }) => ({ stopped: agent.stop(params.id) }));
  route('GET', '/api/approvals', 'web', () => ({ approvals: agent.pendingApprovals() }));
  route('POST', '/api/approvals/:id', 'web', async ({ req, params }) => {
    const b = await readJson(req, 4096);
    if (!agent.answerApproval(params.id, !!b.allow)) throw new HttpError(404, 'gone', 'that question is no longer open');
    return { ok: true };
  });
  route('GET', '/api/memory', 'web', ({ url }) => {
    const q = url.searchParams.get('q') || '';
    return { facts: q ? memory.search(q, 100) : memory.recent(100), count: memory.count() };
  });
  route('DELETE', '/api/memory/:id', 'web', ({ params }) => ({ ok: memory.forget(params.id) }));
  route('GET', '/api/schedule', 'web', () => ({
    wakeups: db.all("SELECT * FROM wakeups WHERE state = 'waiting' ORDER BY due"),
    routines: db.all('SELECT * FROM routines ORDER BY created'),
  }));
  route('DELETE', '/api/wakeups/:id', 'web', ({ params }) => ({ ok: db.run("UPDATE wakeups SET state = 'cancelled' WHERE id = ?", params.id).changes > 0 }));
  route('PATCH', '/api/routines/:id', 'web', async ({ req, params }) => {
    const b = await readJson(req, 4096);
    db.run('UPDATE routines SET enabled = ? WHERE id = ?', b.enabled ? 1 : 0, params.id);
    return { ok: true };
  });
  route('DELETE', '/api/routines/:id', 'web', ({ params }) => ({ ok: db.run('DELETE FROM routines WHERE id = ?', params.id).changes > 0 }));
  route('GET', '/api/pages', 'web', () => ({ pages: pages.index(P) }));
  route('GET', '/api/devices', 'web', () => ({ devices: hands.list() }));
  route('POST', '/api/devices/pair-code', 'web', () => {
    const c = hands.newCode();
    return { ...c, link: `${app.baseUrl()}/pair/${c.code}` };
  });
  route('DELETE', '/api/devices/:id', 'web', ({ params }) => ({ ok: hands.remove(params.id) }));

  // ---- desktop client (bearer device token); /api/pc/* is the same API under its older name ----
  for (const base of ['/api/hands', '/api/pc']) {
    route('POST', `${base}/hello`, 'device', async ({ req, dev }) => hands.hello(dev, await readJson(req, 1024 * 1024)));
    route('GET', `${base}/ops`, 'device', ({ url, dev }) => hands.poll(dev, Math.max(0, Number(url.searchParams.get('wait') || 0))));
    route('POST', `${base}/result/part`, 'device', async ({ req, url, dev }) => {
      hands.part(dev, url.searchParams.get('id'), url.searchParams.get('offset'), await readBody(req, 1024 * 1024 + 1024));
      return { ok: true };
    });
    route('POST', `${base}/result`, 'device', async ({ req, url, dev }) => {
      hands.result(dev, url.searchParams.get('id'), await readJson(req, 2 * 1024 * 1024));
      return { ok: true };
    });
    route('GET', `${base}/control`, 'device', ({ dev }) => hands.control(dev, null));
    route('PUT', `${base}/control`, 'device', async ({ req, dev }) => hands.control(dev, await readJson(req, 4096)));
    route('POST', `${base}/ticket`, 'device', () => {
      const t = rid(24);
      tickets.set(t, now() + 120000);
      return { ticket: t, path: '/' };
    });
    route('GET', `${base}/xfer/:id`, 'device', ({ req, res, params, dev }) => {
      const x = hands.xferGet(dev, params.id, req.headers.range);
      if (x.from >= x.size && x.size > 0) { res.writeHead(416); res.end(); return undefined; }
      res.writeHead(x.from ? 206 : 200, { 'content-type': 'application/octet-stream', 'content-length': x.size - x.from });
      fs.createReadStream(x.file, { start: x.from }).pipe(res);
      return undefined;
    });
    route('PUT', `${base}/xfer/:id`, 'device', async ({ req, url, params, dev }) => hands.xferPut(dev, params.id, url.searchParams.get('offset'), await readBody(req, 1024 * 1024 + 1024)));
  }

  // ---- dispatcher ----
  const allowedHosts = () => new Set([`127.0.0.1:${app.port}`, `localhost:${app.port}`, `[::1]:${app.port}`]);
  const SEC = { 'x-content-type-options': 'nosniff', 'referrer-policy': 'no-referrer', 'x-frame-options': 'DENY' };
  const CSP = "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'";

  async function handle(req, res) {
    for (const [k, v] of Object.entries(SEC)) res.setHeader(k, v);
    const host = String(req.headers.host || '');
    if (!allowedHosts().has(host)) { res.writeHead(421, { 'content-type': 'text/plain' }); res.end('wrong host'); return; }
    const url = new URL(req.url, `http://${host}`);
    const p = url.pathname;

    if (req.method === 'GET' && (STATIC[p] || p.startsWith('/pair/'))) {
      const [file, type] = STATIC[p] || STATIC['/'];
      res.writeHead(200, { 'content-type': type, 'cache-control': 'no-cache', 'content-security-policy': CSP });
      res.end(fs.readFileSync(path.join(WEB_DIR, file)));
      return;
    }

    // auth
    const tok = bearer(req);
    const isLocalToken = !!tok && safeEqual(tok, localToken);
    const dev = tok ? hands.deviceFor(tok) : null;
    const webOk = isLocalToken || sessionOk(req);

    if (req.method === 'GET' && p.startsWith('/pages/')) {
      if (!webOk) { res.writeHead(302, { location: '/' }); res.end(); return; }
      const id = p.slice(7);
      const f = path.join(P.pages, `${id}.html`);
      if (!/^p_[\w-]+$/.test(id) || !fs.existsSync(f)) { res.writeHead(404); res.end('no such page'); return; }
      res.writeHead(200, { 'content-type': 'text/html; charset=utf-8', 'content-security-policy': 'sandbox allow-scripts allow-popups allow-forms allow-modals' });
      res.end(fs.readFileSync(f));
      return;
    }
    if (req.method === 'GET' && p.startsWith('/media/')) {
      const f = p.slice(7);
      if (!webOk || !/^[\w-]+\.(png|jpg|gif|webp)$/.test(f) || !fs.existsSync(path.join(P.media, f))) { res.writeHead(404); res.end(); return; }
      res.writeHead(200, { 'content-type': `image/${f.endsWith('jpg') ? 'jpeg' : f.split('.').pop()}`, 'cache-control': 'private, max-age=86400' });
      res.end(fs.readFileSync(path.join(P.media, f)));
      return;
    }
    if (req.method === 'GET' && p === '/api/events') {
      if (!webOk) { send(res, 401, { error: 'login' }); return; }
      sse(req, res);
      return;
    }

    for (const r of routes) {
      if (r.method !== req.method) continue;
      const m = p.match(r.re);
      if (!m) continue;
      const params = Object.fromEntries(r.keys.map((k, i) => [k, decodeURIComponent(m[i + 1])]));
      if (r.auth === 'web') {
        if (!webOk) { send(res, 401, { error: 'login' }); return; }
        // cookie-authenticated changes must come from this page itself
        if (!isLocalToken && req.method !== 'GET') {
          const origin = req.headers.origin;
          if (origin && !allowedHosts().has(origin.replace(/^https?:\/\//, ''))) { send(res, 403, { error: 'origin' }); return; }
          if (!/application\/json/.test(String(req.headers['content-type'] || '')) && req.method !== 'DELETE') { send(res, 415, { error: 'json only' }); return; }
        }
      }
      let device = null;
      if (r.auth === 'device') {
        device = dev;
        if (!device) { send(res, 401, { error: 'unauthorized' }); return; }
      }
      const out = await r.fn({ req, res, url, params, dev: device });
      if (out !== undefined && !res.headersSent) send(res, 200, out);
      return;
    }
    send(res, 404, { error: 'not_found' });
  }

  function sse(req, res) {
    res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-store', connection: 'keep-alive' });
    res.write(`retry: 2000\n\n`);
    const on = (ev) => res.write(`data: ${JSON.stringify(ev)}\n\n`);
    agent.events.on('event', on);
    const ping = setInterval(() => res.write(': ping\n\n'), 20000);
    req.on('close', () => { clearInterval(ping); agent.events.off('event', on); });
  }

  const server = http.createServer((req, res) => {
    handle(req, res).catch((e) => {
      const status = e.status || 500;
      if (status >= 500) log(`http ${req.method} ${req.url.split('?')[0]}: ${e.stack || e}`);
      if (!res.headersSent) send(res, status, { error: e.code || 'error', message: e.message });
      else try { res.end(); } catch { /* closed */ }
    });
  });
  server.requestTimeout = 0;      // long polls
  server.headersTimeout = 30000;
  server.keepAliveTimeout = 65000;
  return server;
}

module.exports = { createServer };
