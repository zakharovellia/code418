import { useEffect, useState } from 'react';
import { ROLES, api, type PromptInfo, type Role } from '../api';
import { Badge, ROLE_COLOR } from '../ui';

const PLACEHOLDERS: [string, string][] = [
  ['{{skills}}', 'каталог навыков с отметкой авто для этой роли'],
  ['{{task}}', 'описание задачи и репозитория (воркер)'],
  ['{{state}}', 'сводка очереди и слотов (координатор)'],
  ['{{events}}', 'события, разбудившие координатора'],
];

export default function PromptsTab({ showToast }: { showToast: (t: string, err?: boolean) => void }) {
  const [prompts, setPrompts] = useState<PromptInfo[] | null>(null);
  const [role, setRole] = useState<Role>('coordinator');
  const [draft, setDraft] = useState('');
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api
      .prompts()
      .then(setPrompts)
      .catch(e => setErr((e as Error).message));
  }, []);

  const cur = prompts?.find(p => p.role === role);
  useEffect(() => {
    setDraft(cur?.template ?? '');
  }, [cur?.template, role]);

  const replace = (p: PromptInfo) => setPrompts(list => list?.map(x => (x.role === p.role ? p : x)) ?? [p]);
  const dirty = !!cur && draft !== cur.template;

  const save = async () => {
    setBusy(true);
    try {
      replace(await api.putPrompt(role, draft));
      showToast(`промт ${role} сохранён`);
    } catch (e) {
      showToast(`PUT prompt ${role}: ${(e as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };
  const reset = async () => {
    if (!confirm(`Сбросить промт ${role} к умолчанию?`)) return;
    setBusy(true);
    try {
      replace(await api.resetPrompt(role));
      showToast(`промт ${role} сброшен к умолчанию`);
    } catch (e) {
      showToast(`DELETE prompt ${role}: ${(e as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="tabpage settings prompts">
      <div className="tabhead">
        <span>PROMPTS · системные промты ролей</span>
        <span className="roles">
          {ROLES.map(r => (
            <button
              key={r}
              className={`toggle ${role === r ? 'on' : ''}`}
              style={{ ['--c' as string]: ROLE_COLOR[r] }}
              onClick={() => {
                if (dirty && !confirm('Есть несохранённые правки. Переключить роль?')) return;
                setRole(r);
              }}
            >
              {r}
            </button>
          ))}
        </span>
      </div>
      {err && <div className="err">GET /api/prompts: {err}</div>}
      <div className="note">
        Плейсхолдеры:{' '}
        {PLACEHOLDERS.map(([k, v]) => (
          <span key={k} className="ph" title={v}>
            <code>{k}</code>{' '}
          </span>
        ))}
        — подставляются при сборке промта.
      </div>
      <div className="promptcols">
        <div className="col">
          <div className="colhead">
            <span>
              ШАБЛОН · {role} {cur?.overridden ? <Badge color="var(--amber)">overridden</Badge> : <Badge color="var(--dim)">default</Badge>}
              {dirty && <span className="amber"> · не сохранено</span>}
            </span>
            <span>
              <button className="btn" disabled={busy || !cur?.overridden} onClick={() => void reset()}>
                Reset to default
              </button>{' '}
              <button className="btn primary" disabled={busy || !dirty} onClick={() => void save()}>
                Save
              </button>
            </span>
          </div>
          <textarea
            className="code"
            spellCheck={false}
            value={draft}
            onChange={e => setDraft(e.target.value)}
            onKeyDown={e => {
              if ((e.ctrlKey || e.metaKey) && e.key === 's') {
                e.preventDefault();
                if (dirty) void save();
              }
            }}
          />
        </div>
        <div className="col">
          <div className="colhead">
            <span>ПРЕВЬЮ · rendered {dirty && <span className="dimtext">(последняя сохранённая версия)</span>}</span>
          </div>
          <pre className="code preview">{cur?.rendered ?? ''}</pre>
        </div>
      </div>
    </div>
  );
}
