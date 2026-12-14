// Browse: search every channel, filter, sort and add to the lineup.
import { api } from './api.js';
import { h, replace, toast, logo } from './dom.js';
import { flag, formatCount, pageLabel, qualityBucket } from './format.js';

const PAGE = 100;
const FILTERS = ['source', 'country', 'language', 'quality', 'category', 'status'];

const COLUMNS = [
  { key: 'name', label: 'Channel' },
  { key: 'group', label: 'Group' },
  { key: 'country', label: 'Country' },
  { key: 'language', label: 'Language' },
  { key: 'quality', label: 'Quality' },
  { key: 'source', label: 'Source' },
  { key: 'status', label: 'Status' },
];

// Facets per adult mode ('', '1' or 'only'), until the catalog changes.
let facetsCache = {};

export function invalidateFacets() {
  facetsCache = {};
}

const adultModes = ['', '1', 'only'];

/** Renders the browse view into root, driven by params from the URL. */
export async function renderBrowse(root, params, navigate) {
  const state = { ...params, offset: Number(params.offset || 0) };
  const selected = new Set();

  const setParam = (changes, keepOffset = false) => {
    const next = { ...state, ...changes };
    if (!keepOffset) next.offset = 0;
    navigate('browse', next);
  };

  const search = h('input', {
    type: 'search',
    class: 'search',
    placeholder: 'Search name, language, quality, country, group, source…',
    value: state.q || '',
    'aria-label': 'Search channels',
    autofocus: true,
  });
  let timer;
  search.addEventListener('input', () => {
    clearTimeout(timer);
    timer = setTimeout(() => setParam({ q: search.value.trim() }), 300);
  });

  const filterBar = h('div', { class: 'filters' });
  const bulkBar = h('div', { class: 'bulk' });
  const table = h('div', { class: 'table-wrap' });
  const pager = h('div', { class: 'pager' });

  replace(
    root,
    h('div', { class: 'toolbar' }, search),
    filterBar,
    bulkBar,
    table,
    pager,
  );
  search.focus();
  search.setSelectionRange(search.value.length, search.value.length);

  const adult = adultModes.includes(state.nsfw) ? state.nsfw : '';
  facetsCache[adult] ??= api.facets(adult);
  const [facets, page] = await Promise.all([
    facetsCache[adult],
    api.channels({
      q: state.q,
      source: state.source,
      country: state.country,
      language: state.language,
      quality: state.quality,
      category: state.category,
      status: state.status,
      lineup: state.lineup,
      nsfw: adult,
      sort: state.sort,
      dir: state.dir,
      limit: PAGE,
      offset: state.offset,
    }),
  ]).catch((err) => {
    replace(table, h('p', { class: 'empty-state error' }, `Could not load channels: ${err.message}`));
    return [];
  });
  if (!page) return;

  renderFilters(filterBar, facets, state, setParam);

  const updateBulk = () => {
    replace(
      bulkBar,
      h('span', { class: 'muted' }, selected.size ? `${formatCount(selected.size)} selected` : 'Tip: shift-click to select a range'),
      h(
        'button',
        {
          class: 'primary',
          disabled: !selected.size,
          onclick: async () => {
            const res = await api.addToLineup([...selected]);
            toast(`Added ${res.added} channel${res.added === 1 ? '' : 's'} to the lineup`, 'ok');
            navigate('browse', state);
          },
        },
        'Add to lineup',
      ),
      h(
        'button',
        {
          disabled: !selected.size,
          onclick: async () => {
            await api.check([...selected]).then(
              (r) => toast(`Checking ${r.count} streams…`),
              (e) => toast(e.message, 'error'),
            );
          },
        },
        'Check streams',
      ),
    );
  };
  updateBulk();

  renderTable(table, page.items, state, selected, updateBulk, setParam, navigate);
  renderPager(pager, page, state, setParam);
}

