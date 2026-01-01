'use strict';
// Skills: reusable procedures the agent writes for itself, one Markdown file each in <data>/skills.
const fs = require('fs');
const path = require('path');

function slug(name) {
  return String(name || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 60);
}

function list(P) {
  let files = [];
  try { files = fs.readdirSync(P.skills).filter((f) => f.endsWith('.md')); } catch { return []; }
  return files.map((f) => {
    const text = fs.readFileSync(path.join(P.skills, f), 'utf8');
    const desc = (text.match(/^description:\s*(.+)$/m) || [])[1] || text.split('\n').find((l) => l.trim() && !l.startsWith('---') && !l.startsWith('#')) || '';
    return { name: f.slice(0, -3), description: desc.trim().slice(0, 200), text };
  });
}

const tools = [
  {
    name: 'skill_lookup',
    description: 'Find a saved skill (a procedure that worked before). With name, returns the full steps; with query, returns matching skills.',
    parameters: { type: 'object', properties: { name: { type: 'string' }, query: { type: 'string' } } },
    async run(a, ctx) {
      const all = list(ctx.P);
      if (a.name) {
        const s = all.find((x) => x.name === slug(a.name));
        return s ? s.text : `no skill named ${a.name}; saved skills: ${all.map((x) => x.name).join(', ') || 'none'}`;
      }
      const words = String(a.query || '').toLowerCase().split(/\W+/).filter((w) => w.length > 2);
      const hits = all.map((s) => ({ s, n: words.filter((w) => s.text.toLowerCase().includes(w)).length })).filter((x) => !words.length || x.n).sort((x, y) => y.n - x.n);
      return hits.length ? hits.slice(0, 10).map((x) => `- ${x.s.name}: ${x.s.description}`).join('\n') : 'no matching skills';
    },
  },
  {
    name: 'skill_save',
    description: 'Save or improve a skill after something non-trivial worked: a short description, the steps, and how to check it worked.',
    parameters: { type: 'object', properties: { name: { type: 'string' }, description: { type: 'string' }, steps: { type: 'string', description: 'Markdown: steps + a verification step' } }, required: ['name', 'description', 'steps'] },
    async run(a, ctx) {
      const n = slug(a.name);
      if (!n) throw new Error('name is required');
      const p = path.join(ctx.P.skills, `${n}.md`);
      const existed = fs.existsSync(p);
      fs.writeFileSync(p, `---\nname: ${n}\ndescription: ${String(a.description).replace(/\n/g, ' ')}\n---\n\n${a.steps}\n`);
      return `${existed ? 'updated' : 'saved'} skill ${n}`;
    },
  },
];

module.exports = { tools, list, slug };
