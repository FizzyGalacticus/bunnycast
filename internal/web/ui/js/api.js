// JSON API client.
import { toQuery } from './format.js';

async function request(method, path, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  if (res.status === 204 || res.status === 202) {
    const text = await res.text();
    return text ? JSON.parse(text) : null;
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `${res.status} ${res.statusText}`);
  return data;
}

export const api = {
  status: () => request('GET', '/api/status'),
  channels: (params) => request('GET', `/api/channels${toQuery(params)}`),
  facets: (nsfw = '') => request('GET', `/api/facets${toQuery({ nsfw })}`),
  lineup: () => request('GET', '/api/lineup'),
  addToLineup: (ids) => request('POST', '/api/lineup', { ids }),
  removeFromLineup: (ids) => request('POST', '/api/lineup/remove', { ids }),
  reorderLineup: (ids) => request('PUT', '/api/lineup/order', { ids }),
  updateLineupEntry: (id, override) => request('PUT', `/api/lineup/${encodeURIComponent(id)}`, override),
  sources: () => request('GET', '/api/sources'),
  addSource: (src) => request('POST', '/api/sources', src),
  setSourceEnabled: (id, enabled) => request('PATCH', `/api/sources/${encodeURIComponent(id)}`, { enabled }),
  deleteSource: (id) => request('DELETE', `/api/sources/${encodeURIComponent(id)}`),
  refresh: (sources = []) => request('POST', '/api/refresh', { sources }),
  buildGuide: () => request('POST', '/api/guide'),
  check: (ids = []) => request('POST', '/api/check', { ids }),
  settings: () => request('GET', '/api/settings'),
  saveSettings: (s) => request('PUT', '/api/settings', s),
  logs: (params) => request('GET', `/api/logs${toQuery(params)}`),
  clearLogs: () => request('DELETE', '/api/logs'),
  logRetention: () => request('GET', '/api/logs/retention'),
  saveLogRetention: (r) => request('PUT', '/api/logs/retention', r),
  resetLogRetention: () => request('DELETE', '/api/logs/retention'),
};
