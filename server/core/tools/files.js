'use strict';
// File tools on this computer. Relative paths are taken from the agent's workspace folder (<data>/workspace).
const fs = require('fs');
const os = require('os');
const path = require('path');
const { clip } = require('../util');

const SKIP_DIRS = new Set(['.git', 'node_modules', '.cache', '__pycache__', '$RECYCLE.BIN', 'System Volume Information']);
const MAX_READ = 400 * 1024;

function resolvePath(ctx, p) {
  let s = String(p || '').trim();
  if (!s) throw new Error('path is required');
  if (s === '~' || s.startsWith('~/') || s.startsWith('~\\')) s = path.join(os.homedir(), s.slice(1));
  return path.resolve(ctx.P.workspace, s);
}

function inside(child, parent) {
  const rel = path.relative(parent, child);
  return rel === '' || (!rel.startsWith('..') && !path.isAbsolute(rel));
}

function isBinary(buf) {
  const n = Math.min(buf.length, 8000);
  for (let i = 0; i < n; i++) if (buf[i] === 0) return true;
  return false;
}

function globToRegex(glob) {
  let re = '';
  const g = glob.replace(/\\/g, '/');
  for (let i = 0; i < g.length; i++) {
    const c = g[i];
    if (c === '*') {
      if (g[i + 1] === '*') {
        re += '.*';
        i++;
        if (g[i + 1] === '/') i++;
      } else re += '[^/]*';
    } else if (c === '?') re += '[^/]';
    else if (c === '{') {
      const end = g.indexOf('}', i);
      if (end > i) { re += '(' + g.slice(i + 1, end).split(',').map((x) => x.replace(/[.+^$()|[\]\\]/g, '\\$&')).join('|') + ')'; i = end; } else re += '\\{';
    } else re += c.replace(/[.+^$()|[\]\\]/g, '\\$&');
  }
  return new RegExp('^' + re + '$', process.platform === 'win32' ? 'i' : '');
}

function* walk(dir, depth = 0, limits = { files: 0 }) {
  if (depth > 25 || limits.files > 200000) return;
  let ents;
  try { ents = fs.readdirSync(dir, { withFileTypes: true }); } catch { return; }
  for (const e of ents) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) {
      if (SKIP_DIRS.has(e.name)) continue;
      yield* walk(p, depth + 1, limits);
    } else if (e.isFile()) {
      limits.files++;
      yield p;
    }
  }
}

