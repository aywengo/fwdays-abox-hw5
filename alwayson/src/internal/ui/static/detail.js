import { api } from './api.js';
import { el, sev, ago, dl } from './dom.js';

// Side panel with a service's or an issue's details.
export function mountDetail(root) {
  const close = () => root.classList.add('hidden');
  const header = (title) => el('h2', {}, title, el('button', { onclick: close, title: 'close' }, '×'));

  async function service(name) {
    root.classList.remove('hidden');
    root.replaceChildren(header(name), el('p', { class: 'muted' }, 'loading…'));
    try {
      const [svc, iss, evs] = await Promise.all([
        api.services({ name }),
        api.issues({ service: name, status: 'any', limit: 20 }),
        api.events({ service: name, since: '24h', limit: 20 }),
      ]);
      const s = (svc.services || [])[0] || {};
      root.replaceChildren(header(name),
        dl({ qn: s.qn, tier: s.tier, team: s.team, domain: s.domain, blast_radius: s.blast_radius, dependents: s.dependents, open_issues: s.open_issue_count, looked_up: s.last_looked_up }),
        svc.note ? el('p', { class: 'muted' }, svc.note) : '',
        el('h3', {}, `Issues (${iss.total ?? 0})`),
        ...(iss.issues || []).map((i) => el('div', {}, sev(i.severity), ' ', i.issue_id, ' ', el('span', { class: 'muted' }, `${i.status} · ${ago(i.last_seen)}`))),
        el('h3', {}, `Events, last 24h (${evs.total ?? 0})`),
        ...(evs.events || []).map((e) => el('div', {}, el('strong', {}, e.reason), ` ×${e.count} `, el('span', { class: 'muted' }, ago(e.last_seen)), el('div', { class: 'muted' }, e.message || ''))));
    } catch (e) {
      root.replaceChildren(header(name), el('p', { class: 'error' }, e.message));
    }
  }

  async function issue(id) {
    root.classList.remove('hidden');
    root.replaceChildren(header(id), el('p', { class: 'muted' }, 'loading…'));
    try {
      const { issues = [] } = await api.issues({ issue_id: id, status: 'any' });
      const i = issues[0];
      if (!i) throw new Error('issue not found');
      const d = i.last_decision || {};
      root.replaceChildren(header(id),
        el('p', {}, sev(i.severity), ' ', i.status),
        dl({ service: i.service, starting_severity: i.starting_severity, events: i.event_count, count: i.count, first_seen: i.first_seen, last_seen: i.last_seen, closed_at: i.closed_at, workspace: i.workspace, tier: i.tier, team: i.team }),
        i.last_decision ? el('h3', {}, 'Last decision') : '',
        i.last_decision ? dl({ verdict: d.verdict, reason: d.reason, model: d.model, from: d.from, probability: d.probability, at: d.at }) : '',
        el('h3', {}, 'Events'),
        ...(i.events || []).map((e) => el('div', {}, el('strong', {}, e.reason), ` ×${e.count} `, el('span', { class: 'muted' }, e.event_name), el('div', { class: 'muted' }, e.note || ''))));
    } catch (e) {
      root.replaceChildren(header(id), el('p', { class: 'error' }, e.message));
    }
  }

  return { service, issue };
}
