import { api } from './api.js';
import { el, ago } from './dom.js';

// Per-model usage versus caps, in the same dark card style as the graph.
export function mountUsage(root) {
  const title = el('h2', {}, 'Usage');
  const status = el('span', { class: 'muted' });
  const refreshBtn = el('button', { type: 'button', class: 'icon-btn', title: 'Refresh' }, '↻');
  const toolbar = el('div', { class: 'graph-toolbar' }, title, el('div', { class: 'graph-actions' }, status, refreshBtn));
  const body = el('div', { class: 'usage-body' });
  const card = el('div', { class: 'graph-card usage-card' }, toolbar, body);
  root.append(card);

  let timer = 0;
  const load = async () => {
    try {
      const data = await api.usage();
      render(body, data);
      const n = (data.models || []).length;
      status.textContent = n ? `${n} model${n === 1 ? '' : 's'}` : 'no usage yet';
      title.textContent = 'Usage';
    } catch (e) {
      body.replaceChildren(el('p', { class: 'graph-empty' }, `Could not load usage: ${e.message}`));
      status.textContent = '';
    }
  };
  refreshBtn.addEventListener('click', load);

  return {
    load() {
      load();
      if (timer) clearInterval(timer);
      timer = setInterval(load, 15000);
    },
  };
}

function render(root, data) {
  const models = data.models || [];
  const kids = [];
  if (data.note) kids.push(el('p', { class: 'usage-note muted' }, data.note));
  if (data.daily_cost_estimate_usd || data.daily_cost_limit_usd) {
    const used = num(data.daily_cost_estimate_usd);
    const cap = num(data.daily_cost_limit_usd);
    kids.push(el('div', { class: 'usage-cost' },
      el('span', {}, `Estimated cost today: $${used.toFixed(4)}`),
      cap ? el('span', { class: 'muted' }, ` / $${cap.toFixed(2)} cap`) : el('span', { class: 'muted' }, ' (no daily cost cap)'),
    ));
  }
  if (!models.length) {
    kids.push(el('p', { class: 'graph-empty', style: 'position:relative' }, 'No model usage recorded yet. Counts appear after Gemini calls, and daily totals survive a restart via x-ray memory.'));
    root.replaceChildren(...kids);
    return;
  }
  for (const m of models) kids.push(modelCard(m));
  const capped = data.capped || [];
  if (capped.length) {
    kids.push(el('h3', { class: 'usage-sub' }, 'Recently capped'));
    kids.push(el('ul', { class: 'usage-capped' }, ...capped.slice().reverse().slice(0, 20).map((c) =>
      el('li', {}, el('strong', {}, c.model || ''), ' ', c.limit || '', ' ', el('span', { class: 'muted' }, `${c.window || ''} · resets ${fmtTime(c.reset_at)} · ${ago(c.at)}`)))));
  }
  root.replaceChildren(...kids);
}

function modelCard(m) {
  const wins = m.windows || {};
  const bars = [];
  for (const [key, label] of [['minute', 'This minute'], ['hour', 'This hour'], ['day', 'Today']]) {
    const w = wins[key];
    if (!w) continue;
    bars.push(windowBlock(label, w, key));
  }
  const comps = (m.components || []).map((c) =>
    el('li', {}, el('strong', {}, c.component), ' ',
      el('span', { class: 'muted' }, `${c.requests || 0} req · ${fmtTok(c.tokens)} tok${c.voice_seconds ? ` · ${fmtVoice(c.voice_seconds)} voice` : ''}${c.errors ? ` · ${c.errors} err` : ''}`)));
  const cost = num(m.cost_estimate_usd_today);
  return el('section', { class: 'usage-model' },
    el('div', { class: 'usage-model-head' },
      el('h3', {}, m.model),
      cost ? el('span', { class: 'muted' }, `est. $${cost.toFixed(4)} today`) : null),
    ...bars,
    comps.length ? el('ul', { class: 'usage-comps' }, ...comps) : el('p', { class: 'muted' }, 'No component breakdown yet.'));
}

