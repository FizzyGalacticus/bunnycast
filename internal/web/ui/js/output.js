// Output: the URLs to give a media server, settings and guide health.
import { api } from './api.js';
import { h, replace, toast, copy } from './dom.js';
import { formatCount, lines, relativeTime } from './format.js';

export async function renderOutput(root, _params, navigate) {
  const [settings, status] = await Promise.all([api.settings(), api.status()]);
  const base = window.location.origin;
  const tc = status.transcode || { available: false };

  const urlRow = (label, path, hint) =>
    h(
      'div',
      { class: 'url-row' },
      h('div', {}, h('div', { class: 'label' }, label), h('div', { class: 'muted small' }, hint)),
      h('code', {}, base + path),
      h('button', { class: 'small', onclick: () => copy(base + path) }, 'Copy'),
    );

  const form = h(
    'form',
    { class: 'settings' },
    h('h2', {}, 'Settings'),
    h(
      'div',
      { class: 'fields' },
      h('label', { for: 'startNumber' }, 'First channel number'),
      h('input', { id: 'startNumber', name: 'startNumber', type: 'number', min: '1', value: String(settings.startNumber) }),
      h('label', { for: 'streamMode' }, 'Stream URLs'),
      h(
        'select',
        { id: 'streamMode', name: 'streamMode' },
        h('option', { value: 'direct', selected: settings.streamMode === 'direct' }, 'Direct: the upstream URL'),
        h('option', { value: 'redirect', selected: settings.streamMode === 'redirect' }, 'Redirect: through this server, so URL changes need no playlist reload'),
        h('option', { value: 'auto', selected: settings.streamMode === 'auto', disabled: !tc.available }, 'Auto: transcode only channels that are not H.264/AAC (run “Check streams” first)'),
        h('option', { value: 'transcode', selected: settings.streamMode === 'transcode', disabled: !tc.available }, 'Transcode: re-encode every channel to H.264/AAC on this server'),
      ),
      h('span'),
      h(
        'p',
        { class: 'muted small' },
        tc.available
          ? `Transcoding available (${tc.hw === 'vaapi' ? 'VA-API hardware' : 'software'}), up to ${tc.maxSessions} channels at once (any number of viewers can share a channel); ${tc.active} running now. Your media server then only remuxes.`
          : 'Transcoding needs ffmpeg: run the -vaapi image to enable it.',
      ),
      (tc.sessions || []).length > 0 && [
        h('span'),
        h(
          'ul',
          { class: 'sessions muted small' },
          tc.sessions.map((s) =>
            h('li', {}, h('strong', {}, s.name || s.channel), ` · ${s.viewers} viewer${s.viewers === 1 ? '' : 's'} · started ${relativeTime(s.since)} · ${formatCount(Math.round(s.bytes / 1e6))} MB sent`),
          ),
        ),
      ],
      h('label', { for: 'extraGuides' }, 'Extra guides'),
      h('textarea', {
        id: 'extraGuides',
        name: 'extraGuides',
        rows: '4',
        placeholder: 'One XMLTV URL per line. Channels with no guide are matched against these by name.',
        value: (settings.extraGuides || []).join('\n'),
      }),
    ),
    h('menu', {}, h('button', { class: 'primary' }, 'Save settings')),
  );
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      await api.saveSettings({
        startNumber: Number(form.elements.startNumber.value) || 1,
        streamMode: form.elements.streamMode.value,
        extraGuides: lines(form.elements.extraGuides.value),
      });
      toast('Saved. The guide will rebuild shortly.', 'ok');
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  const g = status.guide.last;
  const errors = Object.entries(g?.errors || {});
  const guideBox = h(
    'section',
    { class: 'card' },
    h('h2', {}, 'Guide'),
    g
      ? h(
          'dl',
          { class: 'stats' },
          h('dt', {}, 'Built'),
          h('dd', {}, `${relativeTime(g.builtAt)} in ${g.duration}`),
          h('dt', {}, 'Channels with data'),
          h('dd', {}, `${formatCount(g.matched)} of ${formatCount(g.channels)}`),
          h('dt', {}, 'Programmes'),
          h('dd', {}, formatCount(g.programmes)),
        )
      : h('p', { class: 'muted' }, 'Not built yet. It builds after the first refresh and whenever the lineup changes.'),
    errors.length > 0 &&
      h('details', {}, h('summary', {}, `${errors.length} guide${errors.length === 1 ? '' : 's'} could not be read`), h('ul', { class: 'errors' }, errors.map(([url, err]) => h('li', {}, h('code', {}, url), ` ${err}`)))),
    h(
      'menu',
      {},
      h('button', { onclick: () => api.buildGuide().then(() => toast('Rebuilding the guide…')) }, 'Rebuild now'),
      h('button', { onclick: () => navigate('lineup', {}) }, 'See per-channel matches'),
    ),
  );

  replace(
    root,
    h(
      'section',
      { class: 'card' },
      h('h2', {}, 'Media server URLs'),
      urlRow('M3U playlist', '/playlist.m3u', 'Jellyfin: Dashboard → Live TV → Tuner Devices → add M3U Tuner'),
      tc.available && [
        urlRow('Test: all transcoded', '/playlist.m3u?mode=transcode', 'Every channel through this server’s transcoder, whatever the setting'),
        urlRow('Test: all direct', '/playlist.m3u?mode=direct', 'Every channel straight from its source, for comparison'),
      ],
      urlRow('XMLTV guide', '/guide.xml', 'Jellyfin: Dashboard → Live TV → TV Guide Data Providers → add XMLTV'),
      urlRow('XMLTV guide (gzip)', '/guide.xml.gz', 'For clients that want a compressed file'),
      h(
        'p',
        { class: 'muted small' },
        'Use an address your media server can reach (not localhost if it runs in another container). Channels are matched to the guide by tvg-id, so no manual mapping is needed in Jellyfin.',
        tc.available && ' The test playlists can be added as extra tuners to compare playback without changing the setting below; per-channel choices (Lineup → Edit) still apply.',
      ),
    ),
    guideBox,
    form,
  );
}
