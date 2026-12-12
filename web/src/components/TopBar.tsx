import type { ReactNode } from 'react';
import type { State } from '../api';
import { usd } from '../ui';
import Logo from './Logo';

export default function TopBar({ state, repoFilter, connected }: { state: State | null; repoFilter: string | null; connected: boolean }) {
  const q = state?.queue ?? { queued: 0, leased: 0, gate: 0 };
  const b = state?.budget ?? { day_usd: 0, spent_today_usd: 0 };
  const pct = b.day_usd > 0 ? Math.min(100, (b.spent_today_usd / b.day_usd) * 100) : 0;
  const worktrees = (state?.agents ?? []).filter(a => a.role !== 'coordinator' && a.task_key && a.state === 'running').length;
  return (
    <div className="topbar">
      <Logo />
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
