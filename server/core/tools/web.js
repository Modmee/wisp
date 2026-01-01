'use strict';
// Web search and fetch. These connect out only when the agent calls them for the user. No key needed: search uses the
// DuckDuckGo HTML page. Requests carry a generic browser User-Agent and nothing that identifies this program or its user.
const { clip } = require('../util');

const UA = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36';

function decodeEntities(s) {
  return String(s)
    .replace(/&#x([0-9a-f]+);/gi, (_, h) => String.fromCodePoint(parseInt(h, 16)))
    .replace(/&#(\d+);/g, (_, d) => String.fromCodePoint(Number(d)))
    .replace(/&nbsp;/g, ' ').replace(/&amp;/g, '&').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&#39;|&apos;/g, "'");
}

function htmlToText(html) {
  let s = String(html);
  const title = (s.match(/<title[^>]*>([\s\S]*?)<\/title>/i) || [])[1] || '';
  s = s.replace(/<(script|style|noscript|svg|template|iframe)[\s\S]*?<\/\1>/gi, ' ')
    .replace(/<!--[\s\S]*?-->/g, ' ')
    .replace(/<(br|\/p|\/div|\/li|\/h[1-6]|\/tr|\/section|\/article|\/header|\/footer)\b[^>]*>/gi, '\n')
    .replace(/<li\b[^>]*>/gi, '\n- ')
    .replace(/<a\b[^>]*href="([^"#][^"]*)"[^>]*>([\s\S]*?)<\/a>/gi, (_, h, t) => `${t} (${h})`)
    .replace(/<[^>]+>/g, ' ');
  s = decodeEntities(s).replace(/[ \t\f\v\r]+/g, ' ').replace(/\n\s*\n\s*\n+/g, '\n\n').replace(/^ +| +$/gm, '').trim();
  return { title: decodeEntities(title).trim(), text: s };
}

async function search(query, count = 8) {
  const res = await fetch('https://html.duckduckgo.com/html/', {
    method: 'POST',
    headers: { 'user-agent': UA, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ q: query, kl: 'wt-wt' }).toString(),
    signal: AbortSignal.timeout(20000),
  });
  if (!res.ok) throw new Error(`search answered ${res.status}`);
  const html = await res.text();
  const out = [];
  const re = /<a[^>]+class="result__a"[^>]+href="([^"]+)"[^>]*>([\s\S]*?)<\/a>[\s\S]*?(?:<a[^>]+class="result__snippet"[^>]*>([\s\S]*?)<\/a>|<\/div>)/g;
  let m;
  while ((m = re.exec(html)) && out.length < count) {
    let url = decodeEntities(m[1]);
    const u = url.match(/[?&]uddg=([^&]+)/);
    if (u) url = decodeURIComponent(u[1]);
    if (/duckduckgo\.com\/y\.js/.test(url)) continue; // ads
    out.push({ title: htmlToText(m[2]).text, url, snippet: m[3] ? htmlToText(m[3]).text : '' });
  }
  return out;
}

const tools = [
  {
    name: 'web_search',
    description: 'Search the web. Returns titles, links and snippets. Use web_fetch to read a result.',
    parameters: { type: 'object', properties: { query: { type: 'string' }, count: { type: 'integer' } }, required: ['query'] },
    async run(a) {
      const rows = await search(String(a.query), Math.max(1, Math.min(15, Number(a.count) || 8)));
      if (!rows.length) return 'no results (the search page may have changed or blocked the request; try web_fetch on a known site, or the browser tool)';
      return rows.map((r, i) => `${i + 1}. ${r.title}\n   ${r.url}\n   ${r.snippet}`).join('\n');
    },
  },
  {
    name: 'web_fetch',
    description: 'Fetch a web page or text/JSON URL and return its readable text.',
    parameters: { type: 'object', properties: { url: { type: 'string' }, max_chars: { type: 'integer' } }, required: ['url'] },
    async run(a) {
      const url = String(a.url);
      if (!/^https?:\/\//i.test(url)) throw new Error('only http(s) URLs');
      const res = await fetch(url, { headers: { 'user-agent': UA, accept: 'text/html,application/json,text/plain,*/*' }, redirect: 'follow', signal: AbortSignal.timeout(30000) });
      const ct = res.headers.get('content-type') || '';
      const max = Math.max(1000, Math.min(200000, Number(a.max_chars) || 40000));
      if (!/text|json|xml|javascript/.test(ct) && ct) return `${res.status} ${url}\ncontent-type ${ct}: not text (${res.headers.get('content-length') || '?'} bytes). Download it with exec or the browser instead.`;
      const body = await res.text();
      if (/html/.test(ct) || /^\s*</.test(body)) {
        const { title, text } = htmlToText(body);
        return `${res.status} ${res.url}\n${title ? `# ${title}\n` : ''}${clip(text, max)}`;
      }
      return `${res.status} ${res.url}\n${clip(body, max)}`;
    },
  },
];

module.exports = { tools, htmlToText, search };
