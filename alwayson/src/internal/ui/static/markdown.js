// Small, dependency-free Markdown renderer. It builds real DOM nodes
// (never innerHTML) so the page CSP can stay at default-src 'self'.

const ISSUE_RE = /\biss-[a-z0-9-]+\b/i;
const HTTP_RE = /^https?:\/\//i;

/**
 * Render Markdown text into a <div class="md">.
 * opts.services: Set or array of known service names (backtick names become chips).
 * opts.onIssue(id), opts.onService(name): click handlers.
 * opts.document: a DOM document (defaults to the global document).
 */
export function renderMarkdown(src, opts = {}) {
  const d = opts.document || (typeof document !== 'undefined' ? document : null);
  if (!d) throw new Error('renderMarkdown requires a document');
  const h = factory(d);
  const services = serviceIndex(opts.services);
  const ctx = { h, services, onIssue: opts.onIssue, onService: opts.onService };
  const root = h.el('div', { class: 'md' });
  for (const block of parseBlocks(String(src ?? ''))) {
    root.append(renderBlock(block, ctx));
  }
  if (!root.childNodes.length) root.append(h.el('p'));
  return root;
}

function factory(d) {
  return {
    el(tag, attrs = {}, ...kids) {
      const n = d.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) {
        if (v === undefined || v === null || v === false) continue;
        if (k === 'class') n.className = v;
        else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2), v);
        else n.setAttribute(k, v === true ? '' : String(v));
      }
      for (const c of kids.flat()) {
        if (c === undefined || c === null || c === false) continue;
        n.append(typeof c === 'string' ? d.createTextNode(c) : c);
      }
      return n;
    },
    text(s) { return d.createTextNode(s); },
  };
}

function serviceIndex(list) {
  const exact = new Map();
  if (!list) return exact;
  const items = list instanceof Set ? [...list] : list;
  for (const name of items) {
    if (!name) continue;
    const s = String(name);
    exact.set(s, s);
    exact.set(s.toLowerCase(), s);
  }
  return exact;
}

function parseBlocks(src) {
  const lines = src.replace(/\r\n/g, '\n').split('\n');
  const blocks = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (/^\s*$/.test(line)) { i++; continue; }

    const fence = line.match(/^(`{3,})(.*)$/);
    if (fence) {
      const mark = fence[1];
      const lang = fence[2].trim();
      const body = [];
      i++;
      while (i < lines.length && !lines[i].startsWith(mark)) {
        body.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      blocks.push({ type: 'code', lang, text: body.join('\n') });
      continue;
    }

    const heading = line.match(/^(#{1,4})\s+(.+?)\s*#*\s*$/);
    if (heading) {
      blocks.push({ type: 'h', level: heading[1].length, text: heading[2] });
      i++;
      continue;
    }

    if (/^\s*([-*_])\s*\1\s*\1[\s-*_]*$/.test(line)) {
      blocks.push({ type: 'hr' });
      i++;
      continue;
    }

    if (/^>\s?/.test(line)) {
      const quoted = [];
      while (i < lines.length && (/^>\s?/.test(lines[i]) || (/^\s*$/.test(lines[i]) && i + 1 < lines.length && /^>\s?/.test(lines[i + 1])))) {
        quoted.push(lines[i].replace(/^>\s?/, ''));
        i++;
      }
      blocks.push({ type: 'quote', children: parseBlocks(quoted.join('\n')) });
      continue;
    }

    if (isTableHeader(lines, i)) {
      const { table, next } = parseTable(lines, i);
      blocks.push(table);
      i = next;
      continue;
    }

    if (listItem(line)) {
      const { list, next } = parseList(lines, i, indentOf(line));
      blocks.push(list);
      i = next;
      continue;
    }

    const para = [line];
    i++;
    while (i < lines.length && !isBlank(lines[i]) && !isBlockStart(lines, i)) {
      para.push(lines[i]);
      i++;
    }
    blocks.push({ type: 'p', text: para.join('\n') });
  }
  return blocks;
}

function isBlank(line) { return /^\s*$/.test(line); }

function isBlockStart(lines, i) {
  const line = lines[i];
  if (/^(`{3,})/.test(line)) return true;
  if (/^#{1,4}\s+/.test(line)) return true;
  if (/^\s*([-*_])\s*\1\s*\1[\s-*_]*$/.test(line)) return true;
  if (/^>\s?/.test(line)) return true;
  if (listItem(line)) return true;
  if (isTableHeader(lines, i)) return true;
  return false;
}

function indentOf(line) {
  const m = line.match(/^( *)/);
  return m ? m[1].length : 0;
}

function listItem(line) {
  const m = line.match(/^( *)([-*+]|\d+\.)\s+(.*)$/);
  if (!m) return null;
  return { indent: m[1].length, bullet: m[2], ordered: /^\d+\./.test(m[2]), text: m[3] };
}

function parseList(lines, start, baseIndent) {
  const first = listItem(lines[start]);
  const ordered = first.ordered;
  const items = [];
  let i = start;
  while (i < lines.length) {
    if (isBlank(lines[i])) {
      if (i + 1 < lines.length && (listItem(lines[i + 1]) || indentOf(lines[i + 1]) > baseIndent)) {
        i++;
        continue;
      }
      break;
    }
    const item = listItem(lines[i]);
    if (item && item.indent < baseIndent) break;
    if (item && item.indent <= baseIndent + 1) {
      const chunks = [item.text];
      i++;
      while (i < lines.length) {
        if (isBlank(lines[i])) break;
        const next = listItem(lines[i]);
        if (next) break;
        if (indentOf(lines[i]) > item.indent) {
          chunks.push(lines[i].trim());
          i++;
          continue;
        }
        break;
      }
      let children = [];
      if (i < lines.length && (listItem(lines[i]) || isBlank(lines[i]))) {
        const peek = isBlank(lines[i]) && i + 1 < lines.length ? listItem(lines[i + 1]) : listItem(lines[i]);
        if (peek && peek.indent >= item.indent + 2) {
          const from = isBlank(lines[i]) ? i + 1 : i;
          const nested = parseList(lines, from, peek.indent);
          children = [nested.list];
          i = nested.next;
        }
      }
      items.push({ text: chunks.join('\n'), children });
      continue;
    }
    if (item && item.indent >= baseIndent + 2 && items.length) {
      const nested = parseList(lines, i, item.indent);
      const last = items[items.length - 1];
      last.children = (last.children || []).concat(nested.list);
      i = nested.next;
      continue;
    }
    break;
  }
  return { list: { type: 'list', ordered, items }, next: i };
}

function isTableHeader(lines, i) {
  if (!/\|/.test(lines[i] || '')) return false;
  const sep = lines[i + 1];
  if (!sep) return false;
  return /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)+\|?\s*$/.test(sep);
}

