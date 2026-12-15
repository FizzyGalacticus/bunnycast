import { test } from 'node:test';
import assert from 'node:assert/strict';
import { toQuery, parseHash, relativeTime, formatCount, qualityBucket, flag, pageLabel, move, lines, compatibleCodecs, willTranscode, logTime } from '../ui/js/format.js';

test('toQuery skips empty values and repeats arrays', () => {
  assert.equal(toQuery({ q: 'cnn news', a: '', b: null, c: false, d: true, n: 0, l: ['eng', 'spa'] }), '?q=cnn+news&d=1&n=0&l=eng&l=spa');
  assert.equal(toQuery({}), '');
});

test('parseHash reads the view and parameters', () => {
  assert.deepEqual(parseHash('#/lineup?x=1&q=a%20b'), { view: 'lineup', params: { x: '1', q: 'a b' } });
  assert.deepEqual(parseHash(''), { view: 'browse', params: {} });
  assert.deepEqual(parseHash('#/'), { view: 'browse', params: {} });
});

test('relativeTime', () => {
  const now = new Date('2026-12-14T12:00:00Z');
  assert.equal(relativeTime('2026-12-14T11:59:50Z', now), 'just now');
  assert.equal(relativeTime('2026-12-14T11:58:00Z', now), '2 minutes ago');
  assert.equal(relativeTime('2026-12-14T11:00:00Z', now), '1 hour ago');
  assert.equal(relativeTime('2026-12-12T12:00:00Z', now), '2 days ago');
  assert.equal(relativeTime('0001-01-01T00:00:00Z', now), 'never');
  assert.equal(relativeTime(null, now), 'never');
});

test('formatCount', () => {
  assert.equal(formatCount(1234567), '1,234,567');
  assert.equal(formatCount(undefined), '0');
});

test('qualityBucket mirrors the server', () => {
  assert.equal(qualityBucket(2160), '4K');
  assert.equal(qualityBucket(1080), '1080p');
  assert.equal(qualityBucket(720), '720p');
  assert.equal(qualityBucket(480), 'SD');
  assert.equal(qualityBucket(0), '');
});

test('flag', () => {
  assert.equal(flag('us'), '🇺🇸');
  assert.equal(flag('USA'), '');
  assert.equal(flag(''), '');
});

test('pageLabel', () => {
  assert.equal(pageLabel(100, 100, 1234), '101–200 of 1,234');
  assert.equal(pageLabel(0, 0, 0), 'No channels');
});

test('move', () => {
  assert.deepEqual(move(['a', 'b', 'c'], 0, 2), ['b', 'c', 'a']);
  assert.deepEqual(move(['a', 'b', 'c'], 2, 0), ['c', 'a', 'b']);
  assert.deepEqual(move(['a', 'b'], 0, 5), ['a', 'b']);
});

test('lines', () => {
  assert.deepEqual(lines(' a \n\n b\r\nc '), ['a', 'b', 'c']);
  assert.deepEqual(lines(''), []);
});

test('compatibleCodecs mirrors the server', () => {
  assert.equal(compatibleCodecs(''), true);
  assert.equal(compatibleCodecs(undefined), true);
  assert.equal(compatibleCodecs('avc1.64001f, mp4a.40.2'), true);
  assert.equal(compatibleCodecs('hvc1.1,mp4a.40.2'), false);
  assert.equal(compatibleCodecs('avc1.4d401f,ac-3'), false);
});

test('willTranscode: per-channel choice wins, only with ffmpeg', () => {
  assert.equal(willTranscode('direct', '', 'hvc1', true), false);
  assert.equal(willTranscode('direct', 'always', '', true), true);
  assert.equal(willTranscode('transcode', 'never', '', true), false);
  assert.equal(willTranscode('transcode', '', '', true), true);
  assert.equal(willTranscode('auto', '', 'hvc1.1', true), true);
  assert.equal(willTranscode('auto', '', 'avc1.64001f', true), false);
  assert.equal(willTranscode('transcode', 'always', '', false), false);
});

test('logTime shows the date only for earlier days', () => {
  const now = new Date(2026, 11, 14, 18, 0, 0);
  assert.equal(logTime(new Date(2026, 11, 14, 9, 5, 7), now), '09:05:07');
  assert.equal(logTime(new Date(2026, 11, 12, 23, 59, 1), now), 'Dec 12 23:59:01');
});
