import { useEffect, useState, type FormEvent } from 'react';
import { ROLES, api, type Role, type Skill } from '../api';
import { ROLE_COLOR } from '../ui';

export default function SkillsTab({ showToast }: { showToast: (t: string, err?: boolean) => void }) {
  const [skills, setSkills] = useState<Skill[] | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [source, setSource] = useState('');
  const [path, setPath] = useState('');
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);

  const load = async () => {
    try {
      setSkills(await api.skills());
      setErr(null);
    } catch (e) {
      setErr((e as Error).message);
    }
  };
  useEffect(() => {
    void load();
  }, []);

  const patch = async (s: Skill, b: { roles?: Role[]; model_invocable?: boolean }) => {
    try {
      const updated = await api.patchSkill(s.name, b);
      setSkills(list => list?.map(x => (x.name === s.name && x.source === s.source ? updated : x)) ?? null);
    } catch (e) {
      showToast(`${s.name}: ${(e as Error).message}`, true);
    }
  };

  const removeSource = async (src: string) => {
    if (!confirm(`Удалить все навыки из источника ${src}?`)) return;
    try {
      await api.deleteSkillSource(src);
      showToast(`источник ${src} удалён`);
      void load();
    } catch (e) {
      showToast(`${src}: ${(e as Error).message}`, true);
    }
  };

  const install = async (e: FormEvent) => {
    e.preventDefault();
    if (!source.trim()) return;
    setBusy(true);
    try {
      const res = await api.installSkill({ source: source.trim(), path: path.trim() || undefined, name: name.trim() || undefined });
      showToast(`установлено: ${res.map(s => s.name).join(', ') || 'ничего'}`);
      setSource('');
      setPath('');
      setName('');
      void load();
    } catch (e) {
      showToast(`install: ${(e as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  const groups = new Map<string, Skill[]>();
  for (const s of skills ?? []) groups.set(s.source, [...(groups.get(s.source) ?? []), s]);

  return (
    <div className="tabpage settings">
      <div className="tabhead">
        <span>SKILLS · менеджер навыков</span>
        <span>{skills ? `${skills.length} навыков · ${groups.size} источников` : ''}</span>
      </div>
      <p className="note">
        Навыки с отметкой <b className="green">авто</b> попадают в каталог системного промта ({'{{skills}}'}), и модель сама загружает их
        инструментом <code>load_skill</code>. Остальные подгружаются только по явной просьбе (в брифе или steer).
      </p>
      <form className="formrow" onSubmit={install}>
        <input className="wide" placeholder="git URL или локальный путь" value={source} onChange={e => setSource(e.target.value)} />
        <input placeholder="подкаталог (необязательно)" value={path} onChange={e => setPath(e.target.value)} />
        <input placeholder="имя (необязательно)" value={name} onChange={e => setName(e.target.value)} />
        <button className="btn primary" disabled={busy || !source.trim()}>
          {busy ? 'установка…' : 'Установить'}
        </button>
      </form>
      {err && <div className="err">GET /api/skills: {err}</div>}
      {[...groups.entries()].map(([src, list]) => (
        <section key={src} className="group">
          <div className="grouphead">
            <span>{src}</span>
            <button className="btn danger small" onClick={() => void removeSource(src)}>
              удалить источник
            </button>
          </div>
          <table className="tbl">
            <tbody>
              {list.map(s => (
                <tr key={s.name}>
                  <td className="b nowrap" title={s.dir}>
                    {s.name}
                  </td>
                  <td className="dimtext">{s.description}</td>
                  <td className="r nowrap">
                    {ROLES.map(r => {
                      const on = s.roles.includes(r);
                      return (
                        <button
                          key={r}
                          className={`toggle ${on ? 'on' : ''}`}
                          style={{ ['--c' as string]: ROLE_COLOR[r] }}
                          onClick={() => void patch(s, { roles: on ? s.roles.filter(x => x !== r) : [...s.roles, r] })}
                        >
                          {r}
                        </button>
                      );
                    })}
                    <button
                      className={`toggle ${s.model_invocable ? 'on' : ''}`}
                      style={{ ['--c' as string]: 'var(--green)' }}
                      title="model_invocable: показывать в каталоге промта"
                      onClick={() => void patch(s, { model_invocable: !s.model_invocable })}
                    >
                      авто
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      ))}
      {skills && skills.length === 0 && <div className="placeholder">навыков нет · установите из git или локальной папки</div>}
    </div>
  );
}
