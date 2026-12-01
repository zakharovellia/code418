import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { Agent, Question, State } from '../api';
import { useSessionLog } from '../logs';
import { LogRow, ROLE_COLOR, RoleBadge, shortModel, usd } from '../ui';

interface Props {
  agents: Agent[]; // this page, ≤ 4
  offset: number; // global index of the first pane − 1
  state: State;
  focused: string | null;
  zoom: boolean;
  onFocus: (id: string) => void;
  onZoom: (id: string) => void;
  selection: Record<string, number>;
  setSelected: (qkey: string, i: number) => void;
  onAnswer: (q: Question, text: string) => Promise<boolean>;
  onSecretMode: (q: Question) => void;
  onRestartCoordinator: () => void | Promise<void>;
}

export default function MainGrid(p: Props) {
  if (p.zoom) {
    const a = p.agents.find(x => x.session_id === p.focused);
    if (a) {
      return (
        <div className="grid zoom">
          <Pane {...p} agent={a} index={p.offset + p.agents.indexOf(a) + 1} zoomed />
        </div>
      );
    }
  }
  const free = Math.max(0, 4 - p.agents.length);
  const noTasks = p.state.tasks.length === 0;
  return (
    <div className="grid">
      {p.agents.map((a, i) => (
        <Pane key={a.session_id} {...p} agent={a} index={p.offset + i + 1} zoomed={false} />
      ))}
      {Array.from({ length: free }, (_, i) => (
        <FreePane key={`free-${i}`} index={p.offset + p.agents.length + i + 1} hint={noTasks && i === 0} />
      ))}
    </div>
  );
}

function FreePane({ index, hint }: { index: number; hint: boolean }) {
  return (
    <div className="pane free">
      <div className="phead">
        <span className="idx">{index}</span>
        <span className="badge freebadge">free</span>
        <span className="ptitle">свободно</span>
      </div>
      <div className="plog">
        <div className="activity dimtext" style={{ ['--c' as string]: 'var(--dim)' }}>
          {hint ? 'очередь пуста · :task <repo> <текст> или POST /tasks' : 'свободная панель · сюда встанет следующий агент'}
        </div>
      </div>
      <div className="pfoot" />
    </div>
  );
}

