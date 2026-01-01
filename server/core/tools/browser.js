'use strict';
// Drive the Chrome, Edge, Chromium or Brave already installed on this computer, through the DevTools protocol over a
// loopback WebSocket (Node 22's built-in WebSocket: no extra packages). Runs with its own profile in <data>/browser-profile.
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawn, spawnSync } = require('child_process');
const { clip } = require('../util');

function findBrowser() {
  if (process.env.WISP_BROWSER && fs.existsSync(process.env.WISP_BROWSER)) return process.env.WISP_BROWSER;
  const c = [];
  if (process.platform === 'win32') {
    const roots = [process.env.ProgramFiles, process.env['ProgramFiles(x86)'], process.env.LOCALAPPDATA].filter(Boolean);
    for (const r of roots) {
      c.push(path.join(r, 'Google', 'Chrome', 'Application', 'chrome.exe'));
      c.push(path.join(r, 'Microsoft', 'Edge', 'Application', 'msedge.exe'));
      c.push(path.join(r, 'BraveSoftware', 'Brave-Browser', 'Application', 'brave.exe'));
      c.push(path.join(r, 'Chromium', 'Application', 'chrome.exe'));
    }
  } else if (process.platform === 'darwin') {
    for (const app of ['Google Chrome', 'Microsoft Edge', 'Chromium', 'Brave Browser']) {
      c.push(`/Applications/${app}.app/Contents/MacOS/${app}`);
      c.push(path.join(os.homedir(), 'Applications', `${app}.app`, 'Contents', 'MacOS', app));
    }
  } else {
    for (const n of ['google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser', 'microsoft-edge', 'brave-browser']) {
      const r = spawnSync('which', [n], { encoding: 'utf8' });
      if (r.status === 0 && r.stdout.trim()) c.push(r.stdout.trim());
    }
  }
  return c.find((p) => { try { return fs.statSync(p).isFile(); } catch { return false; } }) || null;
}

class Cdp {
  constructor(ws) {
    this.ws = ws;
    this.n = 0;
    this.wait = new Map();
    this.listeners = [];
    ws.addEventListener('message', (ev) => {
      let m;
      try { m = JSON.parse(typeof ev.data === 'string' ? ev.data : Buffer.from(ev.data).toString('utf8')); } catch { return; }
      if (m.id && this.wait.has(m.id)) {
        const w = this.wait.get(m.id);
        this.wait.delete(m.id);
        if (m.error) w.reject(new Error(m.error.message || 'browser error'));
        else w.resolve(m.result || {});
      } else if (m.method) for (const l of this.listeners) l(m);
    });
    ws.addEventListener('close', () => { for (const w of this.wait.values()) w.reject(new Error('browser closed')); this.wait.clear(); this.closed = true; });
  }
  send(method, params = {}, sessionId, timeoutMs = 45000) {
    const id = ++this.n;
    return new Promise((resolve, reject) => {
      const t = setTimeout(() => { this.wait.delete(id); reject(new Error(`${method} timed out`)); }, timeoutMs);
      this.wait.set(id, { resolve: (r) => { clearTimeout(t); resolve(r); }, reject: (e) => { clearTimeout(t); reject(e); } });
      this.ws.send(JSON.stringify(sessionId ? { id, method, params, sessionId } : { id, method, params }));
    });
  }
}

let B = null; // { proc, cdp, session }

