// Logs: recent log records, filterable, and how long they are kept.
import { api } from './api.js';
import { h, replace, toast } from './dom.js';
import { formatCount, logTime } from './format.js';

const LIVE_EVERY = 5000;

const LEVELS = [
  ['info', 'All'],
  ['warn', 'Warnings and errors'],
  ['error', 'Errors only'],
];

export async function renderLogs(root, params, navigate) {
  const level = LEVELS.some(([v]) => v === params.level) ? params.level : 'info';
  const q = params.q || '';
  const [retention, first] = await Promise.all([api.logRetention(), api.logs({ level, q })]);

  const setParam = (change) => {
    const next = { level, q, ...change };
    // The default level stays out of the URL.
    if (next.level === 'info') next.level = '';
    navigate('logs', next);
  };

  const search = h('input', { type: 'search', class: 'search', placeholder: 'Search messages, channels, errors…', value: q, 'aria-label': 'Search logs' });
  let timer;
  search.addEventListener('input', () => {
    clearTimeout(timer);
    timer = setTimeout(() => setParam({ q: search.value.trim() }), 300);
  });
  const levelSelect = h(
    'select',
    { 'aria-label': 'Level', class: level !== 'info' && 'active', onchange: (e) => setParam({ level: e.target.value }) },
    LEVELS.map(([v, label]) => h('option', { value: v, selected: v === level }, label)),
  );
  const live = h('input', { type: 'checkbox', checked: true });
  const clear = h('button', { class: ['small', 'danger'] }, 'Clear logs');

  const summary = h('span', { class: 'muted small' });
  const body = h('tbody');
  const more = h('button', { class: 'small' }, 'Load older');
  let entries = first.entries;

  const show = (page) => {
    replace(
      summary,
      `${formatCount(page.counts.regular + page.counts.errors)} records kept, ${formatCount(page.counts.errors)} of them errors`,
    );
    replace(body, entries.length ? entries.map(row) : h('tr', {}, h('td', { colspan: '3', class: 'muted' }, q || level !== 'info' ? 'No matching records.' : 'No records yet.')));
    more.hidden = !page.more;
  };
  show(first);

  clear.addEventListener('click', async () => {
    if (!window.confirm('Delete every stored log record, errors included? The container log is not affected.')) return;
    try {
      await api.clearLogs();
      const page = await api.logs({ level, q });
      entries = page.entries;
      show(page);
      toast('Logs cleared.', 'ok');
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  more.addEventListener('click', async () => {
    // Paging back would be undone by the next live refresh.
    live.checked = false;
    try {
      const page = await api.logs({ level, q, before: entries[entries.length - 1].id });
      entries = entries.concat(page.entries);
      show(page);
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  const tick = async () => {
    // Stop once another view has replaced this one.
    if (!root.isConnected) return;
    if (live.checked && !document.hidden) {
      try {
        const page = await api.logs({ level, q });
        entries = page.entries;
        show(page);
      } catch {
        // The status pill already reports the server being unreachable.
      }
    }
    setTimeout(tick, LIVE_EVERY);
  };
  setTimeout(tick, LIVE_EVERY);

  replace(
    root,
    h('div', { class: 'toolbar' }, search),
    h('div', { class: 'filters' }, levelSelect, h('label', { class: 'check' }, live, 'Live'), summary, clear),
    h('div', { class: 'table-wrap' }, h('table', { class: 'grid logs' }, h('thead', {}, h('tr', {}, h('th', {}, 'Time'), h('th', {}, 'Level'), h('th', {}, 'Message'))), body)),
    h('div', { class: 'pager' }, h('span'), more),
    retentionForm(retention),
  );
  // Typing re-renders the view; keep the cursor in the search box.
  if (q) {
    setTimeout(() => {
      search.focus();
      search.setSelectionRange(q.length, q.length);
    });
  }
}

function row(e) {
  const lv = e.level.toLowerCase();
  const time = new Date(e.time);
  return h(
    'tr',
    { class: `log-${lv}` },
    h('td', { class: 'log-time', title: time.toLocaleString() }, logTime(time)),
    h('td', {}, h('span', { class: ['tag', { error: 'danger', warn: 'warn', info: 'info' }[lv]] }, e.level)),
    h(
      'td',
      { class: 'log-msg' },
      h('span', {}, e.msg),
      (e.attrs || []).map((a) => h('span', { class: 'log-attr' }, h('span', { class: 'muted' }, `${a.key}=`), a.value)),
    ),
  );
}

function retentionForm(r) {
  const d = r.defaults;
  const form = h(
    'form',
    { class: 'settings' },
    h('h2', {}, 'Retention'),
    h(
      'div',
      { class: 'fields' },
      h('label', { for: 'regularHours' }, 'Keep logs for'),
      h('span', {}, h('input', { id: 'regularHours', name: 'regularHours', type: 'number', min: '1', max: '8760', step: 'any', value: String(r.regularHours), class: 'narrow' }), ' hours'),
      h('label', { for: 'errorDays' }, 'Keep errors for'),
      h('span', {}, h('input', { id: 'errorDays', name: 'errorDays', type: 'number', min: '0.05', max: '365', step: 'any', value: String(r.errorDays), class: 'narrow' }), ' days'),
      h('span'),
      h(
        'p',
        { class: 'muted small' },
        `Errors (such as a failed transcode, with ffmpeg’s last messages) are kept longer than routine records. Defaults: ${d.regularHours} hours and ${d.errorDays} days, set with -log-retention and -log-error-retention. Records are stored in logs.db next to the database; everything is also written to the container log.`,
      ),
    ),
    h(
      'menu',
      {},
      h(
        'button',
        {
          type: 'button',
          onclick: async () => {
            try {
              const saved = await api.resetLogRetention();
              form.elements.regularHours.value = String(saved.regularHours);
              form.elements.errorDays.value = String(saved.errorDays);
              toast('Retention reset to the defaults.', 'ok');
            } catch (err) {
              toast(err.message, 'error');
            }
          },
        },
        'Reset to defaults',
      ),
      h('button', { class: 'primary' }, 'Save retention'),
    ),
  );
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      await api.saveLogRetention({
        regularHours: Number(form.elements.regularHours.value),
        errorDays: Number(form.elements.errorDays.value),
      });
      toast('Saved. Older records are removed shortly.', 'ok');
    } catch (err) {
      toast(err.message, 'error');
    }
  });
  return form;
}
