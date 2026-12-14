// Lineup: the channels that go into the generated playlist and guide.
import { api } from './api.js';
import { h, replace, toast, copy } from './dom.js';
import { formatCount, move, willTranscode } from './format.js';
import { channelCell, qualityBadge, statusDot } from './browse.js';

export async function renderLineup(root, _params, navigate) {
  const [lineup, settings, status] = await Promise.all([api.lineup(), api.settings(), api.status()]);
  let items = lineup;
  const canTranscode = Boolean(status.transcode?.available);
  const transcoded = (item) => willTranscode(settings.streamMode, item.override.transcode, item.channel.codecs, canTranscode);
  const body = h('tbody');
  const summary = h('span', { class: 'muted' });

  const save = async (ids) => {
    try {
      await api.reorderLineup(ids);
    } catch (err) {
      toast(err.message, 'error');
    }
    navigate('lineup', {});
  };

  const draw = () => {
    const matched = items.filter((i) => i.guide).length;
    const offline = items.filter((i) => i.channel.status === 'offline').length;
    replace(
      summary,
      `${formatCount(items.length)} channels · ${formatCount(matched)} with guide data`,
      offline ? ` · ${offline} offline` : '',
    );
    replace(body, items.map((item, index) => row(item, index)));
  };

  let dragFrom = -1;
  const row = (item, index) => {
    const c = item.channel;
    const tr = h(
      'tr',
      { draggable: 'true', class: item.missing ? 'missing' : '' },
      h('td', { class: 'col-drag', title: 'Drag to reorder' }, '⋮⋮'),
      h('td', { class: 'col-num' }, item.number),
      h('td', { class: 'col-name' }, channelCell(c, item.override.name || c.name)),
      h('td', { class: 'muted' }, item.override.group || c.group || (c.categories || [])[0] || ''),
      h('td', {}, (c.languageNames || []).join(', ')),
      h('td', {}, qualityBadge(c), transcoded(item) && h('span', { class: 'tag info', title: 'The playlist sends this channel through the transcoder' }, 'transcoded')),
      h('td', {}, guideCell(item)),
      h('td', {}, item.missing ? h('span', { class: 'status offline', title: 'The source no longer lists this channel; its last known URL is used.' }, 'gone from source') : statusDot(c)),
      h(
        'td',
        { class: 'col-actions' },
        h('button', { class: 'small icon', title: 'Move up', disabled: index === 0, onclick: () => save(move(ids(), index, index - 1)) }, '↑'),
        h('button', { class: 'small icon', title: 'Move down', disabled: index === items.length - 1, onclick: () => save(move(ids(), index, index + 1)) }, '↓'),
        h('button', { class: 'small', onclick: () => edit(item, { canTranscode, mode: settings.streamMode }, () => navigate('lineup', {})) }, 'Edit'),
        h(
          'button',
          {
            class: 'small danger',
            onclick: async () => {
              await api.removeFromLineup([c.id]);
              items = items.filter((i) => i !== item);
              draw();
            },
          },
          'Remove',
        ),
      ),
    );
    tr.addEventListener('dragstart', (e) => {
      dragFrom = index;
      e.dataTransfer.effectAllowed = 'move';
      tr.classList.add('dragging');
    });
    tr.addEventListener('dragend', () => tr.classList.remove('dragging'));
    tr.addEventListener('dragover', (e) => {
      e.preventDefault();
      tr.classList.add('drop-target');
    });
    tr.addEventListener('dragleave', () => tr.classList.remove('drop-target'));
    tr.addEventListener('drop', (e) => {
      e.preventDefault();
      if (dragFrom >= 0 && dragFrom !== index) save(move(ids(), dragFrom, index));
      dragFrom = -1;
    });
    return tr;
  };
  const ids = () => items.map((i) => i.channel.id);

  const actions = h(
    'div',
    { class: 'bulk' },
    summary,
    h('button', { onclick: () => api.check().then((r) => toast(`Checking ${r.count} streams…`), (e) => toast(e.message, 'error')) }, 'Check all streams'),
    h('button', { onclick: () => api.buildGuide().then(() => toast('Rebuilding the guide…')) }, 'Rebuild guide'),
    h(
      'button',
      {
        class: 'danger',
        onclick: async () => {
          const dead = items.filter((i) => i.channel.status === 'offline' || i.missing).map((i) => i.channel.id);
          if (!dead.length) return toast('No offline channels');
          if (!confirm(`Remove ${dead.length} offline or missing channels?`)) return;
          await api.removeFromLineup(dead);
          navigate('lineup', {});
        },
      },
      'Remove offline',
    ),
  );

  if (!items.length) {
    replace(
      root,
      h(
        'div',
        { class: 'empty-state' },
        h('h2', {}, 'Your lineup is empty'),
        h('p', {}, 'Find channels in Browse and add them. They will appear here, in the playlist and in the guide.'),
        h('button', { class: 'primary', onclick: () => navigate('browse', { lineup: 'no' }) }, 'Browse channels'),
      ),
    );
    return;
  }

  replace(
    root,
    actions,
    h(
      'div',
      { class: 'table-wrap' },
      h(
        'table',
        { class: 'grid lineup' },
        h('thead', {}, h('tr', {}, h('th'), h('th', {}, '#'), h('th', {}, 'Channel'), h('th', {}, 'Group'), h('th', {}, 'Language'), h('th', {}, 'Quality'), h('th', {}, 'Guide'), h('th', {}, 'Status'), h('th'))),
        body,
      ),
    ),
  );
  draw();
}

