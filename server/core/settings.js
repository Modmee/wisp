'use strict';
// Settings (engine, model, approvals) and provider keys. Keys pasted in the Settings page are kept in <data>/keys.json
// (user-only). Keys given in the environment are used as they are and never written anywhere.
const { readJson, writeJson } = require('./util');

const KEY_NAMES = ['ANTHROPIC_API_KEY', 'OPENAI_API_KEY', 'OPENROUTER_API_KEY', 'GEMINI_API_KEY', 'LOCAL_API_KEY'];

const DEFAULTS = {
  engine: '',            // anthropic | openai | openrouter | gemini | local
  model: '',
  local_base_url: 'http://127.0.0.1:1234/v1',
  approvals: 'ask',      // ask | trusted
  agent_name: '',
  max_steps: 40,
};

function createSettings(P, env = process.env) {
  let cache = null;
  const read = () => (cache = cache || { ...DEFAULTS, ...readJson(P.settings, {}) });
  return {
    read,
    update(patch) {
      const cur = read();
      const next = { ...cur };
      for (const k of Object.keys(DEFAULTS)) if (patch[k] !== undefined) next[k] = patch[k];
      if (!['ask', 'trusted'].includes(next.approvals)) next.approvals = 'ask';
      next.max_steps = Math.max(1, Math.min(200, Number(next.max_steps) || DEFAULTS.max_steps));
      writeJson(P.settings, next, { private: true });
      cache = next;
      return next;
    },
    key(name) {
      if (env[name]) return env[name];
      const k = readJson(P.secrets, {});
      return k[name] || '';
    },
    keyStatus() {
      const k = readJson(P.secrets, {});
      const out = {};
      for (const n of KEY_NAMES) out[n] = env[n] ? 'environment' : k[n] ? 'saved' : '';
      return out;
    },
    setKey(name, value) {
      if (!KEY_NAMES.includes(name)) throw new Error('unknown key name');
      const k = readJson(P.secrets, {});
      if (value) k[name] = String(value).trim(); else delete k[name];
      writeJson(P.secrets, k, { private: true });
    },
  };
}

module.exports = { createSettings, KEY_NAMES, DEFAULTS };
