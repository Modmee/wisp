'use strict';
// Unit + small integration tests. No network: fake provider servers on 127.0.0.1.  Run: node test/unit.js
process.removeAllListeners('warning');
process.on('warning', (w) => { if (!/SQLite/.test(String(w && w.message))) console.warn(w); });

const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');

const { complete, toAnthropic, toOpenAI, sseEvents } = require('../core/providers');
const { refusal } = require('../core/tools/exec');
const { globToRegex, resolvePath } = require('../core/tools/files');
const { open } = require('../core/db');
const { createMemory, ftsQuery } = require('../core/memory');
const { layout } = require('../core/paths');
const { nextDaily } = require('../core/tools/schedule');

const tests = [];
const test = (name, fn) => tests.push([name, fn]);

function fakeServer(handler) {
  return new Promise((resolve) => {
    const srv = http.createServer(handler);
    srv.listen(0, '127.0.0.1', () => resolve({ srv, base: `http://127.0.0.1:${srv.address().port}` }));
  });
}
const readBody = (req) => new Promise((r) => { let b = ''; req.on('data', (c) => (b += c)); req.on('end', () => r(b ? JSON.parse(b) : null)); });
function sse(res, events, named) {
  res.writeHead(200, { 'content-type': 'text/event-stream' });
  for (const e of events) res.write((named ? `event: ${e.type}\n` : '') + `data: ${typeof e === 'string' ? e : JSON.stringify(e)}\n\n`);
  res.end();
}

// ---- refusal list ----------------------------------------------------------------------------------------------------
test('refusal list blocks catastrophic commands', () => {
  for (const c of ['rm -rf /', 'rm -rf ~', 'sudo rm -rf /*', 'rm -rf --no-preserve-root /', 'rm -r -f /', 'rm --recursive --force ~', 'rm -rf "/"', 'mkfs.ext4 /dev/sda1',
    'dd if=/dev/zero of=/dev/sda', 'format C:', 'Format-Volume -DriveLetter C', 'Clear-Disk -Number 0', 'diskpart',
    'Remove-Item -Recurse -Force C:\\', 'vssadmin delete shadows /all', 'csrutil disable', 'spctl --master-disable',
    'Set-MpPreference -DisableRealtimeMonitoring $true', ':(){ :|:& };:', 'diskutil eraseDisk JHFS+ x disk0']) {
    assert.ok(refusal(c), `should refuse: ${c}`);
  }
});
test('refusal list lets ordinary commands through', () => {
  for (const c of ['echo hi', 'ls -la', 'rm -rf ./build', 'rm -rf node_modules', 'Get-ChildItem C:\\Users', 'dir', 'git status',
    'python3 -c "print(1)"', 'Remove-Item .\\tmp -Recurse', 'dd if=a.img of=b.img']) {
    assert.equal(refusal(c), null, `should allow: ${c}`);
  }
});

// ---- glob + paths ----------------------------------------------------------------------------------------------------
test('globToRegex', () => {
  const r = globToRegex('**/*.js');
  assert.ok(r.test('a/b/c.js'));
  assert.ok(r.test('c.js'));
  assert.ok(!r.test('c.jsx'));
  const r2 = globToRegex('src/*.{ts,tsx}');
  assert.ok(r2.test('src/a.ts') && r2.test('src/a.tsx') && !r2.test('src/x/a.ts'));
});
test('resolvePath: relative paths land in the workspace', () => {
  const P = { workspace: path.join(os.tmpdir(), 'ws') };
  assert.equal(resolvePath({ P }, 'a/b.txt'), path.join(P.workspace, 'a', 'b.txt'));
  assert.equal(resolvePath({ P }, '~/x'), path.join(os.homedir(), 'x'));
});

