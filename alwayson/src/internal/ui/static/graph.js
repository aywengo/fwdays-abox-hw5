import { api } from './api.js';
import { el, svg } from './dom.js';

// Chord-style service graph and a treemap, matching the dark card + coloured
// dots used in the product mock: grey noise, orange signal, red issue.
export const KIND = {
  issue:  { fill: '#ef4444', r: 8, label: 'issue' },
  signal: { fill: '#f59e0b', r: 7, label: 'signal' },
  noise:  { fill: '#6b7280', r: 4, label: 'noise' },
};

export function kindOf(n) {
  if (n.severity === 'critical') return 'issue';
  if (n.severity === 'warning' || n.severity === 'info' || n.open_issues > 0 || (n.event_count || 0) > 0) return 'signal';
  return 'noise';
}

export function radiusOf(n) {
  const base = KIND[kindOf(n)].r;
  const tier = n.tier;
  const bump = (tier === 0 || tier === 1) ? 2 : 0;
  return base + bump;
}

// Case-insensitive substring, then fuzzy (characters in order) over name,
// namespace, team, domain and qn. Higher is a better match; 0 is none.
export function matchScore(n, query) {
  const q = String(query || '').trim().toLowerCase();
  if (!q) return 1;
  const fields = [n.id, n.name, n.qn, n.namespace, n.team, n.domain]
    .filter(Boolean)
    .map((s) => String(s).toLowerCase());
  let best = 0;
  for (const f of fields) {
    if (f === q) best = Math.max(best, 3);
    else if (f.includes(q)) best = Math.max(best, 2);
    else if (fuzzyHas(f, q)) best = Math.max(best, 1);
  }
  return best;
}

function fuzzyHas(hay, needle) {
  let j = 0;
  for (let i = 0; i < hay.length && j < needle.length; i++) {
    if (hay[i] === needle[j]) j++;
  }
  return j === needle.length;
}

function isTypingTarget(node, search) {
  if (!node || node === search) return false;
  const tag = node.tagName;
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
  return !!node.isContentEditable;
}

