// Entry point: hash routing between the views and a live status indicator.
import { api } from './api.js';
import { h, replace } from './dom.js';
import { parseHash, toQuery } from './format.js';
import { renderBrowse, invalidateFacets } from './browse.js';
import { renderLineup } from './lineup.js';
import { renderSources } from './sources.js';
import { renderOutput } from './output.js';
import { renderLogs } from './logs.js';

const VIEWS = {
  browse: { title: 'Browse', render: renderBrowse },
  lineup: { title: 'Lineup', render: renderLineup },
  sources: { title: 'Sources', render: renderSources },
  output: { title: 'Output', render: renderOutput },
  logs: { title: 'Logs', render: renderLogs },
};

const main = document.getElementById('main');
const nav = document.getElementById('nav');
const statusEl = document.getElementById('status');
const appName = document.documentElement.dataset.appName;

function navigate(view, params = {}) {
  const clean = Object.fromEntries(Object.entries(params).filter(([, v]) => v !== '' && v !== 0 && v != null));
  const hash = `#/${view}${toQuery(clean)}`;
  if (window.location.hash === hash) route();
  else window.location.hash = hash;
}

let renderSeq = 0;
async function route() {
  const { view, params } = parseHash(window.location.hash);
  const v = VIEWS[view] ? view : 'browse';
  for (const a of nav.querySelectorAll('a')) a.classList.toggle('active', a.dataset.view === v);
  document.title = `${VIEWS[v].title} · ${appName}`;

  const seq = ++renderSeq;
  const root = h('div', { class: `view view-${v}` });
  try {
    await VIEWS[v].render(root, params, navigate);
  } catch (err) {
    replace(root, h('p', { class: 'empty-state error' }, `Something went wrong: ${err.message}`));
  }
  // A newer navigation may have finished first.
  if (seq === renderSeq) replace(main, root);
}

// Status polling: quick while work is running, slow otherwise.
let wasRefreshing = false;
async function pollStatus() {
  let busy = false;
  try {
    const s = await api.status();
    const parts = [];
    if (s.refresh.running) parts.push(`Refreshing sources ${s.refresh.done}/${s.refresh.total}`);
    if (s.guide.running) parts.push('Building guide');
    if (s.check.running) parts.push(`Checking streams ${s.check.done}/${s.check.total}`);
    busy = parts.length > 0;
    replace(statusEl, busy ? h('span', { class: 'spinner', 'aria-hidden': 'true' }) : '', parts.join(' · ') || 'Idle');
    statusEl.classList.toggle('busy', busy);
    statusEl.title = `Version ${s.version}`;
    if (wasRefreshing && !s.refresh.running) {
      invalidateFacets();
      const { view } = parseHash(window.location.hash);
      if (view === 'sources' || view === 'browse') route();
    }
    wasRefreshing = s.refresh.running;
  } catch {
    replace(statusEl, 'Offline');
  }
  setTimeout(pollStatus, busy ? 2000 : 15000);
}

replace(
  nav,
  Object.entries(VIEWS).map(([key, v]) => h('a', { href: `#/${key}`, dataset: { view: key } }, v.title)),
);
window.addEventListener('hashchange', route);
route();
pollStatus();