const tools = [
  {
    name: 'read_file',
    description: 'Read a text file on this computer. Relative paths start in your workspace folder. Use offset/limit (lines) for big files.',
    parameters: { type: 'object', properties: { path: { type: 'string' }, offset: { type: 'integer', description: 'first line, 1-based' }, limit: { type: 'integer', description: 'number of lines' } }, required: ['path'] },
    async run(a, ctx) {
      const p = resolvePath(ctx, a.path);
      const st = fs.statSync(p);
      if (st.isDirectory()) throw new Error(`${p} is a folder; use list_dir`);
      const fd = fs.openSync(p, 'r');
      const buf = Buffer.alloc(Math.min(st.size, a.offset || a.limit ? 64 * 1024 * 1024 : MAX_READ));
      fs.readSync(fd, buf, 0, buf.length, 0);
      fs.closeSync(fd);
      if (isBinary(buf)) return `${p} is a binary file (${st.size} bytes); use view_image for pictures.`;
      let text = buf.toString('utf8');
      if (a.offset || a.limit) {
        const lines = text.split('\n');
        const from = Math.max(1, a.offset || 1);
        const to = a.limit ? from - 1 + a.limit : lines.length;
        text = lines.slice(from - 1, to).map((l, i) => `${from + i}\t${l}`).join('\n');
      }
      const more = st.size > buf.length ? `\n[file is ${st.size} bytes; only the first ${buf.length} were read — use offset/limit]` : '';
      return clip(text, MAX_READ) + more;
    },
  },
  {
    name: 'write_file',
    description: 'Create or overwrite a file on this computer (parent folders are created). Relative paths go into your workspace folder.',
    parameters: { type: 'object', properties: { path: { type: 'string' }, content: { type: 'string' } }, required: ['path', 'content'] },
    risky(a, ctx) {
      const p = resolvePath(ctx, a.path);
      return inside(p, ctx.P.workspace) ? null : `write ${p}`;
    },
    async run(a, ctx) {
      const p = resolvePath(ctx, a.path);
      fs.mkdirSync(path.dirname(p), { recursive: true });
      const existed = fs.existsSync(p);
      fs.writeFileSync(p, String(a.content ?? ''));
      return `${existed ? 'Overwrote' : 'Created'} ${p} (${Buffer.byteLength(String(a.content ?? ''))} bytes)`;
    },
  },
  {
    name: 'edit_file',
    description: 'Replace exact text in a file. old must match exactly once unless replace_all is true.',
    parameters: { type: 'object', properties: { path: { type: 'string' }, old: { type: 'string' }, new: { type: 'string' }, replace_all: { type: 'boolean' } }, required: ['path', 'old', 'new'] },
    risky(a, ctx) {
      const p = resolvePath(ctx, a.path);
      return inside(p, ctx.P.workspace) ? null : `edit ${p}`;
    },
    async run(a, ctx) {
      const p = resolvePath(ctx, a.path);
      const text = fs.readFileSync(p, 'utf8');
      const old = String(a.old);
      if (!old) throw new Error('old must not be empty');
      const count = text.split(old).length - 1;
      if (count === 0) throw new Error('old text not found in the file (it must match exactly, including spaces)');
      if (count > 1 && !a.replace_all) throw new Error(`old text matches ${count} times; give more context or set replace_all`);
      const out = a.replace_all ? text.split(old).join(String(a.new)) : text.replace(old, () => String(a.new));
      fs.writeFileSync(p, out);
      return `Edited ${p} (${a.replace_all ? count : 1} replacement${count > 1 && a.replace_all ? 's' : ''})`;
    },
  },
  {
    name: 'list_dir',
    description: 'List a folder on this computer (names, sizes, dates).',
    parameters: { type: 'object', properties: { path: { type: 'string' } }, required: ['path'] },
    async run(a, ctx) {
      const p = resolvePath(ctx, a.path);
      const ents = fs.readdirSync(p, { withFileTypes: true });
      const rows = ents.slice(0, 1000).map((e) => {
        let size = '', mtime = '';
        try { const s = fs.statSync(path.join(p, e.name)); size = e.isDirectory() ? '' : String(s.size); mtime = s.mtime.toISOString().slice(0, 16); } catch { /* ignore */ }
        return `${e.isDirectory() ? 'd' : '-'} ${size.padStart(12)} ${mtime.padEnd(16)} ${e.name}`;
      });
      return `${p} (${ents.length} entries)\n` + rows.join('\n') + (ents.length > 1000 ? '\n[first 1000 shown]' : '');
    },
  },
  {
    name: 'glob',
    description: 'Find files by name pattern, e.g. "**/*.pdf" under a folder.',
    parameters: { type: 'object', properties: { pattern: { type: 'string' }, path: { type: 'string', description: 'folder to search (default: workspace)' } }, required: ['pattern'] },
    async run(a, ctx) {
      const base = resolvePath(ctx, a.path || '.');
      const re = globToRegex(a.pattern);
      const out = [];
      for (const f of walk(base)) {
        const rel = path.relative(base, f).split(path.sep).join('/');
        if (re.test(rel) || (!a.pattern.includes('/') && re.test(path.basename(f)))) out.push(f);
        if (out.length >= 500) break;
      }
      return out.length ? out.join('\n') + (out.length >= 500 ? '\n[stopped at 500]' : '') : 'no matches';
    },
  },
  {
    name: 'grep',
    description: 'Search file contents with a regular expression under a folder (or in one file).',
    parameters: { type: 'object', properties: { pattern: { type: 'string' }, path: { type: 'string' }, glob: { type: 'string', description: 'only files whose name matches, e.g. *.md' }, ignore_case: { type: 'boolean' } }, required: ['pattern'] },
    async run(a, ctx) {
      const base = resolvePath(ctx, a.path || '.');
      const re = new RegExp(a.pattern, a.ignore_case ? 'i' : '');
      const gre = a.glob ? globToRegex(a.glob) : null;
      const files = fs.statSync(base).isFile() ? [base] : walk(base);
      const out = [];
      for (const f of files) {
        if (gre && !gre.test(path.basename(f))) continue;
        let buf;
        try { const s = fs.statSync(f); if (s.size > 4 * 1024 * 1024) continue; buf = fs.readFileSync(f); } catch { continue; }
        if (isBinary(buf)) continue;
        const lines = buf.toString('utf8').split('\n');
        for (let i = 0; i < lines.length; i++) {
          if (re.test(lines[i])) { out.push(`${f}:${i + 1}: ${lines[i].slice(0, 300)}`); if (out.length >= 300) break; }
        }
        if (out.length >= 300) break;
      }
      return out.length ? out.join('\n') + (out.length >= 300 ? '\n[stopped at 300 matches]' : '') : 'no matches';
    },
  },
  {
    name: 'view_image',
    description: 'Look at a picture file on this computer (png, jpg, gif, webp).',
    parameters: { type: 'object', properties: { path: { type: 'string' } }, required: ['path'] },
    async run(a, ctx) {
      const p = resolvePath(ctx, a.path);
      const ext = path.extname(p).toLowerCase();
      const mime = { '.png': 'image/png', '.jpg': 'image/jpeg', '.jpeg': 'image/jpeg', '.gif': 'image/gif', '.webp': 'image/webp' }[ext];
      if (!mime) throw new Error('not a supported picture type (png, jpg, gif, webp)');
      const buf = fs.readFileSync(p);
      if (buf.length > 5 * 1024 * 1024) throw new Error('picture is over 5 MB');
      return { text: `${p} (${buf.length} bytes)`, images: [{ mime, b64: buf.toString('base64') }] };
    },
  },
];

module.exports = { tools, resolvePath, inside, globToRegex };
