'use strict';
// Small shared helpers. Nothing here touches the network.
const fs = require('fs');
const path = require('path');
const crypto = require('crypto');

const brand = require('./brand.json');

function rid(n = 12) {
  return crypto.randomBytes(n).toString('base64url');
}
function sha256(s) {
  return crypto.createHash('sha256').update(String(s)).digest('hex');
}
function now() {
  return Date.now();
}
function iso(ms = Date.now()) {
  return new Date(ms).toISOString();
}
function clip(s, n) {
  s = String(s == null ? '' : s);
  return s.length > n ? s.slice(0, n) + `\n[... ${s.length - n} more characters cut]` : s;
}
// chmod is advisory: on Windows it only toggles read-only, and some file systems refuse it. Never fatal.
function chmodQuiet(p, mode) {
  try { fs.chmodSync(p, mode); } catch { /* not fatal */ }
}
function mkdirp(p, mode = 0o700) {
  fs.mkdirSync(p, { recursive: true, mode });
  return p;
}
function readJson(p, fallback) {
  try { return JSON.parse(fs.readFileSync(p, 'utf8')); } catch { return fallback; }
}
// Atomic write: temp file in the same folder, then rename. private=true keeps the file user-only where the OS allows.
function writeJson(p, obj, { private: priv = false } = {}) {
  writeText(p, JSON.stringify(obj, null, 2) + '\n', { private: priv });
}
function writeText(p, text, { private: priv = false } = {}) {
  mkdirp(path.dirname(p));
  const tmp = `${p}.${process.pid}.${rid(4)}.tmp`;
  fs.writeFileSync(tmp, text, { mode: priv ? 0o600 : 0o644 });
  if (priv) chmodQuiet(tmp, 0o600);
  try {
    fs.renameSync(tmp, p);
  } catch (e) {
    // Windows: rename over a file another process holds open can fail; fall back to copy + unlink
    fs.copyFileSync(tmp, p);
    try { fs.unlinkSync(tmp); } catch { /* ignore */ }
  }
  if (priv) chmodQuiet(p, 0o600);
}

class HttpError extends Error {
  constructor(status, code, msg) {
    super(msg || code);
    this.status = status;
    this.code = code;
  }
}

function safeEqual(a, b) {
  const x = Buffer.from(String(a));
  const y = Buffer.from(String(b));
  return x.length === y.length && crypto.timingSafeEqual(x, y);
}

module.exports = { brand, rid, sha256, now, iso, clip, chmodQuiet, mkdirp, readJson, writeJson, writeText, HttpError, safeEqual };