function guideCell(item) {
  if (item.guide) {
    const how = item.guide.byName ? 'matched by name' : 'matched by ID';
    return h('span', { class: 'status online', title: `${item.guide.channelId} from ${item.guide.url} (${how})` }, `${formatCount(item.guide.programmes)} programmes`);
  }
  const refs = item.channel.guideRefs || [];
  return h('span', { class: 'status unknown', title: refs.length ? 'No current programmes in the known guides' : 'No guide known; set one with Edit' }, 'no guide');
}

const modeLabels = {
  direct: 'direct',
  redirect: 'redirect',
  transcode: 'transcode everything',
  auto: 'transcode non-H.264/AAC',
};

/** Test links for a channel: its upstream URL and, with ffmpeg, its transcoded stream. */
function streamLinks(c, canTranscode) {
  const link = (label, url, hint) =>
    h(
      'div',
      { class: 'stream-link' },
      h('span', { class: 'muted', title: hint }, label),
      h('a', { href: url, target: '_blank', rel: 'noreferrer' }, h('code', {}, url)),
      h('button', { type: 'button', class: 'small', onclick: () => copy(url) }, 'Copy'),
    );
  return h(
    'div',
    { class: 'stream-url' },
    link('Direct', c.url, 'The upstream stream, as the source lists it'),
    canTranscode && link('Transcoded', `${window.location.origin}/transcode/${encodeURIComponent(c.id)}`, 'Re-encoded to H.264/AAC MPEG-TS by this server'),
    h('p', { class: 'muted small' }, 'Open either in VLC (Media → Open Network Stream) to compare before choosing.'),
  );
}

/** Opens the override editor for a lineup entry. */
function edit(item, { canTranscode, mode }, done) {
  const c = item.channel;
  const o = item.override;
  const field = (label, name, value, attrs = {}) => {
    const input = h('input', { name, value: value ?? '', ...attrs });
    return [h('label', { for: name }, label), input];
  };
  const guideRefs = c.guideRefs || [];
  const pick = h(
    'select',
    { name: 'pick', 'aria-label': 'Known guide channels' },
    h('option', { value: '' }, guideRefs.length ? 'Choose a known guide channel…' : 'No guide channels known'),
    guideRefs.map((r, i) => h('option', { value: String(i) }, `${r.channelId} · ${r.url}`)),
  );

  const form = h(
    'form',
    { method: 'dialog', class: 'editor' },
    h('h2', {}, `Edit ${c.name}`),
    h(
      'div',
      { class: 'fields' },
      field('Channel number', 'number', o.number || '', { type: 'number', min: '0', placeholder: String(item.number) }),
      field('Name', 'name', o.name, { placeholder: c.name }),
      field('Group', 'group', o.group, { placeholder: c.group || (c.categories || [])[0] || '' }),
      field('Logo URL', 'logo', o.logo, { type: 'url', placeholder: c.logo || '' }),
      h('label', {}, 'Guide'),
      pick,
      field('Guide (XMLTV) URL', 'guideUrl', o.guideUrl, { type: 'url', placeholder: 'https://…/guide.xml.gz' }),
      field('Guide channel ID', 'guideChannelId', o.guideChannelId, { placeholder: 'e.g. CNN.us' }),
      h('label', { for: 'transcode' }, 'Transcoding'),
      h(
        'select',
        { id: 'transcode', name: 'transcode', disabled: !canTranscode, title: canTranscode ? '' : 'Transcoding needs ffmpeg: run the -vaapi image to enable it.' },
        h('option', { value: '', selected: !o.transcode }, `Follow the playlist setting (${modeLabels[mode] || mode})`),
        h('option', { value: 'always', selected: o.transcode === 'always' }, 'Always transcode this channel'),
        h('option', { value: 'never', selected: o.transcode === 'never' }, 'Never transcode this channel'),
      ),
    ),
    h('p', { class: 'muted small' }, 'Leave a field empty to use the source’s value. A guide set here is tried before the ones found automatically.'),
    streamLinks(c, canTranscode),
    h('menu', {}, h('button', { value: 'cancel', formnovalidate: true }, 'Cancel'), h('button', { value: 'save', class: 'primary' }, 'Save')),
  );
  pick.addEventListener('change', () => {
    const ref = guideRefs[Number(pick.value)];
    if (!ref) return;
    form.elements.guideUrl.value = ref.url;
    form.elements.guideChannelId.value = ref.channelId;
  });

  const dialog = h('dialog', {}, form);
  document.body.append(dialog);
  dialog.addEventListener('close', async () => {
    dialog.remove();
    if (dialog.returnValue !== 'save') return;
    const v = (n) => form.elements[n].value.trim();
    try {
      await api.updateLineupEntry(c.id, {
        number: Number(v('number')) || 0,
        name: v('name'),
        group: v('group'),
        logo: v('logo'),
        guideUrl: v('guideUrl'),
        guideChannelId: v('guideChannelId'),
        // Keep a saved choice even while the select is disabled.
        transcode: canTranscode ? form.elements.transcode.value : o.transcode || '',
      });
      toast('Saved. The guide will rebuild shortly.', 'ok');
      done();
    } catch (err) {
      toast(err.message, 'error');
    }
  });
  dialog.showModal();
}