function Pane(p: Props & { agent: Agent; index: number; zoomed: boolean }) {
  const a = p.agent;
  const log = useSessionLog(a.session_id);
  const task = a.task_key ? p.state.tasks.find(t => t.key === a.task_key) : undefined;
  const q = p.state.questions.find(x => x.session_id === a.session_id);
  const failed = task?.state === 'failed';
  const focused = p.focused === a.session_id;
  const accent = failed ? 'var(--red)' : a.waiting_human ? 'var(--amber)' : ROLE_COLOR[a.role];

  const scroller = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  useLayoutEffect(() => {
    const el = scroller.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [log.length, p.zoomed]);

  const title = a.task_key
    ? `${a.task_key} · ${task?.repo ?? ''}`
    : p.state.tasks.length === 0
      ? 'очередь пуста'
      : 'координатор';
  const activityColor = failed ? 'var(--red)' : a.waiting_human ? 'var(--amber)' : ROLE_COLOR[a.role];

  const footLeft = q
    ? `gate: questions.id = ${q.key} · ${q.kind === 'secret' ? 'тип secret' : 'ждёт человека'}`
    : a.role === 'coordinator'
      ? `core: шина событий · session ${a.session_id}`
      : `session ${a.session_id}${task?.branch ? ` · branch ${task.branch}` : ''}`;
  const footRight = [
    a.pid != null ? `pgid ${a.pid}` : null,
    failed ? 'аренда снята' : a.state === 'hibernated' ? 'слот освобождён' : a.ttl_left_s != null ? `TTL ${a.ttl_left_s}s` : null,
  ]
    .filter(Boolean)
    .join(' · ');

  return (
    <div
      className={`pane ${focused ? 'focused' : ''}`}
      style={{ ['--accent' as string]: accent }}
      onClick={() => p.onFocus(a.session_id)}
      onDoubleClick={e => {
        if ((e.target as HTMLElement).closest('input,button,.qblock')) return;
        p.onZoom(a.session_id);
      }}
    >
      <div className="phead">
        <span className={`idx ${focused ? 'inv' : ''}`}>{p.index}</span>
        <RoleBadge agent={a} />
        <span className="ptitle" title={task?.title}>
          {title}
        </span>
        {p.zoomed && <span className="chip">ZOOM · [Esc] сетка 2×2</span>}
        {a.role === 'coordinator' && (
          <button
            className="chip"
            title="перезапустить координатора · чистая сессия"
            onClick={e => {
              e.stopPropagation();
              void p.onRestartCoordinator();
            }}
          >
            ↻
          </button>
        )}
        <span className="pmodel" title={a.model}>
          {a.state === 'hibernated' ? 'спит · 0 CPU' : shortModel(a.model)}
        </span>
      </div>
      <div
        className="plog"
        ref={scroller}
        onScroll={e => {
          const el = e.currentTarget;
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
        }}
      >
        {log.map(l => (
          <LogRow key={l.id} line={l} />
        ))}
        {a.activity && (
          <div className="activity" style={{ ['--c' as string]: activityColor }}>
            {a.activity}
          </div>
        )}
      </div>
      {q && (
        <QuestionBlock
          q={q}
          index={p.index}
          selected={p.selection[q.key]}
          onSelect={i => {
            p.onFocus(a.session_id);
            p.setSelected(q.key, i);
          }}
          onAnswer={t => p.onAnswer(q, t)}
          onSecretMode={() => p.onSecretMode(q)}
        />
      )}
      <div className="pfoot">
        <span className="ell">{footLeft}</span>
        <span>
          {footRight && `${footRight} · `}
          <b>{usd(a.cost_usd)}</b>
        </span>
      </div>
    </div>
  );
}

function QuestionBlock(p: {
  q: Question;
  index: number;
  selected: number | undefined;
  onSelect: (i: number) => void;
  onAnswer: (text: string) => Promise<boolean>;
  onSecretMode: () => void;
}) {
  const { q } = p;
  const [val, setVal] = useState('');
  const [busy, setBusy] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  useEffect(() => setVal(''), [q.key]);

  const send = async (text: string) => {
    if (!text || busy) return;
    setBusy(true);
    const ok = await p.onAnswer(text);
    setBusy(false);
    if (ok) setVal('');
  };

  const head = { decision: 'РЕШЕНИЕ', secret: 'СЕКРЕТ', budget: 'БЮДЖЕТ', failed: 'ОТКАЗ' }[q.kind];
  const color = q.kind === 'failed' ? 'var(--red)' : 'var(--amber)';

  if (q.kind === 'secret') {
    return (
      <div className="qblock" style={{ ['--c' as string]: color }} onClick={e => e.stopPropagation()}>
        <div className="qhead">
          <span>
            {head} · {q.key}
          </span>
          <span className="dimtext">ждёт ввода · {p.index}-я панель</span>
        </div>
        <div className="qopt">
          <span className="qn">N</span>
          <span className="qtext">{q.secret_name ?? '?'}</span>
          <span className="qtag green">только {q.task_key}</span>
        </div>
        <div className="qopt input">
          <span className="qn">V</span>
          <input
            ref={inputRef}
            type="password"
            autoComplete="new-password"
            spellCheck={false}
            placeholder="значение секрета"
            value={val}
            onChange={e => setVal(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'Enter') void send(val);
              if (e.key === 'Escape') setVal('');
            }}
          />
          <span className="qtag">AES-256-GCM</span>
        </div>
        <div className="qhint">
          ввод скрыт · [Enter] зашифровать и отдать агенту · [Esc] очистить ·{' '}
          <button className="linkbtn" onClick={p.onSecretMode}>
            :secret {q.key}
          </button>
        </div>
      </div>
    );
  }

  return (
    <div className="qblock" style={{ ['--c' as string]: color }} onClick={e => e.stopPropagation()}>
      <div className="qhead">
        <span>
          {head} · {q.key}
        </span>
        <span className="dimtext">ждёт человека · {p.index}-я панель</span>
      </div>
      <div className="qtext-full">{q.text}</div>
      {q.options.map((o, i) => (
        <div
          key={i}
          className={`qopt clickable ${p.selected === i ? 'sel' : ''}`}
          onClick={() => p.onSelect(i)}
          onDoubleClick={() => void send(o)}
        >
          <span className="qn">{i + 1}</span>
          <span className="qtext">{o}</span>
          {q.recommendation === o && <span className="qtag green">рекомендовано</span>}
        </div>
      ))}
      {(q.kind === 'budget' || q.options.length === 0 || q.kind === 'failed') && (
        <div className="qopt input">
          <span className="qn">{q.kind === 'budget' ? '$' : '›'}</span>
          <input
            type="text"
            inputMode={q.kind === 'budget' ? 'decimal' : undefined}
            placeholder={q.kind === 'budget' ? 'новый лимит в $ или stop' : 'свой ответ'}
            value={val}
            onChange={e => setVal(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'Enter') void send(val.trim());
            }}
          />
          {q.kind === 'budget' && (
            <button className="btn danger" onClick={() => void send('stop')}>
              stop
            </button>
          )}
        </div>
      )}
      <div className="qhint">
        {q.options.length > 0 && (
          <>
            {q.options.map((_, i) => `[${i + 1}]`).join(' / ')} выбрать · [Enter] отправить ·{' '}
          </>
        )}
        {q.options.length === 0 && <>[Enter] отправить · </>}
        или <span className="amber">:approve {q.key} &lt;n|текст&gt;</span>
        {busy && ' · отправка…'}
      </div>
    </div>
  );
}
