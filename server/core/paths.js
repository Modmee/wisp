'use strict';
// Where everything lives. The package folder is read-only for the server: every file it writes goes into the data folder.
const os = require('os');
const path = require('path');
const { brand, mkdirp } = require('./util');

function defaultDataDir(env = process.env, platform = process.platform) {
  const slug = brand.slug;
  if (platform === 'win32') {
    const base = env.LOCALAPPDATA || env.APPDATA || path.join(os.homedir(), 'AppData', 'Local');
    return path.join(base, brand.name, 'data');
  }
  if (platform === 'darwin') return path.join(os.homedir(), 'Library', 'Application Support', brand.name);
  const xdg = env.XDG_DATA_HOME || path.join(os.homedir(), '.local', 'share');
  return path.join(xdg, slug);
}

function layout(dataDir) {
  const D = path.resolve(dataDir);
  const P = {
    data: D,
    db: path.join(D, 'store.db'),
    settings: path.join(D, 'settings.json'),
    secrets: path.join(D, 'keys.json'),
    localPair: path.join(D, 'local-pair.json'),
    skills: path.join(D, 'skills'),
    pages: path.join(D, 'pages'),
    media: path.join(D, 'media'),
    xfer: path.join(D, 'transfers'),
    browser: path.join(D, 'browser-profile'),
    workspace: path.join(D, 'workspace'),
    logs: path.join(D, 'logs'),
  };
  for (const k of ['data', 'skills', 'pages', 'media', 'xfer', 'workspace', 'logs']) mkdirp(P[k]);
  return P;
}

module.exports = { defaultDataDir, layout };
