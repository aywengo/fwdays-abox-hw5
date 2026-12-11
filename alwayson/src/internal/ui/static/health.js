import { api } from './api.js';
import { el, ago } from './dom.js';

function issueTime(i) {
  return i.last_seen || i.updated || i.closed_at || i.first_seen || i.opened || '';
}

function countBySeverity(issues) {
  const c = { critical: 0, warning: 0, info: 0, other: 0 };
  for (const i of issues) {
    const s = String(i.severity || '').toLowerCase();
    if (s in c) c[s]++;
    else c.other++;
  }
  return c;
}

function countLabel(counts) {
  const parts = [];
  if (counts.critical) parts.push(`${counts.critical} critical`);
  if (counts.warning) parts.push(`${counts.warning} warning`);
  if (counts.info) parts.push(`${counts.info} info`);
  if (counts.other) parts.push(`${counts.other} other`);
  if (!parts.length) return '0 open';
  return `${parts.join(', ')} open`;
}

function groupOpen(issues) {
  const byWs = new Map();
  for (const i of issues) {
    const ws = i.workspace || '';
    if (!byWs.has(ws)) byWs.set(ws, []);
    byWs.get(ws).push(i);
  }
  return byWs;
}

function openFor(byWs, workspace) {
  if (byWs.has(workspace)) return byWs.get(workspace);
  // fall back to all open issues when the workspace key is missing
  if (!workspace) return [...byWs.values()].flat();
  return byWs.get('') || [];
}

function latestChange(issues) {
  let best = 0;
  for (const i of issues) {
    const t = Date.parse(issueTime(i));
    if (!Number.isNaN(t) && t > best) best = t;
  }
  return best;
}

// Latest reflection health summary per workspace, with a live open-issue
// count from /api/issues and a stale marker when the summary predates an
// issue change.
export async function renderHealth(root) {
  try {
    const [{ health = [] }, issuesRes] = await Promise.all([
      api.health({ limit: 5 }),
      api.issues({ status: 'open', limit: 1000 }).catch(() => ({ issues: [] })),
    ]);
    const byWs = groupOpen(issuesRes.issues || []);
    root.replaceChildren();
    if (!health.length) {
      const all = [...byWs.values()].flat();
      if (all.length) {
        const c = countBySeverity(all);
        root.append(el('span', {}, el('span', { class: `counts ${c.critical ? 'critical' : c.warning ? 'warning' : ''}` }, countLabel(c)), ' · No reflection summary yet.'));
        return;
      }
      root.append(el('span', {}, 'No reflection summary yet.'));
      return;
    }
    for (const h of health) {
      const open = openFor(byWs, h.workspace);
      const counts = countBySeverity(open);
      const latest = latestChange(open);
      const at = h.at ? Date.parse(h.at) : NaN;
      const stale = !Number.isNaN(at) && latest > at;
      const risks = (h.risks || []).filter((r) => r.impact && r.impact !== 'none');
      const ageBits = [];
      if (h.at) ageBits.push(`updated ${ago(h.at)}`);
      if (h.trigger) ageBits.push(h.trigger);
      if (stale) ageBits.push('stale');
      const countClass = counts.critical ? 'critical' : counts.warning ? 'warning' : '';
      root.append(el('div', { class: stale ? 'health-row stale' : 'health-row' },
        el('strong', {}, h.workspace), ': ',
        el('span', { class: `counts ${countClass}` }, countLabel(counts)),
        ageBits.length ? el('span', { class: stale ? 'health-age stale-flag' : 'health-age' }, ` · ${ageBits.join(', ')}`) : '',
        ' — ', h.summary || el('span', { class: 'muted' }, 'no summary'),
        risks.length ? el('span', {}, ` · risks: ${risks.map((r) => `${r.prediction} [${r.impact}${r.confirmed ? ', confirmed' : ''}]`).join('; ')}`) : '',
        h.last_error ? el('span', { class: 'error' }, ` · last error: ${h.last_error}`) : ''));
    }
  } catch (e) {
    root.replaceChildren(el('span', { class: 'muted' }, `Health unavailable: ${e.message}`));
  }
}