export function mountGraph(root, { onService, onHash }) {
  const title = el('h2', {}, 'Service graph');
  const search = el('input', {
    type: 'search',
    class: 'graph-search',
    placeholder: 'Search services…',
    'aria-label': 'Filter services',
    autocomplete: 'off',
    spellcheck: 'false',
  });
  const hopBtn = el('button', {
    type: 'button',
    class: 'graph-hop',
    title: 'Also highlight services one hop from a match',
    'aria-pressed': 'false',
  }, '1-hop');
  const refreshBtn = iconButton('Refresh catalog', refreshIcon(), () => load(true));
  refreshBtn.classList.add('icon-btn');
  const graphBtn = el('button', { type: 'button', class: 'active' }, 'Graph');
  const treeBtn = el('button', { type: 'button' }, 'Treemap');
  const seg = el('div', { class: 'seg', role: 'tablist', 'aria-label': 'Graph view' }, graphBtn, treeBtn);
  const toolbar = el('div', { class: 'graph-toolbar' }, title, el('div', { class: 'graph-actions' }, search, hopBtn, refreshBtn, seg));
  const stage = el('div', { class: 'graph-stage' });
  const view = svg('svg', { viewBox: '0 0 1000 1000', preserveAspectRatio: 'xMidYMid meet', role: 'img', 'aria-label': 'Service graph' });
  const tip = el('div', { class: 'graph-tip hidden' });
  const empty = el('p', { class: 'graph-empty hidden' });
  stage.append(view, tip, empty);

  const kindsOn = { issue: true, signal: true, noise: true };
  const legendBtns = {};
  const legend = el('div', { class: 'graph-legend' },
    ...['issue', 'signal', 'noise'].map((k) => {
      const btn = el('button', {
        type: 'button',
        class: 'legend-item',
        'aria-pressed': 'true',
        title: `Show or hide ${KIND[k].label} services`,
      }, el('i', { class: k }), KIND[k].label);
      btn.addEventListener('click', () => {
        kindsOn[k] = !kindsOn[k];
        syncLegend();
        applyFilter();
      });
      legendBtns[k] = btn;
      return btn;
    }));
  const card = el('div', { class: 'graph-card' }, toolbar, stage, legend);
  root.append(card);

  let mode = 'graph';
  let nodes = [];
  let edges = [];
  let selected = '';
  let hover = '';
  let query = '';
  let neighbors = false;
  let debounceTimer = 0;

  graphBtn.addEventListener('click', () => setMode('graph'));
  treeBtn.addEventListener('click', () => setMode('treemap'));
  hopBtn.addEventListener('click', () => {
    neighbors = !neighbors;
    syncHop();
    applyFilter();
  });
  search.addEventListener('input', () => {
    query = search.value;
    clearTimeout(debounceTimer);
    debounceTimer = setTimeout(() => applyFilter(), 120);
  });
  search.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      openFirstMatch();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      clearQuery();
      search.blur();
    }
  });

  function setMode(next) {
    mode = next;
    graphBtn.classList.toggle('active', mode === 'graph');
    treeBtn.classList.toggle('active', mode === 'treemap');
    graphBtn.setAttribute('aria-selected', mode === 'graph' ? 'true' : 'false');
    treeBtn.setAttribute('aria-selected', mode === 'treemap' ? 'true' : 'false');
    draw();
  }

  function filterActive() {
    return query.trim() !== '' || !kindsOn.issue || !kindsOn.signal || !kindsOn.noise;
  }

  function filterState() {
    const active = filterActive();
    const match = new Set();
    const neighbor = new Set();
    if (!active) return { active: false, match, neighbor };
    const q = query.trim();
    for (const n of nodes) {
      if (kindsOn[kindOf(n)] && matchScore(n, q) > 0) match.add(n.id);
    }
    if (neighbors) {
      for (const e of edges) {
        if (match.has(e.s.id) && !match.has(e.t.id)) neighbor.add(e.t.id);
        if (match.has(e.t.id) && !match.has(e.s.id)) neighbor.add(e.s.id);
      }
    }
    return { active, match, neighbor };
  }

  function roleOf(id, st) {
    if (!st.active) return 'all';
    if (st.match.has(id)) return 'match';
    if (st.neighbor.has(id)) return 'neighbor';
    return 'dim';
  }

  function counted(list) {
    const inner = list.filter((n) => !n.external);
    return inner.length ? inner : list;
  }

  function updateTitle(st) {
    const pool = counted(nodes);
    const total = pool.length;
    if (!st || !st.active) {
      title.textContent = total ? `Service graph (${total})` : 'Service graph';
      return;
    }
    const n = pool.filter((node) => st.match.has(node.id)).length;
    title.textContent = `Service graph (${n}/${total})`;
  }

  function rankedMatches(st) {
    const q = query.trim();
    return counted(nodes)
      .filter((n) => st.match.has(n.id))
      .sort((a, b) => matchScore(b, q) - matchScore(a, q) || a.id.localeCompare(b.id));
  }

  function openFirstMatch() {
    const first = rankedMatches(filterState())[0];
    if (!first) return;
    selected = first.id;
    draw();
    onService(first.id);
  }

  function clearQuery() {
    if (!query) return;
    query = '';
    search.value = '';
    applyFilter();
  }

  function hashQuery() {
    const p = new URLSearchParams();
    if (query.trim()) p.set('q', query.trim());
    if (neighbors) p.set('nb', '1');
    const kinds = ['issue', 'signal', 'noise'].filter((k) => kindsOn[k]);
    if (kinds.length < 3) p.set('k', kinds.join(','));
    return p.toString();
  }

  function applyHash(qs) {
    const p = new URLSearchParams(qs || '');
    query = p.get('q') || '';
    neighbors = p.get('nb') === '1' || p.get('nb') === 'true';
    const k = p.get('k');
    if (k) {
      const set = new Set(k.split(',').map((s) => s.trim()).filter(Boolean));
      kindsOn.issue = set.has('issue');
      kindsOn.signal = set.has('signal');
      kindsOn.noise = set.has('noise');
    } else {
      kindsOn.issue = kindsOn.signal = kindsOn.noise = true;
    }
    search.value = query;
    syncHop();
    syncLegend();
    applyFilter({ silent: true });
  }

  function syncHop() {
    hopBtn.classList.toggle('on', neighbors);
    hopBtn.setAttribute('aria-pressed', neighbors ? 'true' : 'false');
  }

  function syncLegend() {
    for (const k of ['issue', 'signal', 'noise']) {
      const btn = legendBtns[k];
      btn.classList.toggle('off', !kindsOn[k]);
      btn.setAttribute('aria-pressed', kindsOn[k] ? 'true' : 'false');
    }
  }

  function applyFilter(opts = {}) {
    const st = filterState();
    updateTitle(st);
    draw();
    if (!opts.silent) onHash?.(hashQuery());
  }

  async function load(force = false) {
    refreshBtn.disabled = true;
    let data;
    try {
      data = await api.graph(force ? { refresh: true } : {});
    } catch (e) {
      nodes = [];
      edges = [];
      title.textContent = 'Service graph';
      showEmpty(`Could not load the graph: ${e.message}`);
      refreshBtn.disabled = false;
      return;
    }
    refreshBtn.disabled = false;
    nodes = (data.nodes || []).slice().sort((a, b) => a.id.localeCompare(b.id));
    const byId = new Map(nodes.map((n) => [n.id, n]));
    edges = (data.edges || []).map((e) => ({ s: byId.get(e.source), t: byId.get(e.target) })).filter((e) => e.s && e.t);
    if (!nodes.length) {
      updateTitle();
      showEmpty(emptyMessage(data.note));
      return;
    }
    empty.classList.add('hidden');
    empty.textContent = data.note || '';
    applyFilter({ silent: true });
  }

  function showEmpty(msg) {
    empty.classList.remove('hidden');
    empty.textContent = msg;
    view.replaceChildren();
  }

  function draw() {
    if (!nodes.length) return;
    if (mode === 'treemap') drawTreemap();
    else drawChord();
  }

  function drawChord() {
    const cx = 500;
    const cy = 500;
    const R = 400;
    const n = nodes.length;
    const st = filterState();
    nodes.forEach((node, i) => {
      const a = -Math.PI / 2 + (i / n) * Math.PI * 2;
      node.x = cx + R * Math.cos(a);
      node.y = cy + R * Math.sin(a);
    });
    const lineNodes = edges.map((e, i) => {
      const mid = { x: (e.s.x + e.t.x) / 2, y: (e.s.y + e.t.y) / 2 };
      const c = { x: mid.x + (cx - mid.x) * 0.75, y: mid.y + (cy - mid.y) * 0.75 };
      const rs = roleOf(e.s.id, st);
      const rt = roleOf(e.t.id, st);
      const dim = st.active && (rs === 'dim' || rt === 'dim');
      const hot = hover && (e.s.id === hover || e.t.id === hover) && !dim;
      return svg('path', {
        class: `edge${hot ? ' hot' : ''}${dim ? ' dim' : ''}`,
        d: `M ${e.s.x} ${e.s.y} Q ${c.x} ${c.y} ${e.t.x} ${e.t.y}`,
        'data-i': String(i),
      });
    });
    const dots = nodes.map((node) => {
      const k = kindOf(node);
      const role = roleOf(node.id, st);
      let r = radiusOf(node);
      if (role === 'match') r += 4;
      else if (role === 'neighbor') r += 2;
      const g = svg('g', {
        class: `node ${k}${node.external ? ' external' : ''}${node.id === selected ? ' selected' : ''}${node.id === hover ? ' hot' : ''} ${role}`,
        transform: `translate(${node.x},${node.y})`,
        onpointerenter: (ev) => onHover(node, ev),
        onpointermove: (ev) => moveTip(ev, node),
        onpointerleave: () => onLeave(),
        onclick: () => { selected = node.id; draw(); onService(node.id); },
      },
      svg('title', {}, tipText(node)),
      svg('circle', { r, fill: KIND[k].fill }),
      nodeLabel(node, r, role, cx));
      return g;
    });
    view.replaceChildren(...lineNodes, ...dots);
    updateTitle(st);
  }

  function drawTreemap() {
    const st = filterState();
    const groups = new Map();
    for (const node of nodes) {
      if (node.external) continue;
      const key = node.namespace || node.domain || 'other';
      if (!groups.has(key)) groups.set(key, []);
      groups.get(key).push(node);
    }
    const items = [...groups.entries()].map(([name, kids]) => ({
      name,
      size: kids.reduce((s, n) => s + Math.max(1, n.event_count || 0), 0),
      children: kids.map((n) => ({ ...n, name: n.id, size: Math.max(1, n.event_count || 0) })),
    })).sort((a, b) => b.size - a.size || a.name.localeCompare(b.name));

    const pad = 16;
    const laid = sliceDice(items, pad, pad, 1000 - pad * 2, 1000 - pad * 2, false);
    const parts = [];
    for (const g of laid.groups) {
      parts.push(svg('rect', { class: 'tm-group', x: g.x, y: g.y, width: g.w, height: g.h, rx: 10 }));
      if (g.h > 22 && g.w > 40) {
        parts.push(svg('text', { class: 'tm-group-label', x: g.x + 8, y: g.y + 16 }, g.name));
      }
    }
    for (const leaf of laid.leaves) {
      const k = kindOf(leaf);
      const role = roleOf(leaf.id, st);
      const showLabel = (role === 'match' || role === 'neighbor' || (!st.active && leaf.w > 48 && leaf.h > 22)) && leaf.w > 36 && leaf.h > 16;
      const rect = svg('g', {
        class: `tm-leaf ${k}${leaf.id === selected ? ' selected' : ''} ${role}`,
        onpointerenter: (ev) => onHover(leaf, ev),
        onpointermove: (ev) => moveTip(ev, leaf),
        onpointerleave: () => onLeave(),
        onclick: () => { selected = leaf.id; draw(); onService(leaf.id); },
      },
      svg('title', {}, tipText(leaf)),
      svg('rect', { x: leaf.x + 2, y: leaf.y + 2, width: Math.max(0, leaf.w - 4), height: Math.max(0, leaf.h - 4), rx: 6, fill: KIND[k].fill, 'fill-opacity': role === 'dim' ? 0.35 : 0.85 }),
      showLabel ? svg('text', { class: 'tm-label', x: leaf.x + 8, y: leaf.y + 16 }, leaf.id) : null);
      parts.push(rect);
    }
    view.replaceChildren(...parts);
    updateTitle(st);
  }

  function onHover(node, ev) {
    hover = node.id;
    if (mode === 'graph') drawChord();
    showTip(ev, node);
  }
  function onLeave() {
    hover = '';
    tip.classList.add('hidden');
    if (mode === 'graph') drawChord();
  }
  function showTip(ev, node) {
    tip.textContent = tipText(node);
    tip.classList.remove('hidden');
    moveTip(ev, node);
  }
  function moveTip(ev) {
    const box = stage.getBoundingClientRect();
    tip.style.left = `${Math.min(box.width - 12, ev.clientX - box.left + 12)}px`;
    tip.style.top = `${Math.max(8, ev.clientY - box.top - 28)}px`;
  }

  function onKey(e) {
    if (!root.classList.contains('active')) return;
    if (e.key === '/' && !e.metaKey && !e.ctrlKey && !e.altKey) {
      if (isTypingTarget(e.target, search)) return;
      e.preventDefault();
      search.focus();
      search.select();
      return;
    }
    if (e.key === 'Escape' && !isTypingTarget(e.target, search)) {
      if (query) {
        e.preventDefault();
        clearQuery();
      }
    }
  }
  document.addEventListener('keydown', onKey);

  load();
  setInterval(() => { if (root.classList.contains('active')) load(); }, 30000);
  return {
    load,
    select: (id) => { selected = id; draw(); },
    hashQuery,
    applyHash,
    focusSearch: () => search.focus(),
  };
}