// ---- memory ----------------------------------------------------------------------------------------------------------
test('memory: save, dedup, search, forget', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'wt-'));
  const db = open(path.join(dir, 's.db'));
  const m = createMemory(db);
  m.save({ subject: 'Sam', fact: 'Sam prefers tea over coffee', type: 'person' });
  m.save({ subject: 'Sam', fact: 'Sam prefers tea over coffee' });
  m.save({ subject: 'Garden', fact: 'Tomatoes go in the south bed', related_to: 'Sam', relation: 'tends' });
  assert.equal(m.count().facts, 2);
  const hits = m.search('what does sam drink, tea?');
  assert.ok(hits.some((h) => /tea/.test(h.text)));
  const about = m.about('Sam');
  assert.ok(about);
  m.forget(hits[0].id);
  assert.equal(m.count().facts, 1);
  assert.equal(ftsQuery('the and for'), '');
  db.close();
  fs.rmSync(dir, { recursive: true, force: true });
});

test('schedule: nextDaily is in the future', () => {
  const t = nextDaily('07:30');
  assert.ok(t > Date.now() && t - Date.now() <= 24 * 3600e3 + 1000);
});

test('layout creates the data folders', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'wt-'));
  const P = layout(path.join(dir, 'data'));
  for (const k of ['skills', 'pages', 'media', 'workspace', 'logs']) assert.ok(fs.statSync(P[k]).isDirectory(), k);
  fs.rmSync(dir, { recursive: true, force: true });
});

// ---- wire formats ----------------------------------------------------------------------------------------------------
test('toAnthropic: tool results first, same roles merged, images as blocks', () => {
  const out = toAnthropic([
    { role: 'user', text: 'hi' },
    { role: 'assistant', text: 'checking', tool_calls: [{ id: 't1', name: 'exec', args: { command: 'echo 1' } }] },
    { role: 'tool', tool_call_id: 't1', name: 'exec', text: '1', images: [{ mime: 'image/png', b64: 'AAAA' }] },
    { role: 'user', text: 'and?' },
  ]);
  assert.equal(out.length, 3);
  assert.equal(out[2].role, 'user');
  assert.equal(out[2].content[0].type, 'tool_result');
  assert.ok(JSON.stringify(out[2]).includes('"type":"image"'));
});
test('toOpenAI: tool images follow as a user message', () => {
  const out = toOpenAI('sys', [
    { role: 'user', text: 'hi' },
    { role: 'assistant', text: '', tool_calls: [{ id: 't1', name: 'pc', args: {} }] },
    { role: 'tool', tool_call_id: 't1', name: 'pc', text: 'shot', images: [{ mime: 'image/png', b64: 'AAAA' }] },
  ]);
  assert.equal(out[0].role, 'system');
  assert.equal(out[2].content, null);
  assert.equal(out[3].role, 'tool');
  assert.equal(out[4].role, 'user');
  assert.ok(out[4].content[1].image_url.url.startsWith('data:image/png;base64,'));
});

test('sseEvents handles split chunks and CRLF', async () => {
  const enc = new TextEncoder();
  const parts = ['event: a\r\ndata: {"x":', '1}\r\n\r\ndata: two\n', '\n'];
  const body = new ReadableStream({ start(c) { for (const p of parts) c.enqueue(enc.encode(p)); c.close(); } });
  const got = [];
  for await (const e of sseEvents(body)) got.push(e);
  assert.deepEqual(got, [{ event: 'a', data: '{"x":1}' }, { event: 'message', data: 'two' }]);
});

