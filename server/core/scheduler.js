'use strict';
// Fires wakeups and routines. Checks every 15 s; a run that is already going in the same chat is not started twice.
const { now, rid } = require('./util');
const { nextDaily } = require('./tools/schedule');

function createScheduler({ db, agent, log }) {
  let timer = null;
  function tick() {
    const t = now();
    for (const w of db.all("SELECT * FROM wakeups WHERE state = 'waiting' AND due <= ? ORDER BY due LIMIT 20", t)) {
      db.run("UPDATE wakeups SET state = 'fired' WHERE id = ?", w.id);
      const chatId = agent.ensureChat(db.get('SELECT id FROM chats WHERE id = ?', w.chat_id) ? w.chat_id : null, 'Wakeups');
      try { agent.send(chatId, `[Wakeup you scheduled earlier, ${w.id}] ${w.note}`, { source: 'wakeup' }); } catch (e) { log(`wakeup ${w.id}: ${e.message}`); }
    }
    for (const r of db.all('SELECT * FROM routines WHERE enabled = 1 AND next_due <= ? LIMIT 20', t)) {
      let next;
      try { next = r.every_min ? t + r.every_min * 60000 : nextDaily(r.daily_at, t); } catch { next = t + 86400000; }
      db.run('UPDATE routines SET next_due = ?, last_run = ? WHERE id = ?', next, t, r.id);
      if (agent.isRunning(r.chat_id)) { db.run("UPDATE routines SET last_status = 'skipped: previous run still going' WHERE id = ?", r.id); continue; }
      const chatId = agent.ensureChat(db.get('SELECT id FROM chats WHERE id = ?', r.chat_id) ? r.chat_id : null, `Routine: ${r.name}`, 'routine');
      if (chatId !== r.chat_id) db.run('UPDATE routines SET chat_id = ? WHERE id = ?', chatId, r.id);
      try {
        agent.send(chatId, `[Routine "${r.name}" (${r.id}) is due] ${r.prompt}`, { source: 'routine' });
        db.run("UPDATE routines SET last_status = 'started' WHERE id = ?", r.id);
      } catch (e) { db.run('UPDATE routines SET last_status = ? WHERE id = ?', `error: ${e.message}`, r.id); }
    }
  }
  return {
    start() { timer = setInterval(() => { try { tick(); } catch (e) { log(`scheduler: ${e.message}`); } }, 15000); timer.unref(); },
    stop() { clearInterval(timer); },
    tick,
  };
}

module.exports = { createScheduler, _rid: rid };
