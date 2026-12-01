import { useEffect, useState, type FormEvent } from 'react';
import { api, type Limits } from '../api';

type ShowToast = (t: string, err?: boolean) => void;

export default function LimitsTab({ showToast, onChanged }: { showToast: ShowToast; onChanged: () => void }) {
  const [limits, setLimits] = useState<Limits | null>(null);
  const [dayBudget, setDayBudget] = useState('');
  const [taskBudget, setTaskBudget] = useState('');
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api
      .limits()
      .then(l => {
        setLimits(l);
        setDayBudget(String(l.budget_day_usd));
        setTaskBudget(String(l.budget_task_usd));
      })
      .catch(e => setErr((e as Error).message));
  }, []);

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (!limits) return;
    const day = Number(dayBudget);
    const task = Number(taskBudget);
    // An empty field must not read as 0 ("no cap"); the operator has to type the number.
    if (!dayBudget.trim() || !taskBudget.trim() || !Number.isFinite(day) || day < 0 || !Number.isFinite(task) || task < 0) {
      return showToast('бюджеты: введите число 0 или больше', true);
    }
    setBusy(true);
    try {
      const saved = await api.putLimits({ ...limits, budget_day_usd: day, budget_task_usd: task });
      setLimits(saved);
      setDayBudget(String(saved.budget_day_usd));
      setTaskBudget(String(saved.budget_task_usd));
      showToast('лимиты сохранены');
      onChanged();
    } catch (er) {
      showToast(`PUT /api/limits: ${(er as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  const bad = !!limits && (limits.max_steps < 1 || limits.max_attempts < 1);

  return (
    <div className="tabpage settings">
      <div className="tabhead">
        <span>LIMITS · шаги, попытки и бюджеты</span>
      </div>
      {err && <div className="err">GET /api/limits: {err}</div>}
      {limits && (
        <form className="card" onSubmit={save}>
          <div className="colhead">
            <span>ЛИМИТЫ СЕССИЙ</span>
          </div>
          <div className="fgrid">
            <label>max_steps</label>
            <input
              type="number"
              min={1}
              max={10000}
              value={limits.max_steps}
              onChange={e => setLimits({ ...limits, max_steps: Number(e.target.value) })}
            />
            <label>max_attempts</label>
            <input
              type="number"
              min={1}
              max={100}
              value={limits.max_attempts}
              onChange={e => setLimits({ ...limits, max_attempts: Number(e.target.value) })}
            />
            <label>budget_day_usd</label>
            <input
              type="number"
              min={0}
              step="any"
              value={dayBudget}
              onChange={e => setDayBudget(e.target.value)}
            />
            <label>budget_task_usd</label>
            <input
              type="number"
              min={0}
              step="any"
              value={taskBudget}
              onChange={e => setTaskBudget(e.target.value)}
            />
          </div>
          <div className="formrow">
            <button className="btn primary" disabled={busy || bad}>
              Сохранить
            </button>
          </div>
          <p className="note">
            <b>max_steps</b> — бюджет шагов сессии воркера на одну попытку: когда он исчерпан, попытка падает.{' '}
            <b>max_attempts</b> — сколько попыток даётся задаче до состояния failed и вопроса человеку; со второй
            попытки берётся следующая (более сильная) модель из лестницы роли. <b>budget_day_usd</b> — дневной лимит
            расходов всех сессий, <b>budget_task_usd</b> — бюджет по умолчанию для новых задач; 0 — без ограничения.
            Значения хранятся в config.json и действуют для сессий, запущенных после сохранения.
          </p>
        </form>
      )}
    </div>
  );
}
