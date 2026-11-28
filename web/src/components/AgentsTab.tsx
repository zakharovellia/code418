import type { Agent, State } from '../api';
import { Dot, PER_PAGE, mainTabLabel, ROLE_COLOR, RoleBadge, kfmt, shortModel, usd } from '../ui';

export default function AgentsTab({ agents, state, onOpen }: { agents: Agent[]; state: State; onOpen: (id: string) => void }) {
  const pages = Math.max(1, Math.ceil(agents.length / PER_PAGE));
  const ranges = Array.from({ length: pages }, (_, i) => {
    const from = i * PER_PAGE + 1;
    const to = Math.min(agents.length, from + PER_PAGE - 1);
    return `${from}–${Math.max(from, to)} на ${mainTabLabel(i)}`;
  }).join(', ');
  const running = agents.filter(a => a.state === 'running').length;
  const sleeping = agents.length - running;

  return (
    <div className="tabpage">
      <div className="tabhead">
        <span>АГЕНТЫ · {ranges}</span>
        <span>
          {running} активны · {sleeping} спит · слотов {state.slots.used} / {state.slots.total}
        </span>
      </div>
      <table className="tbl">
        <thead>
          <tr>
            <th>#</th>
            <th>РОЛЬ</th>
            <th>ЗАДАЧА</th>
            <th className="r">МОДЕЛЬ</th>
            <th className="r">СОСТОЯНИЕ</th>
            <th className="r">TOKENS</th>
            <th className="r">CONTEXT</th>
            <th className="r">TTL</th>
            <th className="r">$</th>
          </tr>
        </thead>
        <tbody>
          {agents.map((a, i) => {
            const task = a.task_key ? state.tasks.find(t => t.key === a.task_key) : undefined;
            const [label, color] = a.waiting_human
              ? ['ждёт человека', 'var(--amber)']
              : task?.state === 'failed'
                ? ['failed', 'var(--red)']
                : a.state === 'hibernated'
                  ? ['спит', 'var(--dim)']
                  : [a.activity.split('·')[0].trim() || 'running', ROLE_COLOR[a.role]];
            return (
              <tr key={a.session_id} onClick={() => onOpen(a.session_id)} className="clickable">
                <td className="dimtext">{i + 1}</td>
                <td>
                  <RoleBadge agent={a} />
                </td>
                <td className="b">{a.task_key ? `${a.task_key} · ${task?.repo ?? ''}` : 'координатор'}</td>
                <td className="r dimtext" title={a.model}>
                  {shortModel(a.model)}
                  {a.state === 'hibernated' && ' · спит'}
                </td>
                <td className="r" style={{ color }}>
                  <Dot color={color} /> {label}
                </td>
                <td className="r" title={`in ${a.tokens_in} · out ${a.tokens_out}`}>
                  {kfmt(a.tokens_in + a.tokens_out)}
                </td>
                <td className="r dimtext">{a.state === 'hibernated' ? 'JSONL сохранён' : kfmt(a.tokens_in)}</td>
                <td className="r dimtext">{a.ttl_left_s != null ? `${a.ttl_left_s}s` : '—'}</td>
                <td className="r b">{usd(a.cost_usd)}</td>
              </tr>
            );
          })}
          {agents.length === 0 && (
            <tr>
              <td colSpan={9} className="dimtext">
                нет живых сессий
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </div>
  );
}
