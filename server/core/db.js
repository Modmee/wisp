'use strict';
// One SQLite file (node:sqlite, built into Node 22: no native add-on, no compiler at install time).
const { DatabaseSync } = require('node:sqlite');

const SCHEMA = `
CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE IF NOT EXISTS chats (
  id TEXT PRIMARY KEY, title TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'chat',
  created INTEGER NOT NULL, updated INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id TEXT NOT NULL, role TEXT NOT NULL,
  body TEXT NOT NULL, created INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS messages_chat ON messages(chat_id, id);
CREATE TABLE IF NOT EXISTS nodes (
  id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE COLLATE NOCASE, type TEXT NOT NULL DEFAULT 'thing',
  created INTEGER NOT NULL, updated INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS facts (
  id INTEGER PRIMARY KEY AUTOINCREMENT, node_id INTEGER NOT NULL, text TEXT NOT NULL,
  created INTEGER NOT NULL, source TEXT);
CREATE INDEX IF NOT EXISTS facts_node ON facts(node_id);
CREATE TABLE IF NOT EXISTS edges (
  src INTEGER NOT NULL, dst INTEGER NOT NULL, type TEXT NOT NULL, created INTEGER NOT NULL,
  PRIMARY KEY (src, dst, type));
CREATE VIRTUAL TABLE IF NOT EXISTS facts_fts USING fts5(name, text, fact_id UNINDEXED, tokenize = 'unicode61 remove_diacritics 2');
CREATE TABLE IF NOT EXISTS wakeups (
  id TEXT PRIMARY KEY, chat_id TEXT NOT NULL, due INTEGER NOT NULL, note TEXT NOT NULL,
  created INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'waiting');
CREATE TABLE IF NOT EXISTS routines (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, prompt TEXT NOT NULL, every_min INTEGER, daily_at TEXT,
  next_due INTEGER NOT NULL, chat_id TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
  last_run INTEGER, last_status TEXT, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (hash TEXT PRIMARY KEY, created INTEGER NOT NULL, last_seen INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS devices (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE, kind TEXT, created INTEGER NOT NULL,
  last_seen INTEGER, caps TEXT, paused INTEGER NOT NULL DEFAULT 0, trusted INTEGER NOT NULL DEFAULT 0);
`;

function open(file) {
  const db = new DatabaseSync(file);
  db.exec('PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL; PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;');
  db.exec(SCHEMA);
  const cache = new Map();
  const st = (sql) => {
    let s = cache.get(sql);
    if (!s) { s = db.prepare(sql); cache.set(sql, s); }
    return s;
  };
  return {
    raw: db,
    run: (sql, ...a) => st(sql).run(...a),
    get: (sql, ...a) => st(sql).get(...a),
    all: (sql, ...a) => st(sql).all(...a),
    tx(fn) {
      db.exec('BEGIN');
      try { const r = fn(); db.exec('COMMIT'); return r; } catch (e) { db.exec('ROLLBACK'); throw e; }
    },
    close: () => db.close(),
  };
}

module.exports = { open };
