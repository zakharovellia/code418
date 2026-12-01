import { useState } from 'react';
import { api, type State } from '../api';
import { Badge, Dot, age, usd } from '../ui';

interface Row {
  key: string;
  type: 'GATE' | 'SECRET' | 'BUDGET' | 'FAILED' | 'PR' | 'MERGED' | 'ABORTED' | 'SPLIT';
  task: string;
  gist: string;
  status: string;
  color: string;
  review: string;
  since: number;
  cost: number;
  session?: string;
  taskKey?: string;
  budget?: number;
  retryKey?: string;
}

const TYPE_COLOR: Record<Row['type'], string> = {
  GATE: 'var(--amber)',
  SECRET: 'var(--amber)',
  BUDGET: 'var(--amber)',
  FAILED: 'var(--red)',
  PR: 'var(--blue)',
  MERGED: 'var(--green)',
  ABORTED: 'var(--dim)',
  SPLIT: 'var(--purple)',
};

// A finished task must stay reachable from somewhere: the rail only lists unfinished work, so anything
// closed lives here. The cap keeps the table readable on a long-running instance.
const FINISHED_LIMIT = 50;

export default function ReviewTab({
  state,
  onOpen,
  showToast,
  onChanged,
}: {
  state: State;
  onOpen: (session: string) => void;
  showToast: (t: string, err?: boolean) => void;
  onChanged: () => void;
}) {
  const taskOf = (k: string) => state.tasks.find(t => t.key === k);
  const rows: Row[] = [];
  const withQuestion = new Set<string>();

  for (const q of state.questions) {
    const t = taskOf(q.task_key);
    withQuestion.add(q.task_key);
    const type = ({ decision: 'GATE', secret: 'SECRET', budget: 'BUDGET', failed: 'FAILED' } as const)[q.kind];
    rows.push({
      key: q.key,
      type,
      task: `${q.task_key} · ${t?.repo ?? ''}`,
      gist: q.kind === 'secret' ? `секрет ${q.secret_name ?? ''}` : q.text,
      status: q.kind === 'secret' ? 'ждёт ввода' : 'ждёт человека',
      color: q.kind === 'failed' ? 'var(--red)' : 'var(--amber)',
      review: '—',
      since: q.created_at,
      cost: t?.spent_usd ?? 0,
      session: q.session_id,
      taskKey: q.kind === 'budget' && q.text.startsWith('Daily budget') ? undefined : q.task_key,
      budget: t?.budget_usd,
      retryKey: q.kind === 'failed' ? q.task_key : undefined,
    });
  }
  for (const t of state.tasks) {
    if (t.state === 'failed' && !withQuestion.has(t.key)) {
      rows.push({
        key: t.key, type: 'FAILED', task: `${t.key} · ${t.repo}`, gist: firstLine(t.last_report) || t.title,
        status: `failed · ${t.attempts} попытки`, color: 'var(--red)', review: '—', since: t.updated_at, cost: t.spent_usd,
        taskKey: t.key, budget: t.budget_usd, retryKey: t.key,
      });
    }
  }
  for (const t of state.tasks) {
    if (t.state === 'review') {
      rows.push({
        key: t.key, type: 'PR', task: `${t.key} · ${t.repo}`, gist: firstLine(t.last_report) || t.branch || t.title,
        status: 'ждёт ревью координатора', color: 'var(--blue)', review: '…', since: t.updated_at, cost: t.spent_usd,
        session: state.agents.find(a => a.task_key === t.key)?.session_id,
      });
    }
  }
  const finished = state.tasks
    .filter(t => t.state === 'merged' || t.state === 'aborted' || t.state === 'split')
    .sort((a, b) => b.updated_at - a.updated_at)
    .slice(0, FINISHED_LIMIT);
  for (const t of finished) {
    const common = {
      key: t.key, task: `${t.key} · ${t.repo}`, since: t.updated_at, cost: t.spent_usd,
      gist: firstLine(t.last_report) || t.title,
    };
    if (t.state === 'merged') {
      rows.push({
        ...common, type: 'MERGED', color: 'var(--green)', review: 'APPROVED', status: 'merged',
        gist: `${t.merged_sha ? t.merged_sha.slice(0, 7) + ' · ' : ''}${common.gist}`,
      });
    } else if (t.state === 'aborted') {
      rows.push({ ...common, type: 'ABORTED', color: 'var(--dim)', review: '—', status: 'остановлена', taskKey: t.key, budget: t.budget_usd, retryKey: t.key });
    } else {
      rows.push({ ...common, type: 'SPLIT', color: 'var(--purple)', review: '—', status: `разбита · ${t.attempts} попытки` });
    }
  }

  const nQ = state.questions.filter(q => q.kind !== 'secret').length;
  const nS = state.questions.filter(q => q.kind === 'secret').length;
  const nPR = rows.filter(r => r.type === 'PR').length;
  const nM = rows.filter(r => r.type === 'MERGED').length;
  const nClosed = rows.filter(r => r.type === 'ABORTED' || r.type === 'SPLIT').length;

  const retry = async (key: string) => {
    try {
      await api.retryTask(key);
      showToast(`${key}: возвращена в очередь`);
      onChanged();
    } catch (e) {
      showToast(`${key}: ${(e as Error).message}`, true);
    }
  };

  const [editing, setEditing] = useState<string | null>(null);
  const [budgetInput, setBudgetInput] = useState('');
  const [budgetBusy, setBudgetBusy] = useState(false);
  const saveBudget = async (key: string) => {
    const v = Number(budgetInput);
    if (!Number.isFinite(v) || v <= 0) return showToast('бюджет: введите число больше 0', true);
    setBudgetBusy(true);
    try {
      const t = await api.putTaskBudget(key, v);
      showToast(`${t.key}: бюджет $${t.budget_usd}`);
      setEditing(null);
      onChanged();
    } catch (e) {
      showToast(`${key}: ${(e as Error).message}`, true);
    } finally {
      setBudgetBusy(false);
    }
  };

  return (
    <div className="tabpage">
      <div className="tabhead">
        <span>REVIEW · очередь решений и PR</span>
        <span>
          {nQ} вопрос · {nS} секрет · {nPR} PR на ревью · {nM} смерджен · {nClosed} закрыто иначе
        </span>
      </div>
      <table className="tbl">
        <thead>
          <tr>
            <th>#</th>
            <th>ТИП</th>
            <th>ЗАДАЧА</th>
            <th className="r">СУТЬ</th>
            <th className="r">СОСТОЯНИЕ</th>
            <th className="r">РЕВЬЮ</th>
            <th className="r">ВОЗРАСТ</th>
            <th className="r">$</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) => (
            <tr key={`${r.type}-${r.key}`} className={r.session ? 'clickable' : ''} onClick={() => r.session && onOpen(r.session)}>
              <td className="dimtext">{i + 1}</td>
              <td>
                <Badge color={TYPE_COLOR[r.type]}>{r.type}</Badge>
              </td>
              <td className="b">{r.task}</td>
              <td className="r dimtext gist" title={r.gist}>
                {r.gist}
              </td>
              <td className="r" style={{ color: r.color }} onClick={editing === r.taskKey ? e => e.stopPropagation() : undefined}>
                <Dot color={r.color} /> {r.status}
                {r.retryKey && editing !== r.taskKey && (
                  <>
                    <button
                      className="btn small"
                      onClick={e => {
                        e.stopPropagation();
                        void retry(r.retryKey!);
                      }}
                    >
                      retry
                    </button>{' '}
                  </>
                )}
                {r.taskKey && editing !== r.taskKey && (
                  <button
                    className="btn small"
                    onClick={e => {
                      e.stopPropagation();
                      setEditing(r.taskKey!);
                      setBudgetInput('');
                    }}
                  >
                    $
                  </button>
                )}
                {r.taskKey && editing === r.taskKey && (
                  <>
                    <input
                      type="number"
                      min={0.1}
                      step="any"
                      autoFocus
                      value={budgetInput}
                      style={{ width: 72 }}
                      onClick={e => e.stopPropagation()}
                      onChange={e => setBudgetInput(e.target.value)}
                      onKeyDown={e => {
                        e.stopPropagation();
                        if (e.key === 'Enter') void saveBudget(r.taskKey!);
                        if (e.key === 'Escape') setEditing(null);
                      }}
                    />{' '}
                    <button
                      className="btn small"
                      disabled={budgetBusy}
                      onClick={e => {
                        e.stopPropagation();
                        void saveBudget(r.taskKey!);
                      }}
                    >
                      ok
                    </button>
                  </>
                )}
              </td>
              <td className={`r ${r.review === 'APPROVED' ? 'green' : 'dimtext'}`}>{r.review}</td>
              <td className="r dimtext">{age(r.since)}</td>
              <td className="r b">
                {usd(r.cost)}
                {r.budget ? ` / ${usd(r.budget)}` : ''}
              </td>
            </tr>
          ))}
          {rows.length === 0 && (
            <tr>
              <td colSpan={8} className="dimtext">
                нечего решать · открытых вопросов и PR нет
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </div>
  );
}

function firstLine(s: string | null): string {
  return (s ?? '').split('\n')[0].trim();
}
