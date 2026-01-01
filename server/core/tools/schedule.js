'use strict';
// Wakeups (one-off "check back later") and routines (repeating prompts). The scheduler in core/scheduler.js fires them.
const { rid, now, iso } = require('../util');

function nextDaily(hhmm, from = Date.now()) {
  const m = String(hhmm || '').match(/^(\d{1,2}):(\d{2})$/);
  if (!m) throw new Error('daily_at must be HH:MM (24 h, this computer\'s local time)');
  const d = new Date(from);
  d.setHours(Number(m[1]), Number(m[2]), 0, 0);
  if (d.getTime() <= from) d.setDate(d.getDate() + 1);
  return d.getTime();
}

const tools = [
  {
    name: 'schedule_wakeup',
    description: 'Come back to this chat later: after `minutes`, or at an ISO time `at`, you get a turn with the note. Use it for anything you promise to check later.',
    parameters: { type: 'object', properties: { minutes: { type: 'number' }, at: { type: 'string' }, note: { type: 'string' } }, required: ['note'] },
    async run(a, ctx) {
      let due;
      if (a.at) { due = Date.parse(a.at); if (!Number.isFinite(due)) throw new Error('at is not a valid time'); }
      else due = now() + Math.max(0.1, Number(a.minutes) || 10) * 60000;
      const id = 'w_' + rid(6);
      ctx.db.run('INSERT INTO wakeups (id, chat_id, due, note, created) VALUES (?, ?, ?, ?, ?)', id, ctx.chatId, due, String(a.note).slice(0, 2000), now());
      ctx.events && ctx.events.emit('schedule', {});
      return `wakeup ${id} set for ${new Date(due).toLocaleString()} (${iso(due)})`;
    },
  },
  {
    name: 'list_wakeups',
    description: 'List waiting wakeups.',
    parameters: { type: 'object', properties: {} },
    async run(a, ctx) {
      const rows = ctx.db.all("SELECT * FROM wakeups WHERE state = 'waiting' ORDER BY due");
      return rows.length ? rows.map((r) => `- ${r.id} at ${new Date(r.due).toLocaleString()} (chat ${r.chat_id}): ${r.note}`).join('\n') : 'no wakeups waiting';
    },
  },
  {
    name: 'cancel_wakeup',
    description: 'Cancel a waiting wakeup by id.',
    parameters: { type: 'object', properties: { id: { type: 'string' } }, required: ['id'] },
    async run(a, ctx) {
      const r = ctx.db.run("UPDATE wakeups SET state = 'cancelled' WHERE id = ? AND state = 'waiting'", String(a.id));
      return r.changes ? `cancelled ${a.id}` : `no waiting wakeup ${a.id}`;
    },
  },
  {
    name: 'routine_create',
    description: 'Create a repeating routine: a prompt you run every N minutes or daily at HH:MM (local time). Each routine has its own chat.',
    parameters: { type: 'object', properties: { name: { type: 'string' }, prompt: { type: 'string' }, every_minutes: { type: 'integer' }, daily_at: { type: 'string' } }, required: ['name', 'prompt'] },
    async run(a, ctx) {
      if (!a.every_minutes && !a.daily_at) throw new Error('give every_minutes or daily_at');
      const every = a.every_minutes ? Math.max(5, Number(a.every_minutes)) : null;
      const next = every ? now() + every * 60000 : nextDaily(a.daily_at);
      const id = 'r_' + rid(6);
      const chatId = 'c_' + rid(9);
      ctx.db.run("INSERT INTO chats (id, title, kind, created, updated) VALUES (?, ?, 'routine', ?, ?)", chatId, `Routine: ${String(a.name).slice(0, 80)}`, now(), now());
      ctx.db.run('INSERT INTO routines (id, name, prompt, every_min, daily_at, next_due, chat_id, created) VALUES (?, ?, ?, ?, ?, ?, ?, ?)',
        id, String(a.name).slice(0, 120), String(a.prompt).slice(0, 8000), every, every ? null : String(a.daily_at), next, chatId, now());
      ctx.events && ctx.events.emit('schedule', {});
      return `routine ${id} created; first run ${new Date(next).toLocaleString()}`;
    },
  },
  {
    name: 'routine_list',
    description: 'List routines.',
    parameters: { type: 'object', properties: {} },
    async run(a, ctx) {
      const rows = ctx.db.all('SELECT * FROM routines ORDER BY created');
      return rows.length ? rows.map((r) => `- ${r.id} "${r.name}" ${r.every_min ? `every ${r.every_min} min` : `daily at ${r.daily_at}`}, next ${new Date(r.next_due).toLocaleString()}${r.enabled ? '' : ' (off)'}; last: ${r.last_status || 'never run'}`).join('\n') : 'no routines';
    },
  },
  {
    name: 'routine_delete',
    description: 'Delete a routine by id.',
    parameters: { type: 'object', properties: { id: { type: 'string' } }, required: ['id'] },
    async run(a, ctx) {
      const r = ctx.db.run('DELETE FROM routines WHERE id = ?', String(a.id));
      return r.changes ? `deleted ${a.id}` : `no routine ${a.id}`;
    },
  },
];

module.exports = { tools, nextDaily };