async function start(ctx, visible) {
  if (B && !B.cdp.closed) return B;
  const exe = findBrowser();
  if (!exe) throw new Error('No Chrome, Edge, Chromium or Brave found on this computer. Install one, or set WISP_BROWSER to its program file.');
  const prof = ctx.P.browser;
  fs.mkdirSync(prof, { recursive: true });
  const portFile = path.join(prof, 'DevToolsActivePort');
  try { fs.unlinkSync(portFile); } catch { /* none */ }
  const args = [
    `--user-data-dir=${prof}`, '--remote-debugging-port=0', '--remote-debugging-address=127.0.0.1',
    '--no-first-run', '--no-default-browser-check', '--disable-background-networking', '--disable-component-update',
    '--disable-sync', '--disable-default-apps', '--no-pings', '--metrics-recording-only', '--window-size=1280,900',
  ];
  if (!visible) args.push('--headless=new');
  if (process.platform === 'linux' && typeof process.getuid === 'function' && process.getuid() === 0) args.push('--no-sandbox');
  args.push('about:blank');
  const proc = spawn(exe, args, { stdio: 'ignore', windowsHide: true, detached: false });
  let port = null, wsPath = null;
  for (let i = 0; i < 150 && !port; i++) {
    await new Promise((r) => setTimeout(r, 100));
    try {
      const [p, w] = fs.readFileSync(portFile, 'utf8').split(/\r?\n/);
      if (p && w) { port = p.trim(); wsPath = w.trim(); }
    } catch { /* not yet */ }
    if (proc.exitCode != null) throw new Error(`the browser exited at once (code ${proc.exitCode})`);
  }
  if (!port) { try { proc.kill(); } catch { /* ignore */ } throw new Error('the browser did not open its control port'); }
  const ws = new WebSocket(`ws://127.0.0.1:${port}${wsPath}`);
  await new Promise((res, rej) => { ws.addEventListener('open', res, { once: true }); ws.addEventListener('error', () => rej(new Error('could not connect to the browser')), { once: true }); });
  const cdp = new Cdp(ws);
  const { targetInfos } = await cdp.send('Target.getTargets');
  let page = (targetInfos || []).find((t) => t.type === 'page');
  if (!page) page = { targetId: (await cdp.send('Target.createTarget', { url: 'about:blank' })).targetId };
  const { sessionId } = await cdp.send('Target.attachToTarget', { targetId: page.targetId, flatten: true });
  await cdp.send('Page.enable', {}, sessionId);
  await cdp.send('Runtime.enable', {}, sessionId);
  B = { proc, cdp, session: sessionId, exe };
  proc.on('exit', () => { if (B && B.proc === proc) B = null; });
  return B;
}

async function evaluate(b, expression) {
  const r = await b.cdp.send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true }, b.session);
  if (r.exceptionDetails) throw new Error((r.exceptionDetails.exception && r.exceptionDetails.exception.description) || r.exceptionDetails.text || 'script error');
  return r.result ? r.result.value : undefined;
}

async function waitLoad(b, ms = 30000) {
  const end = Date.now() + ms;
  await new Promise((r) => setTimeout(r, 300));
  while (Date.now() < end) {
    try { if ((await evaluate(b, 'document.readyState')) === 'complete') return; } catch { /* navigating */ }
    await new Promise((r) => setTimeout(r, 250));
  }
}

const FIND = (sel, text) => `(() => {
  const sel = ${JSON.stringify(sel || '')}, txt = ${JSON.stringify(text || '')}.toLowerCase();
  let el = null;
  if (sel) el = document.querySelector(sel);
  if (!el && txt) {
    const all = [...document.querySelectorAll('a,button,input,textarea,select,[role=button],[role=link],label,summary,[onclick]')];
    el = all.find(e => ((e.innerText || e.value || e.getAttribute('aria-label') || e.placeholder || '') + '').trim().toLowerCase() === txt)
      || all.find(e => ((e.innerText || e.value || e.getAttribute('aria-label') || e.placeholder || '') + '').toLowerCase().includes(txt));
  }
  return el;
})()`;