function splitRow(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|')) s = s.slice(0, -1);
  return s.split('|').map((c) => c.trim());
}

function parseTable(lines, i) {
  const header = splitRow(lines[i]);
  i += 2;
  const rows = [];
  while (i < lines.length && /\|/.test(lines[i]) && !isBlank(lines[i])) {
    rows.push(splitRow(lines[i]));
    i++;
  }
  return { table: { type: 'table', header, rows }, next: i };
}

function renderBlock(block, ctx) {
  const { h } = ctx;
  switch (block.type) {
    case 'h':
      return h.el('h' + block.level, {}, ...parseInlines(block.text, ctx));
    case 'p':
      return h.el('p', {}, ...parseInlines(joinPara(block.text), ctx));
    case 'hr':
      return h.el('hr');
    case 'quote': {
      const q = h.el('blockquote');
      for (const c of block.children) q.append(renderBlock(c, ctx));
      return q;
    }
    case 'code':
      return renderCode(block, ctx);
    case 'list': {
      const list = h.el(block.ordered ? 'ol' : 'ul');
      for (const item of block.items) {
        const li = h.el('li', {}, ...parseInlines(item.text, ctx));
        for (const child of item.children || []) li.append(renderBlock(child, ctx));
        list.append(li);
      }
      return list;
    }
    case 'table': {
      const thead = h.el('thead', {}, h.el('tr', {}, ...block.header.map((c) => h.el('th', {}, ...parseInlines(c, ctx)))));
      const tbody = h.el('tbody');
      for (const row of block.rows) {
        tbody.append(h.el('tr', {}, ...row.map((c) => h.el('td', {}, ...parseInlines(c, ctx)))));
      }
      return h.el('table', {}, thead, tbody);
    }
    default:
      return h.el('p', {}, ...parseInlines(String(block.text || ''), ctx));
  }
}

function joinPara(text) {
  return text.split('\n').map((l, i, a) => (l.endsWith('  ') && i < a.length - 1 ? l.slice(0, -2) + '\n' : l)).join(' ').replace(/ \n /g, '\n');
}