function renderFilters(bar, facets, state, setParam) {
  if (!facets) return;
  const select = (name, label, options, grouped = false) => {
    const sel = h('select', { 'aria-label': label, class: state[name] ? 'active' : '' }, h('option', { value: '' }, `${label}: any`));
    if (grouped) {
      const groups = new Map();
      for (const o of options) {
        if (!groups.has(o.group)) groups.set(o.group, []);
        groups.get(o.group).push(o);
      }
      for (const [group, opts] of groups) {
        sel.append(h('optgroup', { label: group || 'Other' }, opts.map((o) => option(o, state[name]))));
      }
    } else {
      sel.append(...options.map((o) => option(o, state[name])));
    }
    sel.addEventListener('change', () => setParam({ [name]: sel.value }));
    return sel;
  };

  const lineupToggle = h(
    'select',
    { 'aria-label': 'Lineup', class: state.lineup ? 'active' : '' },
    h('option', { value: '' }, 'Lineup: any'),
    h('option', { value: 'no', selected: state.lineup === 'no' }, 'Not in lineup'),
    h('option', { value: 'yes', selected: state.lineup === 'yes' }, 'In lineup'),
  );
  lineupToggle.addEventListener('change', () => setParam({ lineup: lineupToggle.value }));

  const adultCount = facets.adult ? ` (${formatCount(facets.adult)})` : '';
  const nsfw = h(
    'select',
    { 'aria-label': 'Adult channels', class: state.nsfw ? 'active' : '', title: 'Searching for “adult”, “nsfw” or “xxx” also finds them' },
    h('option', { value: '' }, 'Adult: hidden'),
    h('option', { value: '1', selected: state.nsfw === '1' }, `Adult: shown${adultCount}`),
    h('option', { value: 'only', selected: state.nsfw === 'only' }, `Adult only${adultCount}`),
  );
  nsfw.addEventListener('change', () => setParam({ nsfw: nsfw.value }));

  const active = FILTERS.some((f) => state[f]) || state.lineup || state.q || state.nsfw;
  replace(
    bar,
    select('source', 'Source', facets.sources, true),
    select('country', 'Country', facets.countries.map((c) => ({ ...c, label: `${flag(c.value)} ${c.label}`.trim() }))),
    select('language', 'Language', facets.languages),
    select('quality', 'Quality', facets.qualities),
    select('category', 'Category', facets.categories.map((c) => (c.value === 'xxx' ? { ...c, label: 'xxx (adult)' } : c))),
    select('status', 'Status', facets.statuses),
    lineupToggle,
    nsfw,
    active && h('button', { class: 'link', onclick: () => setParam(Object.fromEntries([...FILTERS, 'lineup', 'q', 'nsfw'].map((f) => [f, '']))) }, 'Clear filters'),
  );
}

function option(facet, current) {
  return h('option', { value: facet.value, selected: facet.value === current }, `${facet.label} (${formatCount(facet.count)})`);
}

