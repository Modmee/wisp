#!/usr/bin/env node
'use strict';
// Start the server:   node launch.js [--data <folder>] [--port <port>]
// Stop a running one: node launch.js --stop [--data <folder>]
// It listens on 127.0.0.1 only. Ctrl+C, SIGTERM, Ctrl+Break (Windows) or --stop end it cleanly.

// node:sqlite prints an "experimental" notice on Node 22; it is expected, so keep the console clean.
const emitWarning = process.emitWarning;
process.emitWarning = function (w, ...rest) {
  const type = typeof rest[0] === 'string' ? rest[0] : rest[0] && rest[0].type;
  if ((type === 'ExperimentalWarning' || (w && w.name === 'ExperimentalWarning')) && /sqlite/i.test(String((w && w.message) || w))) return undefined;
  return emitWarning.call(process, w, ...rest);
};

const path = require('path');
const fs = require('fs');
const brand = require('./core/brand.json');
const { defaultDataDir } = require('./core/paths');

const DEFAULT_PORT = 47380;

function usage() {
  return `${brand.name} ${brand.version}

  node launch.js [--data <folder>] [--port <port>]   start (default port ${DEFAULT_PORT}; 0 = any free port)
  node launch.js --stop [--data <folder>]            stop the server that uses this data folder
  node launch.js --version

Default data folder: ${defaultDataDir()}
Environment: WISP_DATA_DIR, WISP_PORT; provider keys may also come from ANTHROPIC_API_KEY, OPENAI_API_KEY,
OPENROUTER_API_KEY, GEMINI_API_KEY (used as given, never written to disk).
`;
}

function parse(argv) {
  const o = { data: process.env.WISP_DATA_DIR || '', port: process.env.WISP_PORT ? Number(process.env.WISP_PORT) : DEFAULT_PORT };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    const val = () => { const v = a.includes('=') ? a.split('=').slice(1).join('=') : argv[++i]; if (v === undefined) throw new Error(`${a} needs a value`); return v; };
    if (a === '--data' || a.startsWith('--data=')) o.data = val();
    else if (a === '--port' || a.startsWith('--port=')) o.port = Number(val());
    else if (a === '--host' || a.startsWith('--host=')) {
      const h = val();
      if (h !== '127.0.0.1' && h !== 'localhost') throw new Error('this server only listens on 127.0.0.1 (this computer)');
    } else if (a === '--stop') o.stop = true;
    else if (a === '--version' || a === '-v') o.version = true;
    else if (a === '--help' || a === '-h') o.help = true;
    else throw new Error(`unknown option ${a}`);
  }
  if (!Number.isInteger(o.port) || o.port < 0 || o.port > 65535) throw new Error('--port must be 0-65535');
  o.data = path.resolve(o.data || defaultDataDir());
  return o;
}

async function stopOther(dataDir) {
  const f = path.join(dataDir, 'local-pair.json');
  let pair;
  try { pair = JSON.parse(fs.readFileSync(f, 'utf8')); } catch { console.log('no server info in ' + f); return 1; }
  if (!pair.pid) { console.log('not running'); return 0; }
  try {
    const r = await fetch(`${pair.url}/api/shutdown`, { method: 'POST', headers: { authorization: `Bearer ${pair.token}` }, signal: AbortSignal.timeout(10000) });
    console.log(r.ok ? 'stopping' : `the server answered ${r.status}`);
    return r.ok ? 0 : 1;
  } catch (e) {
    console.log(`could not reach ${pair.url}: ${e.message}`);
    return 1;
  }
}

async function main() {
  let o;
  try { o = parse(process.argv.slice(2)); } catch (e) { console.error(`${e.message}\n\n${usage()}`); process.exit(2); }
  if (o.help) { console.log(usage()); return; }
  if (o.version) { console.log(`${brand.name} ${brand.version} (node ${process.versions.node})`); return; }
  if (o.stop) process.exit(await stopOther(o.data));
  const [maj, min] = process.versions.node.split('.').map(Number);
  if (maj < 22 || (maj === 22 && min < 5)) { console.error(`Node 22.5 or newer is needed (this is ${process.versions.node}).`); process.exit(1); }

  // everything the server writes is for this user only
  if (process.platform !== 'win32') process.umask(0o077);
  const { start } = require('./core/app');
  let app;
  try { app = await start({ dataDir: o.data, port: o.port }); } catch (e) { console.error(`${brand.name}: ${e.message}`); process.exit(e.code === 'EADDRINUSE' ? 3 : 1); }
  let exiting = false;
  const quit = async (why) => {
    if (exiting) return;
    exiting = true;
    app.log(`${why}: shutting down`);
    const hard = setTimeout(() => process.exit(0), 8000);
    hard.unref();
    await app.stop();
    process.exit(0);
  };
  for (const s of ['SIGINT', 'SIGTERM', 'SIGHUP', 'SIGBREAK']) {
    try { process.on(s, () => quit(s)); } catch { /* signal not on this OS */ }
  }
  app.onShutdown = () => quit('shutdown request');
  process.on('uncaughtException', (e) => app.log(`uncaught: ${e.stack || e}`));
  process.on('unhandledRejection', (e) => app.log(`unhandled: ${(e && e.stack) || e}`));
}

main();
