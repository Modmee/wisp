'use strict';
// Wires the server together and starts it on 127.0.0.1.
const fs = require('fs');
const path = require('path');
const { brand, rid, iso, readJson, writeJson, mkdirp } = require('./util');
const { layout } = require('./paths');
const dbMod = require('./db');
const { createSettings } = require('./settings');
const { createMemory, tools: memoryTools } = require('./memory');
const { createHands, pcTool } = require('./hands');
const { createAgent } = require('./agent');
const { createServer } = require('./server');
const { createScheduler } = require('./scheduler');
const browser = require('./tools/browser');

const LOOPBACK = '127.0.0.1';

function makeLog(P) {
  const file = path.join(P.logs, 'server.log');
  return (msg) => {
    const line = `${iso()} ${msg}`;
    console.log(line);
    try {
      try { if (fs.statSync(file).size > 5 * 1024 * 1024) fs.renameSync(file, file + '.1'); } catch { /* none yet */ }
      fs.appendFileSync(file, line + '\n');
    } catch { /* logging must never stop the server */ }
  };
}

async function start({ dataDir, port }) {
  mkdirp(dataDir);
  const P = layout(dataDir);
  const log = makeLog(P);
  const prev = readJson(P.localPair, {});
  const localToken = typeof prev.token === 'string' && prev.token.length >= 32 ? prev.token : rid(32);

  const db = dbMod.open(P.db);
  const settings = createSettings(P);
  const memory = createMemory(db);
  const hands = createHands({ db, P, brand, log, localToken });
  const app = { db, P, settings, memory, hands, brand, log, localToken, port: 0, baseUrl: () => `http://${LOOPBACK}:${app.port}` };

  const tools = [
    ...require('./tools/files').tools,
    ...require('./tools/exec').tools,
    ...require('./tools/web').tools,
    ...browser.tools,
    ...memoryTools,
    ...require('./tools/skills').tools,
    ...require('./tools/schedule').tools,
    ...require('./tools/pages').tools,
    pcTool,
  ];
  app.agent = createAgent({ ...app, tools, baseUrl: app.baseUrl });
  const server = createServer(app);
  await new Promise((resolve, reject) => {
    server.once('error', (e) => reject(e.code === 'EADDRINUSE' ? Object.assign(new Error(`port ${port} is in use; start with --port <another> (or --port 0 for any free port)`), { code: 'EADDRINUSE' }) : e));
    server.listen(port, LOOPBACK, resolve);
  });
  app.port = server.address().port;

  // local pairing file: how the desktop client (and the user) find this server
  const code = hands.newCode();
  const pair = {
    url: app.baseUrl(),
    token: localToken,
    created: prev.token === localToken && prev.created ? prev.created : iso(),
    started: iso(),
    pid: process.pid,
    pair_link: `${app.baseUrl()}/pair/${code.code}`,
    pair_expires: code.expires,
    login_url: `${app.baseUrl()}/#token=${localToken}`,
  };
  writeJson(P.localPair, pair, { private: true });

  const scheduler = createScheduler({ db, agent: app.agent, log });
  scheduler.start();
  setTimeout(() => scheduler.tick(), 2000).unref();
  log(`${brand.name} ${brand.version} listening on ${app.baseUrl()} (data: ${P.data})`);
  log(`open the chat: ${app.baseUrl()}/  (login token is in ${P.localPair})`);

  let stopping = null;
  async function stop() {
    if (stopping) return stopping;
    stopping = (async () => {
      log('stopping');
      scheduler.stop();
      app.agent.stopAll();
      browser.shutdown();
      await new Promise((r) => { server.close(() => r()); server.closeAllConnections && server.closeAllConnections(); setTimeout(r, 3000).unref(); });
      try { const cur = readJson(P.localPair, {}); if (cur.pid === process.pid) writeJson(P.localPair, { ...cur, pid: null, stopped: iso() }, { private: true }); } catch { /* ignore */ }
      try { db.close(); } catch { /* ignore */ }
    })();
    return stopping;
  }
  return Object.assign(app, { server, stop });
}

module.exports = { start, LOOPBACK };
