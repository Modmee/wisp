'use strict';
// Model providers. Two wire formats cover every engine:
//   - Anthropic Messages API (anthropic)
//   - OpenAI Chat Completions (openai, openrouter, gemini through its OpenAI-compatible endpoint, any local server such as
//     LM Studio, Ollama, llama.cpp or vLLM)
// The only outbound connections this server makes on its own go to the engine the user picked in Settings.
//
// Internal message format (what the agent stores):
//   { role: 'user', text, images?: [{ mime, b64 }] }
//   { role: 'assistant', text, tool_calls?: [{ id, name, args }] }
//   { role: 'tool', tool_call_id, name, text, images?: [{ mime, b64 }] }

const ENGINES = {
  anthropic: { label: 'Anthropic', format: 'anthropic', base: 'https://api.anthropic.com/v1', key: 'ANTHROPIC_API_KEY' },
  openai: { label: 'OpenAI', format: 'openai', base: 'https://api.openai.com/v1', key: 'OPENAI_API_KEY' },
  openrouter: { label: 'OpenRouter', format: 'openai', base: 'https://openrouter.ai/api/v1', key: 'OPENROUTER_API_KEY' },
  gemini: { label: 'Google Gemini', format: 'openai', base: 'https://generativelanguage.googleapis.com/v1beta/openai', key: 'GEMINI_API_KEY' },
  local: { label: 'Local server (LM Studio, Ollama, ...)', format: 'openai', base: null, key: 'LOCAL_API_KEY', keyOptional: true },
};

function engineConfig(settings) {
  const s = settings.read();
  const e = ENGINES[s.engine];
  if (!e) throw new Error('No engine is set up yet. Open Settings and pick one.');
  const base = (e.base || String(s.local_base_url || '').trim()).replace(/\/+$/, '');
  if (!base) throw new Error('Set the address of your local model server in Settings.');
  const key = settings.key(e.key);
  if (!key && !e.keyOptional) throw new Error(`No ${e.label} key yet. Paste one in Settings.`);
  if (!s.model) throw new Error('Pick a model in Settings.');
  return { id: s.engine, ...e, base, key, model: s.model };
}

// ---- SSE reader -------------------------------------------------------------------------------------------------------
async function* sseEvents(body, signal) {
  const dec = new TextDecoder();
  let buf = '';
  const reader = body.getReader();
  try {
    for (;;) {
      if (signal && signal.aborted) throw abortError();
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      let i;
      while ((i = buf.search(/\r?\n\r?\n/)) >= 0) {
        const chunk = buf.slice(0, i);
        buf = buf.slice(i).replace(/^\r?\n\r?\n/, '');
        let event = 'message';
        const data = [];
        for (const line of chunk.split(/\r?\n/)) {
          if (line.startsWith('event:')) event = line.slice(6).trim();
          else if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
        }
        if (data.length) yield { event, data: data.join('\n') };
      }
    }
  } finally {
    try { reader.releaseLock(); } catch { /* ignore */ }
  }
}

function abortError() {
  const e = new Error('stopped');
  e.name = 'AbortError';
  return e;
}

async function httpError(res, label) {
  let t = '';
  try { t = await res.text(); } catch { /* ignore */ }
  let msg = t;
  try {
    const j = JSON.parse(t);
    msg = (j.error && (j.error.message || j.error)) || j.message || t;
    if (typeof msg !== 'string') msg = JSON.stringify(msg);
  } catch { /* not json */ }
  const e = new Error(`${label} answered ${res.status}: ${String(msg).slice(0, 600)}`);
  e.status = res.status;
  return e;
}

