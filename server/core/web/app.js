'use strict';
// Web chat. Talks only to this server (same origin). No external scripts, fonts or images.
(() => {
  const $ = (s) => document.querySelector(s);
  const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
  let state = null, settingsData = null, chatId = localStorage.getItem('chat') || null, lastId = 0, streamEl = null, es = null;

  async function api(method, url, body) {
    const r = await fetch(url, { method, headers: body ? { 'content-type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined, credentials: 'same-origin' });
    if (r.status === 401) { showLogin(); throw new Error('login'); }
    const j = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(j.message || j.error || `HTTP ${r.status}`);
    return j;
  }

  // ---- markdown (escaped first; only a safe subset is turned back into tags) ----
  const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  function inline(s) {
    return s.replace(/`([^`]+)`/g, '<code>$1</code>')
      .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
      .replace(/(^|[^*])\*([^*\s][^*]*)\*/g, '$1<em>$2</em>')
      .replace(/\[([^\]]+)\]\(((?:https?:\/\/|\/)[^)\s]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>')
      .replace(/(^|\s)(https?:\/\/[^\s<]+)/g, '$1<a href="$2" target="_blank" rel="noopener noreferrer">$2</a>');
  }
  function md(text) {
    const parts = String(text || '').split(/```/);
    let html = '';
    parts.forEach((p, i) => {
      if (i % 2) { html += `<pre><code>${esc(p.replace(/^[\w+-]*\n/, ''))}</code></pre>`; return; }
      const lines = esc(p).split('\n');
      let list = null, para = [];
      const flushP = () => { if (para.length) { html += `<p>${inline(para.join('<br>'))}</p>`; para = []; } };
      const flushL = () => { if (list) { html += `<${list.t}>${list.items.map((x) => `<li>${inline(x)}</li>`).join('')}</${list.t}>`; list = null; } };
      for (const l of lines) {
        let m;
        if ((m = l.match(/^(#{1,4})\s+(.*)$/))) { flushP(); flushL(); html += `<h3>${inline(m[2])}</h3>`; }
        else if ((m = l.match(/^\s*[-*]\s+(.*)$/))) { flushP(); if (!list || list.t !== 'ul') { flushL(); list = { t: 'ul', items: [] }; } list.items.push(m[1]); }
        else if ((m = l.match(/^\s*\d+[.)]\s+(.*)$/))) { flushP(); if (!list || list.t !== 'ol') { flushL(); list = { t: 'ol', items: [] }; } list.items.push(m[1]); }
        else if (!l.trim()) { flushP(); flushL(); }
        else { flushL(); para.push(l); }
      }
      flushP(); flushL();
    });
    return html;
  }

  // ---- login ----
  function showLogin() {
    $('#main').classList.add('hidden');
    $('#login').classList.remove('hidden');
  }
  $('#loginForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    try { await login({ token: $('#loginToken').value.trim() }); } catch (err) { $('#loginErr').textContent = err.message; }
  });
  async function login(body) {
    const r = await fetch('/api/login', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) });
    if (!r.ok) throw new Error('That token is not right.');
    $('#login').classList.add('hidden');
    await boot();
  }

  // ---- chats ----
  async function loadChats() {
    const { chats } = await api('GET', '/api/chats');
    const ul = $('#chats');
    ul.textContent = '';
    if (!chatId || !chats.find((c) => c.id === chatId)) chatId = chats[0] ? chats[0].id : null;
    for (const c of chats) {
      const li = el('li', c.id === chatId ? 'on' : '');
      li.append(el('span', '', c.title));
      const x = el('span', 'x', '×');
      x.title = 'Delete chat';
      x.onclick = async (ev) => { ev.stopPropagation(); if (!confirm(`Delete "${c.title}"?`)) return; await api('DELETE', `/api/chats/${c.id}`); if (chatId === c.id) chatId = null; await loadChats(); await openChat(); };
      li.append(x);
      li.onclick = () => { chatId = c.id; localStorage.setItem('chat', chatId); loadChats(); openChat(); tab('chat'); };
      ul.append(li);
    }
  }
  async function newChat() {
    const { chat } = await api('POST', '/api/chats', { title: 'New chat' });
    chatId = chat.id;
    localStorage.setItem('chat', chatId);
    await loadChats();
    await openChat();
    tab('chat');
    $('#input').focus();
  }
  async function openChat() {
    $('#msgs').textContent = '';
    $('#approvals').textContent = '';
    lastId = 0;
    streamEl = null;
    if (!chatId) return;
    const { messages, running } = await api('GET', `/api/chats/${chatId}/messages`);
    messages.forEach(render);
    setRunning(running);
    (state.approvals || []).filter((a) => a.chat_id === chatId).forEach(showApproval);
    scroll();
  }
  function scroll() { const m = $('#msgs'); m.scrollTop = m.scrollHeight; }
  function render(m) {
    if (m.id <= lastId) return;
    lastId = m.id;
    const box = $('#msgs');
    if (m.role === 'user') {
      const d = el('div', 'msg user');
      if (m.source && m.source !== 'user') d.append(el('div', 'src', m.source));
      d.append(el('div', 'body', m.text));
      for (const im of m.images || []) { const i = el('img'); i.src = im.url; d.append(i); }
      box.append(d);
    } else if (m.role === 'assistant') {
      if (streamEl) { streamEl.remove(); streamEl = null; }
      if (m.text) { const d = el('div', 'msg assistant'); const b = el('div', 'body md'); b.innerHTML = md(m.text); d.append(b); box.append(d); }
      for (const tc of m.tool_calls || []) {
        const det = el('details', 'tool');
        det.id = `tc-${tc.id}`;
        det.append(el('summary', '', `${tc.name} ${short(tc.args)}`));
        box.append(det);
      }
    } else if (m.role === 'tool') {
      const det = document.getElementById(`tc-${m.tool_call_id}`) || (() => { const d = el('details', 'tool'); d.append(el('summary', '', m.name)); box.append(d); return d; })();
      if (m.is_error) det.querySelector('summary').append(' — failed');
      det.append(el('pre', '', m.text));
      for (const im of m.images || []) { const i = el('img'); i.src = im.url; det.append(i); }
    } else if (m.role === 'event') {
      const d = el('div', `msg event${m.error ? ' error' : ''}`);
      d.append(el('div', 'body', m.text));
      box.append(d);
    }
  }
  const short = (a) => { const s = JSON.stringify(a || {}); return s.length > 120 ? s.slice(0, 120) + '…' : s; };
  function setRunning(on) {
    $('#stopBtn').classList.toggle('hidden', !on);
    if (!on) $('#status').textContent = '';
  }

  $('#composer').addEventListener('submit', async (e) => {
    e.preventDefault();
    const text = $('#input').value.trim();
    if (!text) return;
    if (!state.ready) { tab('settings'); return; }
    if (!chatId) { const { chat } = await api('POST', '/api/chats', { title: 'New chat' }); chatId = chat.id; localStorage.setItem('chat', chatId); }
    $('#input').value = '';
    try { await api('POST', `/api/chats/${chatId}/send`, { text }); } catch (err) { $('#status').textContent = err.message; }
    loadChats();
  });
  $('#input').addEventListener('keydown', (e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); $('#composer').requestSubmit(); } });
  $('#stopBtn').onclick = () => chatId && api('POST', `/api/chats/${chatId}/stop`);
  $('#newChat').onclick = newChat;
  $('#logout').onclick = async () => { await api('POST', '/api/logout'); location.reload(); };

  function showApproval(a) {
    if (document.getElementById(`ap-${a.id}`)) return;
    const c = el('div', 'card');
    c.id = `ap-${a.id}`;
    c.append(el('div', '', `Allow ${a.tool}?`), el('pre', '', a.summary));
    const yes = el('button', '', 'Allow');
    const no = el('button', 'link', 'Deny');
    yes.onclick = () => api('POST', `/api/approvals/${a.id}`, { allow: true }).finally(() => c.remove());
    no.onclick = () => api('POST', `/api/approvals/${a.id}`, { allow: false }).finally(() => c.remove());
    c.append(yes, ' ', no);
    $('#approvals').append(c);
    scroll();
  }

  // ---- live events ----
  function connect() {
    if (es) es.close();
    es = new EventSource('/api/events');
    es.onmessage = (ev) => {
      let e;
      try { e = JSON.parse(ev.data); } catch { return; }
      if (e.type === 'approval') { (state.approvals = state.approvals || []).push({ ...e, chat_id: e.chat_id }); if (e.chat_id === chatId) showApproval(e); else $('#status').textContent = 'A question is waiting in another chat.'; }
      if (e.type === 'approval_done') { const c = document.getElementById(`ap-${e.id}`); if (c) c.remove(); state.approvals = (state.approvals || []).filter((x) => x.id !== e.id); }
      if (e.chat_id !== chatId) { if (e.type === 'turn_end') loadChats(); return; }
      if (e.type === 'delta') {
        if (!streamEl) { streamEl = el('div', 'msg assistant'); streamEl.append(el('div', 'body md')); $('#msgs').append(streamEl); streamEl.raw = ''; }
        streamEl.raw += e.text;
        streamEl.firstChild.innerHTML = md(streamEl.raw);
        scroll();
      } else if (e.type === 'message') { render(e.message); scroll(); }
      else if (e.type === 'tool_start') $('#status').textContent = `running ${e.name}…`;
      else if (e.type === 'tool_end') $('#status').textContent = '';
      else if (e.type === 'turn_start') setRunning(true);
      else if (e.type === 'turn_end') { setRunning(false); loadChats(); }
    };
    es.onerror = () => { /* the browser reconnects by itself */ };
  }

  // ---- tabs ----
  function tab(name) {
    document.querySelectorAll('#tabs button').forEach((b) => b.classList.toggle('on', b.dataset.tab === name));
    document.querySelectorAll('.tab').forEach((t) => t.classList.toggle('hidden', t.id !== `tab-${name}`));
    ({ memory: loadMemory, schedule: loadSchedule, pages: loadPages, devices: loadDevices, settings: loadSettings })[name]?.();
  }
  document.querySelectorAll('#tabs button').forEach((b) => (b.onclick = () => tab(b.dataset.tab)));

  async function loadMemory(q) {
    const { facts, count } = await api('GET', `/api/memory${q ? `?q=${encodeURIComponent(q)}` : ''}`);
    const box = $('#memList');
    box.textContent = '';
    box.append(el('p', 'muted', `${count.facts} facts about ${count.nodes} things${q ? '' : ' — newest first'}`));
    for (const f of facts) {
      const r = el('div', 'row');
      r.append(el('span', '', `${f.name}: ${f.text}`));
      const x = el('button', 'link', 'forget');
      x.onclick = async () => { await api('DELETE', `/api/memory/${f.id}`); r.remove(); };
      r.append(x);
      box.append(r);
    }
  }
  $('#memForm').addEventListener('submit', (e) => { e.preventDefault(); loadMemory($('#memQ').value.trim()); });

  async function loadSchedule() {
    const { wakeups, routines } = await api('GET', '/api/schedule');
    const box = $('#schedList');
    box.textContent = '';
    box.append(el('h3', '', 'Wakeups'));
    if (!wakeups.length) box.append(el('p', 'muted', 'none waiting'));
    for (const w of wakeups) {
      const r = el('div', 'row');
      r.append(el('span', '', `${new Date(w.due).toLocaleString()} — ${w.note}`));
      const x = el('button', 'link', 'cancel');
      x.onclick = async () => { await api('DELETE', `/api/wakeups/${w.id}`); loadSchedule(); };
      r.append(x);
      box.append(r);
    }
    box.append(el('h3', '', 'Routines'));
    if (!routines.length) box.append(el('p', 'muted', 'none (ask the assistant to set one up)'));
    for (const t of routines) {
      const r = el('div', 'row');
      r.append(el('span', '', `${t.name} — ${t.every_min ? `every ${t.every_min} min` : `daily at ${t.daily_at}`} — next ${new Date(t.next_due).toLocaleString()} — ${t.last_status || 'not run yet'}`));
      const tg = el('button', 'link', t.enabled ? 'pause' : 'resume');
      tg.onclick = async () => { await api('PATCH', `/api/routines/${t.id}`, { enabled: !t.enabled }); loadSchedule(); };
      const x = el('button', 'link', 'delete');
      x.onclick = async () => { await api('DELETE', `/api/routines/${t.id}`); loadSchedule(); };
      const s = el('span');
      s.append(tg, ' ', x);
      r.append(s);
      box.append(r);
    }
  }

  async function loadPages() {
    const { pages } = await api('GET', '/api/pages');
    const box = $('#pageList');
    box.textContent = '';
    const ids = Object.keys(pages);
    if (!ids.length) box.append(el('p', 'muted', 'none yet (ask the assistant to make a page)'));
    for (const id of ids) {
      const r = el('div', 'row');
      const a = el('a', '', pages[id].title);
      a.href = `/pages/${id}`;
      a.target = '_blank';
      a.rel = 'noopener';
      r.append(a, el('span', 'muted', new Date(pages[id].updated).toLocaleString()));
      box.append(r);
    }
  }

  async function loadDevices() {
    const { devices } = await api('GET', '/api/devices');
    const box = $('#devList');
    box.textContent = '';
    if (!devices.length) box.append(el('p', 'muted', 'No desktop client has connected yet.'));
    for (const d of devices) {
      const r = el('div', 'row');
      r.append(el('span', '', `${d.name} — ${d.online ? 'online' : 'offline'}${d.paused ? ', paused' : ''}${d.trusted ? ', acts without asking' : ''}`));
      if (d.id !== 'local') {
        const x = el('button', 'link', 'remove');
        x.onclick = async () => { await api('DELETE', `/api/devices/${d.id}`); loadDevices(); };
        r.append(x);
      }
      box.append(r);
    }
  }
  $('#mkCode').onclick = async () => {
    const c = await api('POST', '/api/devices/pair-code');
    const o = $('#codeOut');
    o.classList.remove('hidden');
    o.textContent = `pair "${c.link}"\n(valid until ${new Date(c.expires).toLocaleTimeString()})`;
  };

  // ---- settings ----
  async function loadSettings() {
    settingsData = await api('GET', '/api/settings');
    const s = settingsData.settings;
    const sel = $('#sEngine');
    sel.textContent = '';
    sel.append(new Option('— pick one —', ''));
    for (const [k, e] of Object.entries(settingsData.engines)) sel.append(new Option(e.label, k));
    sel.value = s.engine || '';
    $('#sModel').value = s.model || '';
    $('#sBase').value = s.local_base_url || '';
    $('#sApprovals').value = s.approvals;
    $('#sName').value = s.agent_name || '';
    $('#sSteps').value = s.max_steps;
    $('#dataDir').textContent = settingsData.data_dir;
    $('#firstRun').classList.toggle('hidden', !!state.ready);
    engineChanged();
  }
  function engineChanged() {
    const k = $('#sEngine').value;
    const e = settingsData && settingsData.engines[k];
    $('#keyRow').classList.toggle('hidden', !e);
    $('#baseRow').classList.toggle('hidden', k !== 'local');
    if (!e) return;
    $('#keyLabel').textContent = `${e.label} key${e.keyOptional ? ' (optional)' : ''}`;
    const st = settingsData.keys[e.key];
    $('#keyState').textContent = st === 'environment' ? 'set in the environment' : st === 'saved' ? 'saved' : 'not set';
  }
  $('#sEngine').onchange = engineChanged;
  $('#saveKey').onclick = async () => {
    const e = settingsData.engines[$('#sEngine').value];
    if (!e) return;
    const r = await api('PUT', '/api/keys', { name: e.key, value: $('#sKey').value.trim() });
    settingsData.keys = r.keys;
    $('#sKey').value = '';
    engineChanged();
  };
  $('#delKey').onclick = async () => {
    const e = settingsData.engines[$('#sEngine').value];
    if (!e || !confirm('Remove the saved key?')) return;
    settingsData.keys = (await api('PUT', '/api/keys', { name: e.key, value: '' })).keys;
    engineChanged();
  };
  $('#loadModels').onclick = async () => {
    const dl = $('#modelList');
    $('#setMsg').textContent = 'loading…';
    try {
      if ($('#sEngine').value === 'local') await api('PUT', '/api/settings', { local_base_url: $('#sBase').value.trim() });
      const { models } = await api('GET', `/api/models?engine=${encodeURIComponent($('#sEngine').value)}`);
      dl.textContent = '';
      models.forEach((m) => dl.append(new Option(m, m)));
      $('#setMsg').textContent = `${models.length} models — start typing in the Model box`;
    } catch (err) { $('#setMsg').textContent = err.message; }
  };
  $('#setForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      await api('PUT', '/api/settings', { engine: $('#sEngine').value, model: $('#sModel').value.trim(), local_base_url: $('#sBase').value.trim(), approvals: $('#sApprovals').value, agent_name: $('#sName').value.trim(), max_steps: Number($('#sSteps').value) });
      state = await api('GET', '/api/state');
      $('#setMsg').textContent = state.ready ? 'saved — ready' : 'saved — still missing a key or a model';
      header();
      $('#firstRun').classList.toggle('hidden', !!state.ready);
    } catch (err) { $('#setMsg').textContent = err.message; }
  });

  function header() {
    document.querySelectorAll('.brand').forEach((b) => (b.textContent = state ? state.agent_name : ''));
    document.title = state ? state.agent_name : 'Assistant';
    $('#engineLabel').textContent = state && state.ready ? `${state.engine} · ${state.model}` : 'no engine yet';
  }

  async function boot() {
    try { state = await api('GET', '/api/state'); } catch { return; }
    $('#main').classList.remove('hidden');
    header();
    await loadChats();
    await openChat();
    connect();
    if (!state.ready) tab('settings');
  }

  // entry: pairing link, login link (#token / #ticket), or a normal visit
  const pm = location.pathname.match(/^\/pair\/([\w-]+)$/);
  if (pm) {
    $('#pairInfo').classList.remove('hidden');
    $('#pairCmd').textContent = `pair "${location.origin}/pair/${pm[1]}"`;
    return;
  }
  const frag = new URLSearchParams(location.hash.slice(1));
  history.replaceState(null, '', location.pathname);
  if (frag.get('token') || frag.get('ticket')) {
    login(frag.get('token') ? { token: frag.get('token') } : { ticket: frag.get('ticket') }).catch((e) => { showLogin(); $('#loginErr').textContent = e.message; });
  } else boot();
})();
