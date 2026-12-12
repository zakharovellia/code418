import { useState, type FormEvent } from 'react';
import { api, type State, type Task } from '../api';
import { ACTIVE_STATES, FINISHED_STATES, ROLE_COLOR, TASK_STATE_COLOR, TASK_STATE_LABEL, repoColor } from '../ui';

type Filter = 'all' | 'active' | 'gate';

interface Props {
  state: State | null;
  repoFilter: string | null;
  setRepoFilter: (r: string | null) => void;
  newTaskOpen: boolean;
  setNewTaskOpen: (b: boolean) => void;
  showToast: (t: string, err?: boolean) => void;
  onCreated: () => void;
  onTaskClick: (key: string) => void;
}

export default function LeftRail(p: Props) {
  const [filter, setFilter] = useState<Filter>('all');
  const s = p.state;
  const repos = s?.repos ?? [];
  // left list: unfinished tasks (incl. failed); merged/aborted/split live in REVIEW
  const open = (s?.tasks ?? []).filter(t => !FINISHED_STATES.includes(t.state));
  const inRepo = open.filter(t => !p.repoFilter || t.repo === p.repoFilter);
  const counts = {
    all: inRepo.length,
    active: inRepo.filter(t => ACTIVE_STATES.includes(t.state)).length,
    gate: inRepo.filter(t => t.state === 'gate').length,
  };
  const shown = inRepo
    .filter(t => (filter === 'all' ? true : filter === 'active' ? ACTIVE_STATES.includes(t.state) : t.state === 'gate'))
    .sort((a, b) => order(a) - order(b) || a.priority - b.priority || a.created_at - b.created_at);

  const agents = s?.agents ?? [];
  const working = agents.filter(a => a.state === 'running');
  const waiting = agents.filter(a => a.waiting_human).length;
  const byRole = (r: string) => working.filter(a => a.role === r).length;
  const slots = s?.slots ?? { used: 0, total: 0 };

  return (
    <aside className="rail">
      <div className="railhead">
        <span>ПРОЕКТЫ</span>
        <span>{repos.length}</span>
      </div>
      <div className="projects">
        <button className={`proj ${p.repoFilter === null ? 'on' : ''}`} onClick={() => p.setRepoFilter(null)}>
          <span className="sq" style={{ borderColor: '#e5e9f0', background: '#e5e9f0' }} />
          Все репозитории <span className="n">{open.length}</span>
        </button>
        {repos.map(r => (
          <button key={r} className={`proj ${p.repoFilter === r ? 'on' : ''}`} onClick={() => p.setRepoFilter(r)}>
            <span className="sq" style={{ borderColor: repoColor(repos, r) }} />
            {r} <span className="n">{open.filter(t => t.repo === r).length}</span>
          </button>
        ))}
      </div>
      <div className="railhead">
        <span>SQLITE · TASKS</span>
        <span>WAL · API + :task</span>
      </div>
      <div className="tasklist">
        {shown.length === 0 && (
          <div className="tcard">
            <div className="tmeta">
              <span className="sq" style={{ borderColor: 'var(--pink)' }} />
              {open.length === 0 ? 'очередь пуста' : 'нет задач под фильтр'}
            </div>
            <div className="ttitle">
              {open.length === 0 && (s?.tasks ?? []).length > 0
                ? 'Все задачи закрыты — история во вкладке REVIEW'
                : 'Поставьте задачу: :task или POST /tasks'}
            </div>
          </div>
        )}
        {shown.map(t => (
          <TaskCard key={t.key} t={t} repos={repos} onClick={() => p.onTaskClick(t.key)} />
        ))}
      </div>
      <div className="pills">
        {(['all', 'active', 'gate'] as Filter[]).map(f => (
          <button key={f} className={`pill ${filter === f ? 'on' : ''}`} onClick={() => setFilter(f)}>
            {{ all: 'Все', active: 'Активные', gate: 'Gate' }[f]} {counts[f]}
          </button>
        ))}
      </div>
      <div className="summary">
        {working.length} агентов в работе · {s?.queue.queued ?? 0} в очереди · {waiting ? `${waiting} ждёт человека` : 'никто не ждёт'}
      </div>
      <div className="railhead flat">
        <span>СЛОТЫ</span>
        <span className="txt">
          {slots.used} / {slots.total}
        </span>
      </div>
      <div className="slots">
        <span className="slot" style={{ ['--c' as string]: ROLE_COLOR.coordinator }}>coord {byRole('coordinator')}</span>
        <span className="slot" style={{ ['--c' as string]: ROLE_COLOR.worker }}>worker {byRole('worker')}</span>
        <span className="slot free">своб. {Math.max(0, slots.total - slots.used)}</span>
      </div>
      <div className="grow" />
      {p.newTaskOpen && s && (
        <NewTaskForm
          repos={repos}
          defaultRepo={p.repoFilter ?? repos[0] ?? ''}
          onClose={() => p.setNewTaskOpen(false)}
          showToast={p.showToast}
          onCreated={p.onCreated}
        />
      )}
      <button className="newtask" onClick={() => p.setNewTaskOpen(!p.newTaskOpen)}>
        <span>+ Новая задача</span>
        <span className="dimtext">[:task]</span>
      </button>
    </aside>
  );
}