test('anthropic stream: text deltas + tool_use with split JSON', async () => {
  let seen;
  const { srv, base } = await fakeServer(async (req, res) => {
    seen = { url: req.url, key: req.headers['x-api-key'], ver: req.headers['anthropic-version'], body: await readBody(req) };
    sse(res, [
      { type: 'message_start', message: { usage: { input_tokens: 11 } } },
      { type: 'content_block_start', index: 0, content_block: { type: 'text', text: '' } },
      { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'Hel' } },
      { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'lo' } },
      { type: 'content_block_stop', index: 0 },
      { type: 'content_block_start', index: 1, content_block: { type: 'tool_use', id: 'tu1', name: 'exec' } },
      { type: 'content_block_delta', index: 1, delta: { type: 'input_json_delta', partial_json: '{"comm' } },
      { type: 'content_block_delta', index: 1, delta: { type: 'input_json_delta', partial_json: 'and":"echo hi"}' } },
      { type: 'content_block_stop', index: 1 },
      { type: 'message_delta', delta: { stop_reason: 'tool_use' }, usage: { output_tokens: 7 } },
      { type: 'message_stop' },
    ], true);
  });
  let streamed = '';
  const r = await complete({ format: 'anthropic', label: 'Anthropic', base: base + '/v1', key: 'k-test', model: 'm' },
    { system: 'sys', messages: [{ role: 'user', text: 'hi' }], tools: [{ name: 'exec', description: 'd', parameters: { type: 'object' } }], onText: (t) => (streamed += t) });
  srv.close();
  assert.equal(seen.url, '/v1/messages');
  assert.equal(seen.key, 'k-test');
  assert.equal(seen.ver, '2023-06-01');
  assert.equal(seen.body.tools[0].input_schema.type, 'object');
  assert.equal(r.text, 'Hello');
  assert.equal(streamed, 'Hello');
  assert.deepEqual(r.tool_calls, [{ id: 'tu1', name: 'exec', args: { command: 'echo hi' } }]);
  assert.equal(r.stop, 'tool_use');
  assert.deepEqual(r.usage, { input: 11, output: 7 });
});

test('anthropic: HTTP error is reported with the provider message', async () => {
  const { srv, base } = await fakeServer((req, res) => { res.writeHead(401, { 'content-type': 'application/json' }); res.end('{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}'); });
  await assert.rejects(complete({ format: 'anthropic', label: 'Anthropic', base, key: 'bad', model: 'm' }, { system: 's', messages: [{ role: 'user', text: 'x' }] }), /invalid x-api-key/);
  srv.close();
});

test('openai stream: text + tool_calls by index', async () => {
  let seen;
  const { srv, base } = await fakeServer(async (req, res) => {
    seen = { url: req.url, auth: req.headers.authorization, body: await readBody(req) };
    sse(res, [
      { choices: [{ delta: { content: 'Hi ' } }] },
      { choices: [{ delta: { content: 'there' } }] },
      { choices: [{ delta: { tool_calls: [{ index: 0, id: 'c1', function: { name: 'web_search', arguments: '{"que' } }] } }] },
      { choices: [{ delta: { tool_calls: [{ index: 0, function: { arguments: 'ry":"x"}' } }] } }] },
      { choices: [{ delta: {}, finish_reason: 'tool_calls' }] },
      { choices: [], usage: { prompt_tokens: 5, completion_tokens: 3 } },
      '[DONE]',
    ]);
  });
  const r = await complete({ id: 'openai', format: 'openai', label: 'OpenAI', base, key: 'k2', model: 'm' },
    { system: 's', messages: [{ role: 'user', text: 'x' }], tools: [{ name: 'web_search', description: 'd', parameters: { type: 'object' } }] });
  srv.close();
  assert.equal(seen.url, '/chat/completions');
  assert.equal(seen.auth, 'Bearer k2');
  assert.equal(seen.body.tools[0].function.name, 'web_search');
  assert.equal(r.text, 'Hi there');
  assert.deepEqual(r.tool_calls, [{ id: 'c1', name: 'web_search', args: { query: 'x' } }]);
});