// ---- Anthropic --------------------------------------------------------------------------------------------------------
function toAnthropic(messages) {
  const out = [];
  const push = (role, blocks) => {
    const last = out[out.length - 1];
    if (last && last.role === role) last.content.push(...blocks);
    else out.push({ role, content: blocks });
  };
  for (const m of messages) {
    if (m.role === 'user') {
      const blocks = [];
      for (const im of m.images || []) blocks.push({ type: 'image', source: { type: 'base64', media_type: im.mime, data: im.b64 } });
      blocks.push({ type: 'text', text: m.text || '(empty)' });
      push('user', blocks);
    } else if (m.role === 'assistant') {
      const blocks = [];
      if (m.text) blocks.push({ type: 'text', text: m.text });
      for (const tc of m.tool_calls || []) blocks.push({ type: 'tool_use', id: tc.id, name: tc.name, input: tc.args || {} });
      if (!blocks.length) blocks.push({ type: 'text', text: '(no text)' });
      push('assistant', blocks);
    } else if (m.role === 'tool') {
      const content = [];
      for (const im of m.images || []) content.push({ type: 'image', source: { type: 'base64', media_type: im.mime, data: im.b64 } });
      content.push({ type: 'text', text: m.text || '(no output)' });
      push('user', [{ type: 'tool_result', tool_use_id: m.tool_call_id, content, is_error: !!m.is_error }]);
    }
  }
  // tool results must come first inside a user turn
  for (const o of out) {
    if (o.role === 'user') o.content.sort((a, b) => (a.type === 'tool_result' ? 0 : 1) - (b.type === 'tool_result' ? 0 : 1));
  }
  return out;
}

async function anthropicTurn(cfg, { system, messages, tools, signal, onText }) {
  const body = {
    model: cfg.model,
    max_tokens: 8192,
    system,
    messages: toAnthropic(messages),
    stream: true,
  };
  if (tools && tools.length) body.tools = tools.map((t) => ({ name: t.name, description: t.description, input_schema: t.parameters }));
  const res = await fetch(`${cfg.base}/messages`, {
    method: 'POST',
    headers: { 'content-type': 'application/json', 'x-api-key': cfg.key, 'anthropic-version': '2023-06-01' },
    body: JSON.stringify(body),
    signal,
  });
  if (!res.ok) throw await httpError(res, cfg.label);
  let text = '';
  const calls = [];
  const blocks = {};
  let stop = '';
  const usage = { input: 0, output: 0 };
  for await (const ev of sseEvents(res.body, signal)) {
    let j;
    try { j = JSON.parse(ev.data); } catch { continue; }
    if (j.type === 'message_start' && j.message && j.message.usage) usage.input = j.message.usage.input_tokens || 0;
    else if (j.type === 'content_block_start') {
      blocks[j.index] = { ...j.content_block, json: '' };
    } else if (j.type === 'content_block_delta') {
      const b = blocks[j.index];
      if (j.delta.type === 'text_delta') {
        text += j.delta.text;
        onText && onText(j.delta.text);
      } else if (j.delta.type === 'input_json_delta' && b) b.json += j.delta.partial_json;
    } else if (j.type === 'content_block_stop') {
      const b = blocks[j.index];
      if (b && b.type === 'tool_use') {
        let args = {};
        try { args = b.json ? JSON.parse(b.json) : {}; } catch { args = { _unparsed: b.json }; }
        calls.push({ id: b.id, name: b.name, args });
      }
    } else if (j.type === 'message_delta') {
      if (j.delta && j.delta.stop_reason) stop = j.delta.stop_reason;
      if (j.usage) usage.output = j.usage.output_tokens || usage.output;
    } else if (j.type === 'error') {
      throw new Error(`${cfg.label}: ${(j.error && j.error.message) || 'stream error'}`);
    }
  }
  return { text, tool_calls: calls, stop, usage };
}

// ---- OpenAI-compatible ------------------------------------------------------------------------------------------------
function toOpenAI(system, messages) {
  const out = [{ role: 'system', content: system }];
  let pendingImages = [];
  const flushImages = () => {
    if (!pendingImages.length) return;
    out.push({
      role: 'user',
      content: [{ type: 'text', text: '(images returned by the tool calls above)' },
        ...pendingImages.map((im) => ({ type: 'image_url', image_url: { url: `data:${im.mime};base64,${im.b64}` } }))],
    });
    pendingImages = [];
  };
  for (const m of messages) {
    if (m.role !== 'tool') flushImages();
    if (m.role === 'user') {
      if (m.images && m.images.length) {
        out.push({ role: 'user', content: [{ type: 'text', text: m.text || '' },
          ...m.images.map((im) => ({ type: 'image_url', image_url: { url: `data:${im.mime};base64,${im.b64}` } }))] });
      } else out.push({ role: 'user', content: m.text || '(empty)' });
    } else if (m.role === 'assistant') {
      const o = { role: 'assistant', content: m.text || '' };
      if (m.tool_calls && m.tool_calls.length) {
        o.tool_calls = m.tool_calls.map((tc) => ({ id: tc.id, type: 'function', function: { name: tc.name, arguments: JSON.stringify(tc.args || {}) } }));
        if (!o.content) o.content = null;
      }
      out.push(o);
    } else if (m.role === 'tool') {
      out.push({ role: 'tool', tool_call_id: m.tool_call_id, content: m.text || '(no output)' });
      if (m.images) pendingImages.push(...m.images);
    }
  }
  flushImages();
  return out;
}