function windowBlock(label, w, key) {
  const limits = w.limits || {};
  const used = w.used || {};
  const rows = [];
  const pairs = limitPairs(key, limits, used, w);
  for (const p of pairs) rows.push(barRow(p.name, p.used, p.cap, p.unit));
  const reset = w.reset_at ? `resets ${fmtTime(w.reset_at)}` : '';
  const meta = [`${w.requests || 0} req`, `${fmtTok(w.tokens)} tok`];
  if (w.voice_seconds) meta.push(`${fmtVoice(w.voice_seconds)} voice`);
  if (w.errors) meta.push(`${w.errors} err`);
  if (w.latency_ms_avg) meta.push(`${w.latency_ms_avg} ms avg`);
  return el('div', { class: 'usage-window' },
    el('div', { class: 'usage-window-head' }, el('strong', {}, label), el('span', { class: 'muted' }, meta.join(' · ') + (reset ? ` · ${reset}` : ''))),
    ...rows);
}

function limitPairs(key, limits, used, w) {
  const out = [];
  const add = (lk, uk, name, unit) => {
    const cap = num(limits[lk]);
    if (!cap) return;
    out.push({ name, cap, used: num(used[uk] ?? used[lk]), unit });
  };
  if (key === 'minute') {
    add('rpm', 'rpm', 'Requests', 'req');
    add('tpm', 'tpm', 'Tokens', 'tok');
  } else if (key === 'hour') {
    add('rph', 'rph', 'Requests', 'req');
    add('tph', 'tph', 'Tokens', 'tok');
  } else if (key === 'day') {
    add('rpd', 'rpd', 'Requests', 'req');
    add('tpd', 'tpd', 'Tokens', 'tok');
    if (num(limits.vpd_sec) || num(limits.vpd_ms) || num(limits.vpd)) {
      let cap = num(limits.vpd_sec);
      let usedV = num(used.vpd_sec);
      let unit = 's';
      if (!cap && num(limits.vpd_ms)) {
        cap = num(limits.vpd_ms) / 1000;
        usedV = num(used.vpd_ms) / 1000;
      }
      if (!cap && num(limits.vpd)) {
        cap = num(limits.vpd) * 60;
        usedV = w.voice_seconds || 0;
      }
      if (!usedV) usedV = w.voice_seconds || 0;
      out.push({ name: 'Voice', cap, used: usedV, unit });
    }
  }
  return out;
}

function barRow(name, used, cap, unit) {
  const pct = cap > 0 ? Math.min(100, (used / cap) * 100) : 0;
  let kind = 'ok';
  if (pct >= 100) kind = 'full';
  else if (pct >= 80) kind = 'hot';
  const label = cap ? `${fmtNum(used)} / ${fmtNum(cap)} ${unit}` : `${fmtNum(used)} ${unit}`;
  return el('div', { class: 'usage-bar-row' },
    el('span', { class: 'usage-bar-label' }, name),
    el('div', { class: 'usage-bar', title: label },
      el('i', { class: kind, style: `width:${pct}%` })),
    el('span', { class: 'muted usage-bar-val' }, label));
}

function num(v) { const n = Number(v); return Number.isFinite(n) ? n : 0; }
function fmtTok(n) {
  n = num(n);
  if (n >= 1e6) return `${(n / 1e6).toFixed(2)}M`;
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
  return String(Math.round(n));
}
function fmtNum(n) {
  n = num(n);
  if (n >= 1e6) return `${(n / 1e6).toFixed(2)}M`;
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
  if (Math.abs(n - Math.round(n)) < 0.05) return String(Math.round(n));
  return n.toFixed(1);
}
function fmtVoice(sec) {
  sec = num(sec);
  if (sec >= 60) return `${(sec / 60).toFixed(1)} min`;
  return `${Math.round(sec)} s`;
}
function fmtTime(s) {
  if (!s) return '';
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return String(s);
  return d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
}