// ---- whole server: agent loop through a fake local engine -------------------------------------------------------------
test('server + agent loop: tool call then answer, over the HTTP API', async () => {
  let step = 0;
  const bodies = [];
  const { srv: fake, base } = await fakeServer(async (req, res) => {
    bodies.push(await readBody(req));
    step++;
    if (step === 1) {
      sse(res, [{ choices: [{ delta: { tool_calls: [{ index: 0, id: 'c1', function: { name: 'memory_save', arguments: '{"subject":"Robin","fact":"Robin likes kites"}' } }] } }] },
        { choices: [{ delta: {}, finish_reason: 'tool_calls' }] }, '[DONE]']);
    } else {
      sse(res, [{ choices: [{ delta: { content: 'Saved.' } }] }, { choices: [{ delta: {}, finish_reason: 'stop' }] }, '[DONE]']);
    }
  });
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'wt-'));
  const { start } = require('../core/app');
  const app = await start({ dataDir: path.join(dir, 'data'), port: 0, quiet: true });
  try {
    const pair = JSON.parse(fs.readFileSync(path.join(dir, 'data', 'local-pair.json'), 'utf8'));
    if (process.platform !== 'win32') assert.equal(fs.statSync(path.join(dir, 'data', 'local-pair.json')).mode & 0o077, 0);
    const H = { authorization: `Bearer ${pair.token}`, 'content-type': 'application/json' };
    const api = async (m, p, b) => {
      const r = await fetch(pair.url + p, { method: m, headers: H, body: b ? JSON.stringify(b) : undefined });
      const out = { status: r.status, json: await r.json().catch(() => null) };
      if (process.env.T_DEBUG && out.status >= 400) console.log(m, p, out);
      return out;
    };
    assert.equal((await fetch(pair.url + '/api/state')).status, 401);
    const wrongHost = await new Promise((ok, bad) => {
      const u = new URL(pair.url);
      http.get({ host: '127.0.0.1', port: u.port, path: '/api/health', headers: { host: 'evil.example:80' } }, (r) => { r.resume(); ok(r.statusCode); }).on('error', bad);
    });
    assert.equal(wrongHost, 421);
    assert.equal((await api('PUT', '/api/settings', { engine: 'local', model: 'fake', local_base_url: base })).status, 200);
    const chat = (await api('POST', '/api/chats', {})).json.chat;
    const sent = await api('POST', `/api/chats/${chat.id}/send`, { text: 'remember that Robin likes kites' });
    assert.equal(sent.status, 200);
    assert.equal(sent.json.queued, false);
    let msgs;
    for (let i = 0; i < 100; i++) {
      const r = (await api('GET', `/api/chats/${chat.id}/messages`)).json;
      msgs = r.messages;
      if (!r.running && msgs.some((m) => m.role === 'assistant' && m.text === 'Saved.')) break;
      await new Promise((s) => setTimeout(s, 50));
    }
    assert.ok(msgs.some((m) => m.role === 'tool' && m.name === 'memory_save'), 'tool ran');
    assert.ok(msgs.some((m) => m.role === 'assistant' && m.text === 'Saved.'), 'final answer stored');
    assert.equal(bodies[1].messages.at(-1).role, 'tool');
    const mem = (await api('GET', '/api/memory?q=kites')).json;
    assert.ok(JSON.stringify(mem).includes('Robin likes kites'));
    // keys are stored in the data folder, private, never echoed back
    assert.equal((await api('PUT', '/api/keys', { name: 'OPENAI_API_KEY', value: 'sk-unit-test-value' })).status, 200);
    const st = (await api('GET', '/api/settings')).json;
    assert.ok(!JSON.stringify(st).includes('sk-unit-test-value'));
    if (process.platform !== 'win32') assert.equal(fs.statSync(path.join(dir, 'data', 'keys.json')).mode & 0o077, 0);
  } finally {
    await app.stop();
    fake.close();
  }
  const after = JSON.parse(fs.readFileSync(path.join(dir, 'data', 'local-pair.json'), 'utf8'));
  assert.equal(after.pid, null);
  fs.rmSync(dir, { recursive: true, force: true });
});

(async () => {
  let fail = 0;
  for (const [name, fn] of tests) {
    try { await fn(); console.log(`ok   ${name}`); } catch (e) { fail++; console.log(`FAIL ${name}\n     ${e && e.stack ? e.stack.split('\n').slice(0, 4).join('\n     ') : e}`); }
  }
  console.log(`\n${tests.length - fail}/${tests.length} passed`);
  process.exit(fail ? 1 : 0);
})();