function renderCode(block, ctx) {
  const { h } = ctx;
  const lang = (block.lang || '').trim();
  const pre = h.el('pre', {}, h.el('code', {}, block.text));
  const copy = h.el('button', { type: 'button', class: 'md-copy', title: 'Copy code', 'aria-label': 'Copy code' }, 'Copy');
  copy.addEventListener('click', async (e) => {
    e.preventDefault();
    try {
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(block.text);
      } else if (typeof document !== 'undefined') {
        const ta = document.createElement('textarea');
        ta.value = block.text;
        document.body.append(ta);
        ta.select();
        document.execCommand('copy');
        ta.remove();
      }
      copy.textContent = 'Copied';
      setTimeout(() => { copy.textContent = 'Copy'; }, 1200);
    } catch {
      copy.textContent = 'Copy failed';
      setTimeout(() => { copy.textContent = 'Copy'; }, 1200);
    }
  });
  const bar = h.el('div', { class: 'md-code-bar' }, h.el('span', { class: 'md-code-lang' }, lang || 'code'), copy);
  return h.el('div', { class: 'md-code' }, bar, pre);
}

function parseInlines(text, ctx) {
  const { h } = ctx;
  const out = [];
  let i = 0;
  let buf = '';
  const flush = () => {
    if (!buf) return;
    out.push(...linkifyIssues(buf, ctx));
    buf = '';
  };
  const push = (n) => { flush(); if (n) out.push(n); };

  while (i < text.length) {
    if (text[i] === '\n') {
      push(h.el('br'));
      i++;
      continue;
    }
    if (text[i] === '\\' && i + 1 < text.length) {
      buf += text[i + 1];
      i += 2;
      continue;
    }
    if (text[i] === '`') {
      const end = text.indexOf('`', i + 1);
      if (end > i) {
        const code = text.slice(i + 1, end);
        const svc = ctx.services.get(code) || ctx.services.get(code.toLowerCase());
        if (svc && ctx.onService) {
          push(h.el('button', {
            type: 'button',
            class: 'md-service',
            title: `Open service ${svc}`,
            onclick: (e) => { e.preventDefault(); ctx.onService(svc); },
          }, code));
        } else {
          push(h.el('code', {}, code));
        }
        i = end + 1;
        continue;
      }
    }
    if (text[i] === '[') {
      const link = takeLink(text, i);
      if (link) {
        const kids = parseInlines(link.label, ctx);
        if (HTTP_RE.test(link.href)) {
          push(h.el('a', { href: link.href, rel: 'noopener noreferrer', target: '_blank' }, ...kids));
        } else {
          buf += '[' + link.label + '](' + link.href + ')';
        }
        i = link.end;
        continue;
      }
    }
    const bold = takeWrapped(text, i, '**') || takeWrapped(text, i, '__');
    if (bold) {
      push(h.el('strong', {}, ...parseInlines(bold.inner, ctx)));
      i = bold.end;
      continue;
    }
    const em = (text[i] === '*' || text[i] === '_') ? takeWrapped(text, i, text[i]) : null;
    if (em) {
      push(h.el('em', {}, ...parseInlines(em.inner, ctx)));
      i = em.end;
      continue;
    }
    buf += text[i];
    i++;
  }
  flush();
  return out;
}

function takeWrapped(text, i, mark) {
  if (!text.startsWith(mark, i)) return null;
  if (mark.length === 1 && (text[i + 1] === ' ' || text[i + 1] === mark)) return null;
  const end = text.indexOf(mark, i + mark.length);
  if (end <= i + mark.length) return null;
  const inner = text.slice(i + mark.length, end);
  if (!inner.trim()) return null;
  if (mark.length === 1 && /\s$/.test(inner)) return null;
  return { inner, end: end + mark.length };
}

function takeLink(text, i) {
  if (text[i] !== '[') return null;
  const close = text.indexOf(']', i + 1);
  if (close < 0 || text[close + 1] !== '(') return null;
  const endParen = text.indexOf(')', close + 2);
  if (endParen < 0) return null;
  const label = text.slice(i + 1, close);
  const href = text.slice(close + 2, endParen).trim();
  return { label, href, end: endParen + 1 };
}

function linkifyIssues(text, ctx) {
  const { h } = ctx;
  const nodes = [];
  const re = new RegExp(ISSUE_RE.source, 'gi');
  let last = 0;
  let m;
  while ((m = re.exec(text))) {
    if (m.index > last) nodes.push(h.text(text.slice(last, m.index)));
    const id = m[0];
    if (ctx.onIssue) {
      nodes.push(h.el('button', {
        type: 'button',
        class: 'md-issue',
        title: `Open issue ${id}`,
        onclick: (e) => { e.preventDefault(); ctx.onIssue(id); },
      }, id));
    } else {
      nodes.push(h.text(id));
    }
    last = m.index + id.length;
  }
  if (last < text.length) nodes.push(h.text(text.slice(last)));
  if (!nodes.length) nodes.push(h.text(text));
  return nodes;
}
