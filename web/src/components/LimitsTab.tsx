import { useEffect, useState, type FormEvent } from 'react';
import { api, type Limits } from '../api';

type ShowToast = (t: string, err?: boolean) => void;

export default function LimitsTab({ showToast }: { showToast: ShowToast }) {
  const [limits, setLimits] = useState<Limits | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api
      .limits()
      .then(setLimits)
      .catch(e => setErr((e as Error).message));
  }, []);

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (!limits) return;
    setBusy(true);
    try {
      const saved = await api.putLimits(limits);
      setLimits(saved);
      showToast('лимиты сохранены');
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
        <span>LIMITS · шаги и попытки воркеров</span>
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
          </div>
          <div className="formrow">
            <button className="btn primary" disabled={busy || bad}>
              Сохранить
            </button>
          </div>
          <p className="note">
            <b>max_steps</b> — бюджет шагов сессии воркера на одну попытку: когда он исчерпан, попытка падает.{' '}
            <b>max_attempts</b> — сколько попыток даётся задаче до состояния failed и вопроса человеку; со второй
            попытки берётся следующая (более сильная) модель из лестницы роли. Значения хранятся в config.json и
            действуют для сессий, запущенных после сохранения.
          </p>
        </form>
      )}
    </div>
  );
}
