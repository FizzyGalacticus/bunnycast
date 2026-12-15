// Pure helpers shared by the views. No DOM access, so they run under Node's
// test runner.

/** Builds a query string from params, skipping empty values. Arrays repeat. */
export function toQuery(params) {
  const q = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === '' || value === false) continue;
    if (Array.isArray(value)) {
      for (const v of value) if (v !== '') q.append(key, v);
      continue;
    }
    q.append(key, value === true ? '1' : String(value));
  }
  const s = q.toString();
  return s ? `?${s}` : '';
}

/** Splits "#/browse?q=x" into a view name and its parameters. */
export function parseHash(hash) {
  const raw = (hash || '').replace(/^#\/?/, '');
  const [path, query = ''] = raw.split('?');
  const params = {};
  for (const [k, v] of new URLSearchParams(query)) params[k] = v;
  return { view: path || 'browse', params };
}

/** Formats "x ago" for a date, relative to now. */
export function relativeTime(date, now = new Date()) {
  if (!date) return 'never';
  const then = date instanceof Date ? date : new Date(date);
  if (Number.isNaN(then.getTime()) || then.getFullYear() < 2000) return 'never';
  const secs = Math.round((now - then) / 1000);
  if (secs < 45) return 'just now';
  const units = [
    ['day', 86400],
    ['hour', 3600],
    ['minute', 60],
  ];
  for (const [unit, size] of units) {
    const n = Math.floor(secs / size);
    if (n >= 1) return `${n} ${unit}${n === 1 ? '' : 's'} ago`;
  }
  return `${secs} seconds ago`;
}

/** Groups thousands: 12345 -> "12,345". */
export function formatCount(n) {
  return Number(n || 0).toLocaleString('en-US');
}

/** The coarse quality class used for badges, mirroring the server's buckets. */
export function qualityBucket(height) {
  if (height >= 2160) return '4K';
  if (height >= 1080) return '1080p';
  if (height >= 720) return '720p';
  if (height > 0) return 'SD';
  return '';
}

/** Turns an ISO 3166 alpha-2 code into its flag emoji. */
export function flag(code) {
  if (!/^[A-Za-z]{2}$/.test(code || '')) return '';
  return String.fromCodePoint(...[...code.toUpperCase()].map((c) => 0x1f1e6 + c.charCodeAt(0) - 65));
}

/** Text describing a page of results, e.g. "101–200 of 1,234". */
export function pageLabel(offset, count, total) {
  if (!total) return 'No channels';
  return `${formatCount(offset + 1)}–${formatCount(offset + count)} of ${formatCount(total)}`;
}

/** Moves the item at index from to index to, returning a new array. */
export function move(list, from, to) {
  const out = list.slice();
  if (from < 0 || from >= out.length || to < 0 || to >= out.length) return out;
  const [item] = out.splice(from, 1);
  out.splice(to, 0, item);
  return out;
}

/** Splits a textarea's lines into trimmed, non-empty strings. */
export function lines(text) {
  return (text || '')
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);
}

/** Mirrors transcode.Compatible: true unless a probed codec isn't H.264/AAC. */
export function compatibleCodecs(codecs = '') {
  return codecs
    .split(',')
    .map((c) => c.trim().toLowerCase())
    .filter(Boolean)
    .every((c) => c.startsWith('avc1') || c.startsWith('avc3') || c.startsWith('mp4a.40'));
}

/**
 * Mirrors the server's playlist choice: whether a lineup channel goes
 * through the transcoder. The channel's own choice ('always' or 'never')
 * wins over the stream mode, and nothing transcodes without ffmpeg.
 */
export function willTranscode(mode, choice, codecs, available) {
  if (!available) return false;
  if (choice === 'always') return true;
  if (choice === 'never') return false;
  return mode === 'transcode' || (mode === 'auto' && !compatibleCodecs(codecs));
}

/** A log timestamp in local time: "14:03:21" today, "Dec 12 14:03:21" before. */
export function logTime(date, now = new Date()) {
  const pad = (n) => String(n).padStart(2, '0');
  const clock = `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
  if (date.toDateString() === now.toDateString()) return clock;
  return `${date.toLocaleString('en-US', { month: 'short' })} ${date.getDate()} ${clock}`;
}