async function openaiTurn(cfg, { system, messages, tools, signal, onText }) {
  const body = { model: cfg.model, messages: toOpenAI(system, messages), stream: true };
  if (cfg.id === 'openai' || cfg.id === 'openrouter') body.stream_options = { include_usage: true };
  if (tools && tools.length) {
    body.tools = tools.map((t) => ({ type: 'function', function: { name: t.name, description: t.description, parameters: t.parameters } }));
  }
  const headers = { 'content-type': 'application/json' };
  if (cfg.key) headers.authorization = `Bearer ${cfg.key}`;
  const res = await fetch(`${cfg.base}/chat/completions`, { method: 'POST', headers, body: JSON.stringify(body), signal });
  if (!res.ok) throw await httpError(res, cfg.label);
  let text = '';
  const parts = [];
  let stop = '';
  const usage = { input: 0, output: 0 };
  const ctype = res.headers.get('content-type') || '';
  if (!ctype.includes('text/event-stream')) {
    // some local servers ignore stream:true
    const j = await res.json();
    const msg = (j.choices && j.choices[0] && j.choices[0].message) || {};
    text = msg.content || '';
    if (text) onText && onText(text);
    for (const tc of msg.tool_calls || []) parts.push({ id: tc.id, name: tc.function.name, json: tc.function.arguments || '' });
    stop = (j.choices && j.choices[0] && j.choices[0].finish_reason) || '';
  } else {
    for await (const ev of sseEvents(res.body, signal)) {
      if (ev.data === '[DONE]') break;
      let j;
      try { j = JSON.parse(ev.data); } catch { continue; }
      if (j.error) throw new Error(`${cfg.label}: ${j.error.message || JSON.stringify(j.error)}`);
      if (j.usage) { usage.input = j.usage.prompt_tokens || 0; usage.output = j.usage.completion_tokens || 0; }
      const ch = j.choices && j.choices[0];
      if (!ch) continue;
      const d = ch.delta || {};
      if (d.content) { text += d.content; onText && onText(d.content); }
      for (const tc of d.tool_calls || []) {
        const i = tc.index != null ? tc.index : parts.length;
        parts[i] = parts[i] || { id: '', name: '', json: '' };
        if (tc.id) parts[i].id = tc.id;
        if (tc.function && tc.function.name) parts[i].name += tc.function.name;
        if (tc.function && tc.function.arguments) parts[i].json += tc.function.arguments;
      }
      if (ch.finish_reason) stop = ch.finish_reason;
    }
  }
  const calls = parts.filter(Boolean).map((p, i) => {
    let args = {};
    try { args = p.json ? JSON.parse(p.json) : {}; } catch { args = { _unparsed: p.json }; }
    return { id: p.id || `call_${Date.now().toString(36)}_${i}`, name: p.name, args };
  });
  return { text, tool_calls: calls, stop, usage };
}

async function complete(cfg, req) {
  return cfg.format === 'anthropic' ? anthropicTurn(cfg, req) : openaiTurn(cfg, req);
}

// Model list for the Settings page (asked only when the user opens the list).
async function listModels(settings, engine) {
  const e = ENGINES[engine];
  if (!e) throw new Error('unknown engine');
  const base = (e.base || String(settings.read().local_base_url || '')).replace(/\/+$/, '');
  const key = settings.key(e.key);
  const headers = {};
  if (e.format === 'anthropic') { headers['x-api-key'] = key; headers['anthropic-version'] = '2023-06-01'; }
  else if (key) headers.authorization = `Bearer ${key}`;
  const res = await fetch(`${base}/models${e.format === 'anthropic' ? '?limit=100' : ''}`, { headers, signal: AbortSignal.timeout(20000) });
  if (!res.ok) throw await httpError(res, e.label);
  const j = await res.json();
  const rows = j.data || j.models || [];
  return rows.map((m) => String(m.id || m.name || '').replace(/^models\//, '')).filter(Boolean).sort();
}

module.exports = { ENGINES, engineConfig, complete, listModels, toAnthropic, toOpenAI, sseEvents };
