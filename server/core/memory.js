'use strict';
// Long-term memory: a small graph of named things (people, projects, preferences...), facts about them, and links
// between them. Full-text search (SQLite FTS5) finds what is relevant to each new message.
const { now } = require('./util');

const STOP = new Set('the and for are but not you your with this that have has had was were will would can could should what when where which who how why from into about there their them they then than just like also some any all our out get got its it\'s i\'m please thanks thank'.split(' '));

function ftsQuery(text) {
  const words = String(text || '').toLowerCase().match(/[\p{L}\p{N}]{3,}/gu) || [];
  const uniq = [...new Set(words.filter((w) => !STOP.has(w)))].slice(0, 24);
  return uniq.length ? uniq.map((w) => `"${w.replace(/"/g, '')}"*`).join(' OR ') : '';
}

function createMemory(db) {
  function nodeId(name, type) {
    const n = String(name || '').trim().slice(0, 120);
    if (!n) throw new Error('subject is required');
    const row = db.get('SELECT id FROM nodes WHERE name = ?', n);
    if (row) {
      db.run('UPDATE nodes SET updated = ? WHERE id = ?', now(), row.id);
      if (type) db.run("UPDATE nodes SET type = ? WHERE id = ? AND type = 'thing'", type, row.id);
      return row.id;
    }
    return Number(db.run('INSERT INTO nodes (name, type, created, updated) VALUES (?, ?, ?, ?)', n, type || 'thing', now(), now()).lastInsertRowid);
  }

  return {
    save({ subject, fact, type, related_to, relation }, source = 'agent') {
      const text = String(fact || '').trim().slice(0, 2000);
      if (!text) throw new Error('fact is required');
      return db.tx(() => {
        const id = nodeId(subject, type);
        const dup = db.get('SELECT id FROM facts WHERE node_id = ? AND lower(text) = lower(?)', id, text);
        if (dup) return { fact_id: dup.id, duplicate: true };
        const fid = Number(db.run('INSERT INTO facts (node_id, text, created, source) VALUES (?, ?, ?, ?)', id, text, now(), source).lastInsertRowid);
        const name = db.get('SELECT name FROM nodes WHERE id = ?', id).name;
        db.run('INSERT INTO facts_fts (name, text, fact_id) VALUES (?, ?, ?)', name, text, fid);
        if (related_to) {
          const other = nodeId(related_to);
          db.run('INSERT OR IGNORE INTO edges (src, dst, type, created) VALUES (?, ?, ?, ?)', id, other, String(relation || 'related_to').slice(0, 60), now());
        }
        return { fact_id: fid };
      });
    },
    search(query, limit = 12) {
      const q = ftsQuery(query);
      if (!q) return [];
      try {
        return db.all(`SELECT f.id, n.name, n.type, f.text, f.created FROM facts_fts x JOIN facts f ON f.id = x.fact_id
          JOIN nodes n ON n.id = f.node_id WHERE facts_fts MATCH ? ORDER BY bm25(facts_fts) LIMIT ?`, q, limit);
      } catch { return []; }
    },
    recent(limit = 8) {
      return db.all('SELECT f.id, n.name, n.type, f.text, f.created FROM facts f JOIN nodes n ON n.id = f.node_id ORDER BY f.id DESC LIMIT ?', limit);
    },
    about(name) {
      const n = db.get('SELECT * FROM nodes WHERE name = ?', String(name || ''));
      if (!n) return null;
      const facts = db.all('SELECT id, text, created FROM facts WHERE node_id = ? ORDER BY id', n.id);
      const links = db.all(`SELECT e.type, a.name AS src, b.name AS dst FROM edges e JOIN nodes a ON a.id = e.src JOIN nodes b ON b.id = e.dst
        WHERE e.src = ? OR e.dst = ?`, n.id, n.id);
      return { ...n, facts, links };
    },
    forget(factId) {
      return db.tx(() => {
        const f = db.get('SELECT id, node_id FROM facts WHERE id = ?', Number(factId));
        if (!f) return false;
        db.run('DELETE FROM facts WHERE id = ?', f.id);
        db.run('DELETE FROM facts_fts WHERE fact_id = ?', f.id);
        if (!db.get('SELECT 1 FROM facts WHERE node_id = ?', f.node_id) && !db.get('SELECT 1 FROM edges WHERE src = ? OR dst = ?', f.node_id, f.node_id)) {
          db.run('DELETE FROM nodes WHERE id = ?', f.node_id);
        }
        return true;
      });
    },
    count() {
      return db.get('SELECT (SELECT count(*) FROM nodes) AS nodes, (SELECT count(*) FROM facts) AS facts');
    },
  };
}

const fmt = (rows) => rows.map((r) => `- [#${r.id}] ${r.name}: ${r.text}`).join('\n');

const tools = [
  {
    name: 'memory_save',
    description: 'Remember a lasting fact (the user\'s preferences, people, projects, decisions, what worked). One fact per call, written as a plain sentence. Do not store secrets or passwords.',
    parameters: {
      type: 'object',
      properties: {
        subject: { type: 'string', description: 'what the fact is about, e.g. "user", a person, a project' },
        fact: { type: 'string' },
        type: { type: 'string', description: 'person | project | preference | place | thing ...' },
        related_to: { type: 'string', description: 'optional other subject to link' },
        relation: { type: 'string', description: 'link type, e.g. works_on, knows' },
      },
      required: ['subject', 'fact'],
    },
    async run(a, ctx) {
      if (/\b(sk-[a-z0-9-]{16,}|password\s*[:=]|api[_ -]?key\s*[:=])/i.test(String(a.fact))) throw new Error('that looks like a secret; secrets are not stored in memory');
      const r = ctx.memory.save(a, `chat:${ctx.chatId}`);
      return r.duplicate ? `already remembered (#${r.fact_id})` : `remembered (#${r.fact_id})`;
    },
  },
  {
    name: 'memory_search',
    description: 'Search long-term memory. Give words or a name; with subject set, returns everything about that subject.',
    parameters: { type: 'object', properties: { query: { type: 'string' }, subject: { type: 'string' } } },
    async run(a, ctx) {
      if (a.subject) {
        const n = ctx.memory.about(a.subject);
        if (!n) return `nothing stored about "${a.subject}"`;
        return `${n.name} (${n.type})\n${n.facts.map((f) => `- [#${f.id}] ${f.text}`).join('\n')}${n.links.length ? `\nlinks:\n${n.links.map((l) => `- ${l.src} ${l.type} ${l.dst}`).join('\n')}` : ''}`;
      }
      const rows = ctx.memory.search(a.query || '', 20);
      return rows.length ? fmt(rows) : 'no matching memories';
    },
  },
  {
    name: 'memory_forget',
    description: 'Delete one remembered fact by its #id (from memory_search). Use when a fact is wrong or the user asks.',
    parameters: { type: 'object', properties: { fact_id: { type: 'integer' } }, required: ['fact_id'] },
    async run(a, ctx) {
      return ctx.memory.forget(a.fact_id) ? `forgot #${a.fact_id}` : `no fact #${a.fact_id}`;
    },
  },
];

module.exports = { createMemory, tools, fmt, ftsQuery };