function order(t: Task) {
  return { gate: 0, failed: 1, running: 2, review: 3, queued: 4 }[t.state as string] ?? 5;
}

function TaskCard({ t, repos, onClick }: { t: Task; repos: string[]; onClick: () => void }) {
  const c = TASK_STATE_COLOR[t.state];
  const ext = t.source !== 'cli' && t.source !== 'ui';
  const atts = t.attachments_count ?? 0;
  const strong = t.state === 'gate' || t.state === 'failed';
  return (
    <div
      className={`tcard ${strong ? 'strong' : ''}`}
      style={{ ['--c' as string]: c, borderLeftColor: t.state === 'queued' ? undefined : c }}
      onClick={onClick}
      title={t.body || t.title}
    >
      <div className="tmeta">
        <span className="sq" style={{ borderColor: repoColor(repos, t.repo) }} />
        {t.key} · {t.repo}
        {ext && <> · API</>}
        {!!atts && <span title="приложенные файлы"> · 📎 {atts}</span>}
        <span className="tstate" style={{ color: c }}>
          {t.state !== 'queued' && `P${t.priority} `}
          {TASK_STATE_LABEL[t.state]}
        </span>
      </div>
      <div className="ttitle">{t.title}</div>
    </div>
  );
}

function NewTaskForm(p: {
  repos: string[];
  defaultRepo: string;
  onClose: () => void;
  showToast: (t: string, err?: boolean) => void;
  onCreated: () => void;
}) {
  const [repo, setRepo] = useState(p.defaultRepo);
  const [title, setTitle] = useState('');
  const [body, setBody] = useState('');
  const [priority, setPriority] = useState(3);
  const [budget, setBudget] = useState('');
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!repo || !title.trim()) return;
    setBusy(true);
    try {
      const t = await api.createTask({
        repo,
        title: title.trim(),
        body: body.trim() || undefined,
        priority,
        budget_usd: budget ? Number(budget) : undefined,
      });
      p.showToast(`${t.key} поставлена в очередь · ${t.repo}`);
      p.onCreated();
      p.onClose();
    } catch (err) {
      p.showToast(`POST /api/tasks: ${(err as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="newtaskform" onSubmit={submit} onKeyDown={e => e.key === 'Escape' && p.onClose()}>
      <div className="formhead">
        НОВАЯ ЗАДАЧА <button type="button" className="x" onClick={p.onClose}>×</button>
      </div>
      <select value={repo} onChange={e => setRepo(e.target.value)} required>
        {p.repos.length === 0 && <option value="">нет репозиториев — добавьте в PROVIDERS</option>}
        {p.repos.map(r => (
          <option key={r}>{r}</option>
        ))}
      </select>
      <input autoFocus placeholder="заголовок" value={title} onChange={e => setTitle(e.target.value)} required />
      <textarea placeholder="описание (необязательно)" rows={4} value={body} onChange={e => setBody(e.target.value)} />
      <div className="row">
        <label>
          P
          <select value={priority} onChange={e => setPriority(Number(e.target.value))}>
            {[1, 2, 3, 4].map(n => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
        </label>
        <label>
          $
          <input type="number" min="0" step="0.1" placeholder="бюджет" value={budget} onChange={e => setBudget(e.target.value)} />
        </label>
        <button className="btn primary" disabled={busy || !repo || !title.trim()}>
          {busy ? '…' : 'Создать'}
        </button>
      </div>
    </form>
  );
}