function renderTable(wrap, items, state, selected, updateBulk, setParam, navigate) {
  if (!items.length) {
    replace(wrap, h('p', { class: 'empty-state' }, 'No channels match. Try fewer filters, or enable more sources.'));
    return;
  }
  const boxes = [];
  let lastIndex = -1;
  const all = h('input', { type: 'checkbox', 'aria-label': 'Select page' });
  all.addEventListener('change', () => {
    boxes.forEach((b, i) => {
      if (items[i].inLineup) return;
      b.checked = all.checked;
      toggle(selected, items[i].id, all.checked);
    });
    updateBulk();
  });

  const header = h(
    'tr',
    {},
    h('th', { class: 'col-check' }, all),
    COLUMNS.map((c) => {
      const sorted = state.sort === c.key;
      return h(
        'th',
        { class: ['sortable', sorted && 'sorted'], 'aria-sort': sorted ? (state.dir === 'desc' ? 'descending' : 'ascending') : 'none' },
        h(
          'button',
          { onclick: () => setParam({ sort: c.key, dir: sorted && state.dir !== 'desc' ? 'desc' : '' }, true) },
          c.label,
          sorted ? (state.dir === 'desc' ? ' ↓' : ' ↑') : '',
        ),
      );
    }),
    h('th', { class: 'col-actions' }),
  );

  const rows = items.map((c, i) => {
    const box = h('input', { type: 'checkbox', 'aria-label': `Select ${c.name}`, disabled: c.inLineup });
    boxes.push(box);
    box.addEventListener('click', (e) => {
      if (e.shiftKey && lastIndex >= 0) {
        const [a, b] = [Math.min(lastIndex, i), Math.max(lastIndex, i)];
        for (let j = a; j <= b; j++) {
          if (items[j].inLineup) continue;
          boxes[j].checked = box.checked;
          toggle(selected, items[j].id, box.checked);
        }
      }
      toggle(selected, c.id, box.checked);
      lastIndex = i;
      updateBulk();
    });
    return h(
      'tr',
      { class: c.inLineup ? 'in-lineup' : '' },
      h('td', { class: 'col-check' }, box),
      h('td', { class: 'col-name' }, channelCell(c)),
      h('td', { class: 'muted' }, c.group || (c.categories || []).join(', ')),
      h('td', {}, c.country ? h('span', { title: c.countryName || c.country }, `${flag(c.country)} ${c.countryName || c.country}`) : h('span', { class: 'muted' }, '–')),
      h('td', {}, (c.languageNames || []).join(', ') || h('span', { class: 'muted' }, '–')),
      h('td', {}, qualityBadge(c)),
      h('td', { class: 'muted' }, c.sourceName),
      h('td', {}, statusDot(c)),
      h(
        'td',
        { class: 'col-actions' },
        c.inLineup
          ? h('button', { class: 'small', onclick: () => navigate('lineup', {}) }, '✓ In lineup')
          : h(
              'button',
              {
                class: 'small primary',
                onclick: async (e) => {
                  e.currentTarget.disabled = true;
                  await api.addToLineup([c.id]);
                  toast(`Added ${c.name}`, 'ok');
                  c.inLineup = true;
                  e.currentTarget.replaceWith(h('button', { class: 'small', onclick: () => navigate('lineup', {}) }, '✓ In lineup'));
                  box.disabled = true;
                },
              },
              '+ Add',
            ),
      ),
    );
  });

  replace(wrap, h('table', { class: 'grid' }, h('thead', {}, header), h('tbody', {}, rows)));
}

function toggle(set, id, on) {
  if (on) set.add(id);
  else set.delete(id);
}

export function channelCell(c, name = c.name) {
  return h(
    'div',
    { class: 'channel' },
    logo(c.logo),
    h(
      'div',
      {},
      h('div', { class: 'name' }, name, (c.labels || []).map((l) => h('span', { class: 'tag warn' }, l)), c.nsfw && h('span', { class: 'tag danger' }, 'Adult')),
      h('div', { class: 'sub' }, [c.tvgId, c.network].filter(Boolean).join(' · ') || ' '),
    ),
  );
}

export function qualityBadge(c) {
  const bucket = qualityBucket(c.height);
  if (!c.quality && !bucket) return h('span', { class: 'muted' }, '–');
  return h('span', { class: ['badge', `q-${(bucket || 'sd').toLowerCase()}`], title: c.codecs || '' }, c.quality || bucket);
}

export function statusDot(c) {
  const status = c.status || 'unknown';
  const when = c.checkedAt ? ` · checked ${new Date(c.checkedAt).toLocaleString()}` : '';
  const latency = c.latencyMs ? ` · ${c.latencyMs} ms` : '';
  return h('span', { class: ['status', status], title: `${status}${latency}${when}` }, status === 'unknown' ? 'unchecked' : status);
}

function renderPager(pager, page, state, setParam) {
  const offset = state.offset;
  replace(
    pager,
    h('span', { class: 'muted' }, pageLabel(offset, page.items.length, page.total)),
    h('button', { disabled: offset === 0, onclick: () => setParam({ offset: Math.max(0, offset - PAGE) }, true) }, '← Prev'),
    h('button', { disabled: offset + page.items.length >= page.total, onclick: () => setParam({ offset: offset + PAGE }, true) }, 'Next →'),
  );
}