function nodeLabel(node, r, role, cx) {
  if (role !== 'match' && role !== 'neighbor') return null;
  const dx = node.x - cx;
  const dy = node.y - 500;
  const len = Math.hypot(dx, dy) || 1;
  const off = r + 10;
  const x = (dx / len) * off;
  const y = (dy / len) * off;
  const anchor = node.x >= cx ? 'start' : 'end';
  return svg('text', {
    class: `node-label ${role}`,
    x,
    y,
    'text-anchor': anchor,
    'dominant-baseline': 'middle',
  }, node.id);
}

function emptyMessage(note) {
  const n = (note || '').trim();
  if (/x-ray/i.test(n) && /fail|not configured|unreachable/i.test(n)) {
    return n.includes('returned cached') ? n : `x-ray unreachable. ${n}`.trim();
  }
  if (n) return n;
  return 'The service catalog is empty.';
}

function tipText(n) {
  const bits = [n.id];
  if (n.tier !== undefined && n.tier !== null) bits.push(`tier ${n.tier}`);
  if (n.open_issues) bits.push(`${n.open_issues} open issue(s)`);
  if (n.event_count) bits.push(`${n.event_count} event(s)`);
  if (n.severity) bits.push(n.severity);
  if (n.team) bits.push(n.team);
  if (n.namespace) bits.push(n.namespace);
  return bits.join(' · ');
}

