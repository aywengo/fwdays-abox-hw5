import { test } from 'node:test';
import assert from 'node:assert/strict';
import { renderMarkdown } from './markdown.js';

function fakeDocument() {
  class TextNode {
    constructor(data) { this.data = String(data); this.nodeType = 3; }
    get textContent() { return this.data; }
    set textContent(v) { this.data = String(v); }
  }
  class El {
    constructor(tag) {
      this.tagName = String(tag).toUpperCase();
      this.nodeType = 1;
      this.attrs = {};
      this.childNodes = [];
      this.className = '';
      this.listeners = {};
    }
    setAttribute(k, v) { this.attrs[k] = String(v); }
    getAttribute(k) { return this.attrs[k]; }
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
    append(...nodes) {
      for (const n of nodes) {
        const child = typeof n === 'string' ? new TextNode(n) : n;
        this.childNodes.push(child);
      }
    }
    set textContent(v) { this.childNodes = [new TextNode(v)]; }
    get textContent() { return this.childNodes.map((c) => c.textContent).join(''); }
    click() { (this.listeners.click || []).forEach((fn) => fn({ preventDefault() {} })); }
  }
  return {
    createElement: (tag) => new El(tag),
    createTextNode: (s) => new TextNode(s),
  };
}

function html(node) {
  if (node.nodeType === 3) return escape(node.data);
  const tag = node.tagName.toLowerCase();
  const attrs = { ...node.attrs };
  if (node.className) attrs.class = node.className;
  const attr = Object.entries(attrs).map(([k, v]) => ` ${k}="${escape(v)}"`).join('');
  if (tag === 'br' || tag === 'hr') return `<${tag}${attr}>`;
  return `<${tag}${attr}>${node.childNodes.map(html).join('')}</${tag}>`;
}
function escape(s) {
  return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}
function md(src, extra = {}) {
  return html(renderMarkdown(src, { document: fakeDocument(), ...extra }));
}

test('headings, bold, italic, inline code', () => {
  const out = md('### Hello **world** and *italics* and `code`');
  assert.match(out, /<h3[^>]*>/);
  assert.match(out, /<strong>world<\/strong>/);
  assert.match(out, /<em>italics<\/em>/);
  assert.match(out, /<code>code<\/code>/);
  assert.doesNotMatch(out, /###/);
});

test('never interprets HTML as markup', () => {
  const out = md('Hello <script>alert(1)</script> and <b>x</b>');
  assert.match(out, /&lt;script&gt;/);
  assert.doesNotMatch(out, /<script>/);
  assert.doesNotMatch(out, /<b>/);
});

test('lists including nested 2-space indent and mixed bullets', () => {
  const src = `* one
* two
  - nested
  - also
+ three`;
  const out = md(src);
  assert.match(out, /<ul/);
  assert.match(out, /<li>one<\/li>/);
  assert.match(out, /<li>nested<\/li>/);
  assert.match(out, /<ul[^>]*>.*<ul/s);
});

test('ordered lists and 4-space nest', () => {
  const out = md('1. first\n2. second\n    1. child');
  assert.match(out, /<ol/);
  assert.match(out, /<li>first<\/li>/);
  assert.match(out, /<li>child<\/li>/);
});

test('fenced code block has language label and copy button', () => {
  const out = md('```js\nconst x = 1;\n```');
  assert.match(out, /class="md-code"/);
  assert.match(out, />js</);
  assert.match(out, /class="md-copy"/);
  assert.match(out, /<pre><code>const x = 1;<\/code><\/pre>/);
  assert.doesNotMatch(out, /```/);
});

test('blockquote, hr, table', () => {
  const src = `> a quote with **bold**

---

| Col A | Col B |
| ----- | ----- |
| 1     | 2     |`;
  const out = md(src);
  assert.match(out, /<blockquote>/);
  assert.match(out, /<strong>bold<\/strong>/);
  assert.match(out, /<hr>/);
  assert.match(out, /<th>Col A<\/th>/);
  assert.match(out, /<td>1<\/td>/);
});

test('http(s) links only, with rel and target', () => {
  const out = md('See [ok](https://example.com/a) and [bad](javascript:alert(1)) and [ftp](ftp://x)');
  assert.match(out, /<a href="https:\/\/example.com\/a" rel="noopener noreferrer" target="_blank">ok<\/a>/);
  assert.doesNotMatch(out, /href="javascript:/);
  assert.doesNotMatch(out, /href="ftp:/);
  assert.match(out, /\[bad\]\(javascript:alert\(1\)\)/);
  assert.match(out, /\[ftp\]/);
});

test('issue ids become chips and call onIssue', () => {
  const clicks = [];
  const out = md('See iss-2 and ISS-10 please.', {
    onIssue: (id) => clicks.push(id),
  });
  assert.match(out, /class="md-issue"/);
  assert.match(out, />iss-2</);
  const root = renderMarkdown('See iss-2 now.', {
    document: fakeDocument(),
    onIssue: (id) => clicks.push(id),
  });
  const btn = find(root, (n) => n.className === 'md-issue');
  assert.ok(btn);
  btn.click();
  assert.deepEqual(clicks, ['iss-2']);
});

test('backtick service names become chips when known', () => {
  const clicks = [];
  const root = renderMarkdown('Check `frontend` and `unknown`.', {
    document: fakeDocument(),
    services: ['frontend', 'api'],
    onService: (name) => clicks.push(name),
  });
  const htmlOut = html(root);
  assert.match(htmlOut, /class="md-service"/);
  assert.match(htmlOut, />frontend</);
  assert.match(htmlOut, /<code>unknown<\/code>/);
  const btn = find(root, (n) => n.className === 'md-service');
  btn.click();
  assert.deepEqual(clicks, ['frontend']);
});

test('escapes keep literal markers', () => {
  const out = md('This is \\*not italic\\* and \\`code\\`');
  assert.doesNotMatch(out, /<em>/);
  assert.doesNotMatch(out, /<code>/);
  assert.match(out, /\*not italic\*/);
});

function find(node, pred) {
  if (node.nodeType === 1 && pred(node)) return node;
  for (const c of node.childNodes || []) {
    const hit = find(c, pred);
    if (hit) return hit;
  }
  return null;
}
