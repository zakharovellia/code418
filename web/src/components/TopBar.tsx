import type { ReactNode } from 'react';
import type { State } from '../api';
import { usd } from '../ui';

export default function TopBar({ state, repoFilter, connected }: { state: State | null; repoFilter: string | null; connected: boolean }) {
  const q = state?.queue ?? { queued: 0, leased: 0, gate: 0 };
  const b = state?.budget ?? { day_usd: 0, spent_today_usd: 0 };
  const pct = b.day_usd > 0 ? Math.min(100, (b.spent_today_usd / b.day_usd) * 100) : 0;
  const worktrees = (state?.agents ?? []).filter(a => a.role !== 'coordinator' && a.task_key && a.state === 'running').length;
  return (
    <div className="topbar">
      <div className="logo">
        <svg width="20" height="14" viewBox="0 0 20 14" aria-hidden>
          <path d="M2 5h12v3a5 5 0 0 1-5 5H7a5 5 0 0 1-5-5z" fill="#e5e9f0" />
          <path d="M14 6h2a2 2 0 0 1 0 4h-2" stroke="#e5e9f0" strokeWidth="1.5" fill="none" />
          <rect x="7" y="2" width="2" height="3" fill="#e5e9f0" />
        </svg>
        CODE<span className="amber">//418</span>
      </div>
      <Metric label="CONTAINER">
        <b>{window.location.host || 'local'}</b>
        <span className={`conn ${connected ? 'ok' : ''}`} title={connected ? 'SSE подключён' : 'SSE переподключается'} />
      </Metric>
      <Metric label="PROJECT">
        <b>{repoFilter ?? 'Все репозитории'}</b>
      </Metric>
      <Metric label="SQLITE QUEUE">
        <b>{q.queued}</b> queued · <b>{q.leased}</b> leased · <b className={q.gate ? 'amber' : ''}>{q.gate}</b>{' '}
        <span className={q.gate ? 'amber' : ''}>gate</span>
      </Metric>
      <Metric label="WORKTREES">
        <b>{worktrees}</b> mounted
      </Metric>
      <Metric label="THROUGHPUT">
        <span className="green">{Math.round(state?.tokens_per_s ?? 0)} tok/s</span>
      </Metric>
      <Metric label="BURN">
        <b>{usd(b.spent_today_usd)}</b> / {usd(b.day_usd)}
        <span className="burnbar">
          <span style={{ width: `${pct}%`, background: pct > 90 ? 'var(--red)' : pct > 70 ? 'var(--amber)' : 'var(--green)' }} />
        </span>
      </Metric>
    </div>
  );
}

function Metric({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="metric">
      <span className="mlabel">{label}</span> {children}
    </div>
  );
}