const tools = [
  {
    name: 'browser',
    description: 'Use a real web browser (the Chrome/Edge installed here, own profile). actions: open {url}, text (page text + links), screenshot, click {selector or text}, type {selector or text, text, submit}, eval {js}, close. Set visible:true on open to show the window.',
    parameters: {
      type: 'object',
      properties: {
        action: { type: 'string', enum: ['open', 'text', 'screenshot', 'click', 'type', 'eval', 'close'] },
        url: { type: 'string' }, selector: { type: 'string' }, text: { type: 'string' }, target_text: { type: 'string', description: 'for click/type: visible text of the element' },
        submit: { type: 'boolean' }, js: { type: 'string' }, visible: { type: 'boolean' },
      },
      required: ['action'],
    },
    async run(a, ctx) {
      if (a.action === 'close') {
        if (B) { try { await B.cdp.send('Browser.close'); } catch { try { B.proc.kill(); } catch { /* gone */ } } B = null; }
        return 'browser closed';
      }
      const b = await start(ctx, !!a.visible);
      const s = b.session;
      switch (a.action) {
        case 'open': {
          let url = String(a.url || '');
          if (!url) throw new Error('url is required');
          if (!/^[a-z]+:/i.test(url)) url = 'https://' + url;
          const r = await b.cdp.send('Page.navigate', { url }, s);
          if (r.errorText) throw new Error(`could not open ${url}: ${r.errorText}`);
          await waitLoad(b);
          const info = await evaluate(b, '({t: document.title, u: location.href})');
          return `opened ${info.u}\ntitle: ${info.t}\n(use action text or screenshot to see it)`;
        }
        case 'text': {
          const v = await evaluate(b, `(() => ({ u: location.href, t: document.title, x: document.body ? document.body.innerText : '',
            l: [...document.querySelectorAll('a[href]')].slice(0, 80).map(a => (a.innerText || '').trim().slice(0, 80) + ' -> ' + a.href).filter(s => !s.startsWith(' ->')) }))()`);
          return `${v.u}\n# ${v.t}\n${clip(v.x, 30000)}\n\nlinks:\n${v.l.join('\n')}`;
        }
        case 'screenshot': {
          const r = await b.cdp.send('Page.captureScreenshot', { format: 'png' }, s);
          const u = await evaluate(b, 'location.href');
          return { text: `screenshot of ${u}`, images: [{ mime: 'image/png', b64: r.data }] };
        }
        case 'click': {
          const ok = await evaluate(b, `(() => { const el = ${FIND(a.selector, a.target_text || a.text)}; if (!el) return false; el.scrollIntoView({block:'center'}); el.click(); return true; })()`);
          if (!ok) throw new Error('no element matches that selector or text');
          await waitLoad(b, 8000);
          return `clicked; now at ${await evaluate(b, 'location.href')}`;
        }
        case 'type': {
          const ok = await evaluate(b, `(() => { const el = ${FIND(a.selector, a.target_text)}; if (!el) return false; el.focus();
            const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
            const set = Object.getOwnPropertyDescriptor(proto, 'value');
            if (set && 'value' in el) set.set.call(el, ${JSON.stringify(String(a.text || ''))}); else el.textContent = ${JSON.stringify(String(a.text || ''))};
            el.dispatchEvent(new Event('input', {bubbles:true})); el.dispatchEvent(new Event('change', {bubbles:true})); return true; })()`);
          if (!ok) throw new Error('no input matches that selector or text');
          if (a.submit) {
            for (const type of ['keyDown', 'keyUp']) await b.cdp.send('Input.dispatchKeyEvent', { type, key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, text: type === 'keyDown' ? '\r' : undefined }, s);
            await waitLoad(b, 10000);
          }
          return `typed${a.submit ? ' and pressed Enter' : ''}; now at ${await evaluate(b, 'location.href')}`;
        }
        case 'eval': {
          const v = await evaluate(b, String(a.js || ''));
          return clip(typeof v === 'string' ? v : JSON.stringify(v, null, 2), 30000);
        }
        default:
          throw new Error('unknown action');
      }
    },
  },
];

function shutdown() {
  if (B) { try { B.proc.kill(); } catch { /* gone */ } B = null; }
}

module.exports = { tools, findBrowser, shutdown };
