// Per-session log buffers: initial GET /api/log, then SSE `log` events appended.
// A gap in event ids means the server dropped lines for a slow subscriber; we refetch from the last id.
import { useEffect, useSyncExternalStore } from 'react';
import { api, type LogLine } from './api';

const MAX = 500;
const MAX_SESSIONS = 60;
const buffers = new Map<string, LogLine[]>();
const loaded = new Set<string>();
const lastIds = new Map<string, number>();
const catchingUp = new Set<string>();
const active = new Map<string, number>();
const subs = new Set<() => void>();
const EMPTY: LogLine[] = [];

function notify() {
  subs.forEach(f => f());
}

function merge(a: LogLine[], b: LogLine[]): LogLine[] {
  const seen = new Set(a.map(l => l.id));
  const out = a.concat(b.filter(l => !seen.has(l.id)));
  out.sort((x, y) => x.id - y.id);
  return out.length > MAX ? out.slice(-MAX) : out;
}

function note(session: string, lines: LogLine[]) {
  let cur = lastIds.get(session) ?? 0;
  for (const l of lines) if (l.id > cur) cur = l.id;
  lastIds.set(session, cur);
}

// touch keeps the buffers map in least-recently-used order and drops an idle session when the map is full.
function touch(session: string) {
  const cur = buffers.get(session);
  if (cur === undefined) return;
  buffers.delete(session);
  buffers.set(session, cur);
  if (buffers.size <= MAX_SESSIONS) return;
  for (const key of buffers.keys()) {
    if (active.has(key)) continue;
    buffers.delete(key);
    loaded.delete(key);
    lastIds.delete(key);
    break;
  }
}

async function load(session: string) {
  if (loaded.has(session)) return;
  loaded.add(session);
  try {
    const lines = await api.log(session, 200);
    buffers.set(session, merge(lines, buffers.get(session) ?? []));
    note(session, lines);
    notify();
  } catch {
    loaded.delete(session); // retry on next mount
  }
}

async function catchUp(session: string) {
  if (catchingUp.has(session)) return;
  catchingUp.add(session);
  try {
    const since = lastIds.get(session) ?? 0;
    const lines = await api.log(session, MAX, since);
    if (lines.length) {
      buffers.set(session, merge(buffers.get(session) ?? [], lines));
      note(session, lines);
      notify();
    }
  } catch {
    /* the next event or a periodic refresh retries */
  } finally {
    catchingUp.delete(session);
  }
}

export function pushLog(l: LogLine) {
  if (!l.session_id) return;
  const session = l.session_id;
  const cur = lastIds.get(session) ?? 0;
  if (cur > 0 && l.id > cur + 1) void catchUp(session); // lines were dropped while the SSE buffer was full
  buffers.set(session, merge(buffers.get(session) ?? [], [l]));
  touch(session);
  note(session, [l]);
  notify();
}

function subscribe(f: () => void) {
  subs.add(f);
  return () => {
    subs.delete(f);
  };
}

export function useSessionLog(session: string | null): LogLine[] {
  useEffect(() => {
    if (!session) return;
    active.set(session, (active.get(session) ?? 0) + 1);
    void load(session);
    return () => {
      const n = (active.get(session) ?? 1) - 1;
      if (n > 0) active.set(session, n);
      else active.delete(session);
    };
  }, [session]);
  return useSyncExternalStore(subscribe, () => (session ? buffers.get(session) ?? EMPTY : EMPTY));
}