function iconButton(label, icon, onClick) {
  return el('button', { type: 'button', class: 'icon-btn', title: label, 'aria-label': label, onclick: onClick }, icon);
}

function refreshIcon() {
  return svg('svg', { viewBox: '0 0 24 24', fill: 'none', 'aria-hidden': 'true' },
    svg('path', {
      d: 'M4 4v6h6M20 20v-6h-6M5.2 16.5A7.5 7.5 0 0 0 19 14M18.8 7.5A7.5 7.5 0 0 0 5 10',
      stroke: 'currentColor', 'stroke-width': '1.8', 'stroke-linecap': 'round', 'stroke-linejoin': 'round',
    }));
}

// Nested slice-and-dice treemap. Groups get a header strip; leaves fill the rest.
function sliceDice(items, x, y, w, h, vertical) {
  const groups = [];
  const leaves = [];
  const total = items.reduce((s, i) => s + i.size, 0) || 1;
  let offset = 0;
  for (const it of items) {
    const frac = it.size / total;
    let bx = x, by = y, bw = w, bh = h;
    if (vertical) {
      bh = frac * h;
      by = y + offset;
      offset += bh;
    } else {
      bw = frac * w;
      bx = x + offset;
      offset += bw;
    }
    if (it.children) {
      groups.push({ name: it.name, x: bx, y: by, w: bw, h: bh });
      const head = 20;
      const inner = sliceDice(it.children, bx, by + head, bw, Math.max(0, bh - head), !vertical);
      for (const leaf of inner.leaves) leaves.push(leaf);
    } else {
      leaves.push({ ...it, x: bx, y: by, w: bw, h: bh });
    }
  }
  return { groups, leaves };
}
