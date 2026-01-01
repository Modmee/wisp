'use strict';
// Pages: HTML documents the agent makes (reports, dashboards, notes). Stored in <data>/pages and shown only on this
// computer at http://127.0.0.1:<port>/pages/<id> (same login as the chat).
const fs = require('fs');
const path = require('path');
const { rid, readJson, writeJson } = require('../util');

function index(P) { return readJson(path.join(P.pages, 'index.json'), {}); }

const tools = [
  {
    name: 'page_create',
    description: 'Create or update a local web page (full HTML document or a body fragment). Returns its local link. Pass id to update.',
    parameters: { type: 'object', properties: { title: { type: 'string' }, html: { type: 'string' }, id: { type: 'string' } }, required: ['title', 'html'] },
    async run(a, ctx) {
      const idx = index(ctx.P);
      const id = a.id && idx[a.id] ? a.id : 'p_' + rid(6);
      let html = String(a.html);
      if (!/<html[\s>]/i.test(html)) html = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>${String(a.title).replace(/</g, '&lt;')}</title></head><body>${html}</body></html>`;
      fs.writeFileSync(path.join(ctx.P.pages, `${id}.html`), html);
      idx[id] = { title: String(a.title).slice(0, 200), updated: new Date().toISOString() };
      writeJson(path.join(ctx.P.pages, 'index.json'), idx);
      return `page ${id} saved: ${ctx.baseUrl}/pages/${id}`;
    },
  },
  {
    name: 'page_list',
    description: 'List local pages.',
    parameters: { type: 'object', properties: {} },
    async run(a, ctx) {
      const idx = index(ctx.P);
      const ids = Object.keys(idx);
      return ids.length ? ids.map((id) => `- ${id} "${idx[id].title}" ${ctx.baseUrl}/pages/${id}`).join('\n') : 'no pages';
    },
  },
  {
    name: 'page_delete',
    description: 'Delete a local page by id.',
    parameters: { type: 'object', properties: { id: { type: 'string' } }, required: ['id'] },
    async run(a, ctx) {
      const idx = index(ctx.P);
      if (!idx[a.id]) return `no page ${a.id}`;
      delete idx[a.id];
      writeJson(path.join(ctx.P.pages, 'index.json'), idx);
      try { fs.unlinkSync(path.join(ctx.P.pages, `${a.id}.html`)); } catch { /* gone */ }
      return `deleted ${a.id}`;
    },
  },
];

module.exports = { tools, index };
