import { api } from './api.js';
import { el, ago } from './dom.js';
import { renderMarkdown } from './markdown.js';

// Scheduled jobs (schedule_task from chat), their reports, and AX actors.
// Read-only: jobs are created and cancelled from chat.
export function mountTasks(root, { onIssue } = {}) {
  const title = el('h2', {}, 'Tasks');
  const status = el('span', { class: 'muted' });
  const refreshBtn = el('button', { type: 'button', class: 'icon-btn', title: 'Refresh' }, '↻');
  const toolbar = el('div', { class: 'graph-toolbar' }, title, el('div', { class: 'graph-actions' }, status, refreshBtn));
  const body = el('div', { class: 'usage-body' });
  root.append(el('div', { class: 'graph-card usage-card' }, toolbar, body));

  let timer = 0;
  const load = async () => {
    const [tasks, actors] = await Promise.allSettled([api.tasks(), api.actors()]);
    const kids = [];
    if (tasks.status === 'fulfilled') {
      const d = tasks.value;
      const pending = (d.jobs || []).filter((j) => j.status === 'pending').length;
      status.textContent = `${pending} pending`;
      kids.push(el('h3', { class: 'usage-sub' }, 'Scheduled jobs'), jobsTable(d.jobs || []));
      kids.push(el('h3', { class: 'usage-sub' }, 'Reports'), ...runs(d.runs || [], onIssue));
    } else {
      status.textContent = '';
      kids.push(el('p', { class: 'muted' }, `Scheduler: ${tasks.reason.message}. Ask in chat, e.g. "cluster report in 5 min" (needs a model).`));
    }
    if (actors.status === 'fulfilled') {
      kids.push(el('h3', { class: 'usage-sub' }, 'Actors (AX tasks)'), actorsTable(actors.value.actors || []));
    } else {
      kids.push(el('p', { class: 'muted' }, `Actors: ${actors.reason.message}`));
    }
    body.replaceChildren(...kids);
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

function jobsTable(jobs) {
  if (!jobs.length) return el('p', { class: 'muted' }, 'No jobs. Ask in chat: "cluster report in 5 min".');
  return el('table', { class: 'tasks-table' },
    el('thead', {}, el('tr', {}, ...['Id', 'Title', 'Status', 'Due', 'Every', 'Runs', 'Last run'].map((h) => el('th', {}, h)))),
    el('tbody', {}, ...jobs.map((j) => el('tr', {},
      el('td', {}, el('code', {}, j.id)),
      el('td', {}, j.title || j.kind),
      el('td', {}, el('span', { class: `task-status ${j.status}` }, j.status)),
      el('td', {}, j.status === 'pending' ? fmt(j.due_at) : ''),
      el('td', {}, j.every || '—'),
      el('td', {}, String(j.runs || 0)),
      el('td', { title: j.last_error || '' }, j.last_run_at ? ago(j.last_run_at) : '—'),
    ))));
}

function runs(list, onIssue) {
  if (!list.length) return [el('p', { class: 'muted' }, 'No reports yet.')];
  return list.slice(0, 20).map((r) => el('details', { class: 'task-run' },
    el('summary', {}, el('strong', {}, r.title || r.job_id), ' ',
      el('span', { class: `task-status ${r.status}` }, r.status), ' ',
      el('span', { class: 'muted' }, `${fmt(r.at)} · ${ago(r.at)}`)),
    r.error ? el('p', { class: 'muted' }, r.error) : renderMarkdown(r.text || '', { onIssue })));
}

function actorsTable(list) {
  if (!list.length) return el('p', { class: 'muted' }, 'No AX tasks.');
  return el('table', { class: 'tasks-table' },
    el('thead', {}, el('tr', {}, ...['Name', 'State', 'Atespace', 'Age'].map((h) => el('th', {}, h)))),
    el('tbody', {}, ...list.map((a) => el('tr', {},
      el('td', {}, el('code', {}, a.name)),
      el('td', {}, el('span', { class: `task-status ${(a.state || '').toLowerCase()}` }, a.state || '')),
      el('td', {}, a.atespace || ''),
      el('td', {}, a.age || ''),
    ))));
}

function fmt(iso) {
  if (!iso) return '';
  const t = new Date(iso);
  return Number.isNaN(t.getTime()) ? iso : t.toLocaleString();
}
