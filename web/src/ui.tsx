// Shared helpers: formatting, colours, small presentational pieces.
import type { ReactNode } from 'react';
import type { Agent, LogLine, Role, Task } from './api';

export const PER_PAGE = 4;

/** waiting_human first, then coordinator, then by started_at. */
export function sortAgents(agents: Agent[]): Agent[] {
  return [...agents].sort(
    (a, b) =>
      Number(b.waiting_human) - Number(a.waiting_human) ||
      Number(b.role === 'coordinator') - Number(a.role === 'coordinator') ||
      a.started_at - b.started_at,
  );
}

export function mainTabLabel(page: number) {
  return page === 0 ? 'MAIN' : `MAIN·${page + 1}`;
}


export const ROLE_COLOR: Record<Role, string> = {
  coordinator: 'var(--purple)',
  worker: 'var(--green)',
};

export const ROLE_SHORT: Record<Role, string> = { coordinator: 'COORD', worker: 'WORKER' };

const REPO_COLORS = ['#f472b6', '#a3e635', '#818cf8', '#fb923c', '#22d3ee', '#facc15', '#c084fc', '#34d399'];
export function repoColor(repos: string[], repo: string): string {
  const i = repos.indexOf(repo);
  if (i >= 0) return REPO_COLORS[i % REPO_COLORS.length];
  let h = 0;
  for (const c of repo) h = (h * 31 + c.charCodeAt(0)) >>> 0;
  return REPO_COLORS[h % REPO_COLORS.length];
}

export const TASK_STATE_COLOR: Record<Task['state'], string> = {
  queued: 'var(--dim)',
  running: 'var(--green)',
  review: 'var(--blue)',
  gate: 'var(--amber)',
  merged: 'var(--green)',
  failed: 'var(--red)',
  aborted: 'var(--dim)',
  split: 'var(--purple)',
};

export const TASK_STATE_LABEL: Record<Task['state'], string> = {
  queued: 'queued',
  running: 'running',
  review: 'reviewing',
  gate: 'gate',
  merged: 'merged',
  failed: 'failed',
  aborted: 'aborted',
  split: 'split',
};

export const ACTIVE_STATES: Task['state'][] = ['running', 'review', 'gate'];
export const FINISHED_STATES: Task['state'][] = ['merged', 'aborted', 'split'];

export function Badge({ color, children }: { color: string; children: ReactNode }) {
  return (
    <span className="badge" style={{ color, ['--c' as string]: color }}>
      {children}
    </span>
  );
}

export function RoleBadge({ agent }: { agent: Agent }) {
  if (agent.waiting_human) return <Badge color="var(--amber)">gate</Badge>;
  return <Badge color={ROLE_COLOR[agent.role]}>{agent.role}</Badge>;
}

export function Dot({ color }: { color: string }) {
  return <span className="dot" style={{ background: color }} />;
}

export const usd = (n: number) => `$${n.toFixed(2)}`;

export function kfmt(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1).replace(/\.0$/, '')}M`;
  if (n >= 1000) return `${Math.round(n / 1000)}k`;
  return String(n);
}

export function hms(ts: number): string {
  const d = new Date(ts);
  return [d.getHours(), d.getMinutes(), d.getSeconds()].map(x => String(x).padStart(2, '0')).join(':');
}

export function age(ts: number): string {
  const s = Math.max(0, Math.round((Date.now() - ts) / 1000));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.round(s / 60)}m`;
  if (s < 86400) return `${Math.round(s / 3600)}h`;
  return `${Math.round(s / 86400)}d`;
}

/** Strips the provider prefix of a model ref for display: "openrouter/z-ai/glm-4.6" → "glm-4.6". */
export function shortModel(ref: string): string {
  const parts = ref.split('/');
  return parts[parts.length - 1] || ref;
}

function tagColor(tag: string): string {
  const t = tag.toLowerCase();
  if (/fail|error|attempt|reject|changes|denied/.test(t)) return 'var(--red)';
  if (/escalate_model/.test(t)) return 'var(--purple)';
  if (/escalate|request_secret|notify|gate|budget|steer|question/.test(t)) return 'var(--amber)';
  if (/approved|saved|merged|handoff|settled|verify|answered|secret|done|pass/.test(t)) return 'var(--green)';
  return 'var(--purple)';
}

const TOOL_WORDS = /^(call|read|edit|write|bash|grep|glob|ls|load_skill|fetch)\b/;

/** One log line, coloured like the design: bracketed tag, tool verb, `stdout:` prefix. */
export function LogRow({ line }: { line: LogLine }) {
  const { text, kind } = line;
  let head: ReactNode = null;
  let rest = text;
  let restClass = '';
  const tag = text.match(/^\[[^\]]+\]/);
  if (tag) {
    head = <span style={{ color: tagColor(tag[0]) }}>{tag[0]}</span>;
    rest = text.slice(tag[0].length);
  } else if (TOOL_WORDS.test(text) || kind === 'tool') {
    const w = text.match(/^\S+/)?.[0] ?? '';
    head = <span style={{ color: 'var(--blue)' }}>{w}</span>;
    rest = text.slice(w.length);
  } else if (/^(stdout|stderr):/.test(text)) {
    const w = text.match(/^\S+/)![0];
    head = <span style={{ color: w === 'stderr:' ? 'var(--red)' : 'var(--green)' }}>{w}</span>;
    rest = text.slice(w.length);
  } else if (kind !== 'text' && kind !== 'result') {
    head = <span style={{ color: tagColor(kind) }}>[{kind}]</span>;
    rest = ' ' + text;
  }
  if (kind === 'error') restClass = 'err';
  if (kind === 'hint') restClass = 'dimtext';
  return (
    <div className="logline">
      <span className="ts">{hms(line.ts)} </span>
      {head}
      <span className={restClass}>{rest}</span>
    </div>
  );
}
