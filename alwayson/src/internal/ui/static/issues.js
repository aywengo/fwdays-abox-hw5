import { api } from './api.js';
import { el, sev, ago } from './dom.js';

function serviceName(i) {
  if (typeof i.service === 'string' && i.service) return i.service;
  if (i.service && typeof i.service === 'object' && i.service.name) return i.service.name;
  return '';
}

// Issues list (read-only): status and severity filters, click for detail.
export function mountIssues(root, { onIssue }) {
  const state = { status: 'open', min_severity: '', service: '' };
  const select = (key, options) => el('select', { onchange: (e) => { state[key] = e.target.value; load(); } },
    ...options.map(([v, label]) => el('option', { value: v, selected: v === state[key] }, label)));
  const status = el('span', { class: 'muted' });
  const body = el('tbody');
  root.append(
    el('div', { class: 'filters' },
      select('status', [['open', 'open'], ['closed', 'closed'], ['any', 'any']]),
      select('min_severity', [['', 'any severity'], ['info', '≥ info'], ['warning', '≥ warning'], ['critical', 'critical']]),
      el('input', { placeholder: 'service', onchange: (e) => { state.service = e.target.value.trim(); load(); } }),
      status),
    el('table', {}, el('thead', {}, el('tr', {}, ...['id', 'severity', 'service', 'status', 'events', 'last seen', 'reason'].map((h) => el('th', {}, h)))), body));

  async function load() {
    try {
      const { issues = [], total = 0 } = await api.issues({ ...state, limit: 200 });
      body.replaceChildren(...issues.map((i) => el('tr', { class: 'click', onclick: () => onIssue(i.issue_id) },
        el('td', {}, i.issue_id), el('td', {}, sev(i.severity)), el('td', {}, serviceName(i)),
        el('td', {}, i.status || ''), el('td', {}, i.event_count ?? ''), el('td', { title: i.last_seen }, ago(i.last_seen)),
        el('td', {}, (i.events && i.events[0] && i.events[0].reason) || ''))));
      status.textContent = `${issues.length} of ${total}`;
    } catch (e) {
      status.textContent = `error: ${e.message}`;
    }
  }
  load();
  setInterval(() => { if (root.classList.contains('active')) load(); }, 15000);
  return { load };
}
