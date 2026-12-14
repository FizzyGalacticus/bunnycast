// Sources: turn built-in playlists on and off, refresh them, add your own.
import { api } from './api.js';
import { h, replace, toast } from './dom.js';
import { flag, formatCount, relativeTime } from './format.js';
import { invalidateFacets } from './browse.js';

export async function renderSources(root, _params, navigate) {
  const sources = await api.sources();
  const groups = new Map();
  for (const s of sources) {
    const key = s.builtin ? s.provider : 'Your sources';
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(s);
  }

  const refresh = async (ids) => {
    try {
      await api.refresh(ids);
      toast(ids.length ? 'Refreshing…' : 'Refreshing all enabled sources…');
    } catch (err) {
      toast(err.message, 'error');
    }
  };

  const row = (s) => {
    const toggle = h('input', { type: 'checkbox', role: 'switch', checked: s.enabled, 'aria-label': `Enable ${s.name}` });
    toggle.addEventListener('change', async () => {
      try {
        await api.setSourceEnabled(s.id, toggle.checked);
        invalidateFacets();
        toast(`${s.name} ${toggle.checked ? 'enabled' : 'disabled'}`, 'ok');
      } catch (err) {
        toggle.checked = !toggle.checked;
        toast(err.message, 'error');
      }
    });
    return h(
      'tr',
      { class: s.enabled ? '' : 'disabled' },
      h('td', { class: 'col-check' }, h('label', { class: 'switch' }, toggle, h('span'))),
      h('td', {}, h('div', { class: 'name' }, s.name), h('div', { class: 'sub' }, h('a', { href: s.url, target: '_blank', rel: 'noreferrer' }, s.url))),
      h('td', {}, s.country ? `${flag(s.country)} ${s.country}` : h('span', { class: 'muted' }, 'various')),
      h('td', { class: 'num' }, formatCount(s.channels)),
      h('td', { class: 'muted', title: s.lastRefresh }, relativeTime(s.lastRefresh)),
      h('td', {}, s.lastError ? h('span', { class: 'status offline', title: s.lastError }, 'error') : s.channels ? h('span', { class: 'status online' }, 'ok') : ''),
      h(
        'td',
        { class: 'col-actions' },
        h('button', { class: 'small', disabled: !s.enabled, onclick: () => refresh([s.id]) }, 'Refresh'),
        h('button', { class: 'small', disabled: !s.channels, onclick: () => navigate('browse', { source: s.id }) }, 'Browse'),
        !s.builtin &&
          h(
            'button',
            {
              class: 'small danger',
              onclick: async () => {
                if (!confirm(`Delete ${s.name} and its channels?`)) return;
                await api.deleteSource(s.id);
                invalidateFacets();
                navigate('sources', {});
              },
            },
            'Delete',
          ),
      ),
    );
  };

  const form = h(
    'form',
    { class: 'add-source' },
    h('h2', {}, 'Add a playlist'),
    h('p', { class: 'muted' }, 'Any M3U playlist URL. Its channels are enriched with iptv-org metadata like every other source.'),
    h(
      'div',
      { class: 'fields inline' },
      h('input', { name: 'name', placeholder: 'Name' }),
      h('input', { name: 'url', type: 'url', placeholder: 'Playlist URL (https://…/list.m3u)', required: true }),
      h('input', { name: 'guideUrl', type: 'url', placeholder: 'XMLTV guide URL (optional)' }),
      h('input', { name: 'country', placeholder: 'Country (US)', maxlength: '2', size: '6' }),
      h('input', { name: 'language', placeholder: 'Language (eng)', maxlength: '3', size: '8' }),
      h('button', { class: 'primary' }, 'Add'),
    ),
  );
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const v = (n) => form.elements[n].value.trim();
    try {
      const src = await api.addSource({ name: v('name'), url: v('url'), guideUrl: v('guideUrl'), country: v('country'), language: v('language') });
      toast(`Added ${src.name}; loading its channels…`, 'ok');
      invalidateFacets();
      navigate('sources', {});
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  const enabled = sources.filter((s) => s.enabled);
  replace(
    root,
    h(
      'div',
      { class: 'bulk' },
      h('span', { class: 'muted' }, `${enabled.length} of ${sources.length} sources enabled · ${formatCount(enabled.reduce((n, s) => n + s.channels, 0))} channels`),
      h('button', { class: 'primary', onclick: () => refresh([]) }, 'Refresh all'),
    ),
    [...groups].map(([name, list]) =>
      h(
        'section',
        { class: 'source-group' },
        h('h2', {}, name),
        h('div', { class: 'table-wrap' }, h('table', { class: 'grid' }, h('tbody', {}, list.map(row)))),
      ),
    ),
    form,
  );
}
