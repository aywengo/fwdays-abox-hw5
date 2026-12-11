import { api } from './api.js';
import { el, ago } from './dom.js';

// Filterable Warning events list with auto-refresh.
export function mountEvents(root, { onService }) {
  const state = { reason: '', namespace: '', service: '', since: '1h', auto: true };
  const input = (key, placeholder) => el('input', {
    placeholder, value: state[key],
    onchange: (e) => { state[key] = e.target.value.trim(); load(); },
  });
  const auto = el('input', { type: 'checkbox', checked: true, onchange: (e) => { state.auto = e.target.checked; } });
  const status = el('span', { class: 'muted' });
  const body = el('tbody');
  root.append(
    el('div', { class: 'filters' },
      input('reason', 'reason'), input('namespace', 'namespace'), input('service', 'service'),
      el('select', { onchange: (e) => { state.since = e.target.value; load(); } },
        ...['15m', '1h', '6h', '24h', '7d', ''].map((v) => el('option', { value: v, selected: v === state.since }, v || 'all'))),
      el('label', {}, auto, ' auto-refresh'), status),
    el('table', {}, el('thead', {}, el('tr', {}, ...['last seen', 'reason', 'object', 'count', 'service', 'outcome', 'message'].map((h) => el('th', {}, h)))), body));

  async function load() {
    try {
      const { events = [], total = 0, note } = await api.events({ ...state, auto: undefined, limit: 200 });
      body.replaceChildren(...events.map((e) => el('tr', { class: e.service ? 'click' : '', onclick: () => e.service && onService(e.service) },
        el('td', { title: e.last_seen }, ago(e.last_seen)),
        el('td', {}, e.reason),
        el('td', {}, `${e.involved_kind || ''} ${e.involved_namespace || ''}/${e.involved_name || ''}`),
        el('td', {}, e.count ?? ''),
        el('td', {}, e.service || ''),
        el('td', { class: 'muted' }, e.outcome || ''),
        el('td', {}, e.message || ''))));
      status.textContent = `${events.length} of ${total}${note ? ` · ${note}` : ''}`;
    } catch (e) {
      status.textContent = `error: ${e.message}`;
    }
  }
  load();
  setInterval(() => { if (state.auto && root.classList.contains('active')) load(); }, 10000);
  return { load };
}
