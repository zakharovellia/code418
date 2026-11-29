import { useEffect, useState, type FormEvent } from 'react';
import { ROLES, api, type ModelParams, type ModelsConfig, type ProviderInfo, type ProviderKind, type RepoInfo, type Role } from '../api';
import { Badge, ROLE_COLOR } from '../ui';

type ShowToast = (t: string, err?: boolean) => void;

export default function ProvidersTab({ showToast }: { showToast: ShowToast }) {
  const [providers, setProviders] = useState<ProviderInfo[] | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [editing, setEditing] = useState<ProviderInfo | 'new' | null>(null);
  const [models, setModels] = useState<ModelsConfig | null>(null);
  const [params, setParams] = useState<ModelParams | null>(null);

  const load = async () => {
    try {
      setProviders(await api.providers());
      setErr(null);
    } catch (e) {
      setErr((e as Error).message);
    }
  };
  useEffect(() => {
    void load();
    api
      .models()
      .then(setModels)
      .catch(e => showToast(`GET /api/models: ${(e as Error).message}`, true));
    api
      .modelParams()
      .then(setParams)
      .catch(e => showToast(`GET /api/model-params: ${(e as Error).message}`, true));
  }, [showToast]);

  const remove = async (p: ProviderInfo) => {
    if (!confirm(`Удалить провайдера ${p.name}?`)) return;
    try {
      await api.deleteProvider(p.name);
      showToast(`провайдер ${p.name} удалён`);
      if (editing !== 'new' && editing?.name === p.name) setEditing(null);
      void load();
    } catch (e) {
      showToast(`${p.name}: ${(e as Error).message}`, true);
    }
  };

  const addRef = (role: Role, ref: string) =>
    setModels(m => (m ? { ...m, [role]: m[role].includes(ref) ? m[role] : [...m[role], ref] } : m));

  return (
    <div className="tabpage settings">
      <div className="tabhead">
        <span>PROVIDERS · LLM-провайдеры, модели ролей, репозитории</span>
        <button className="btn primary" onClick={() => setEditing('new')}>
          + провайдер
        </button>
      </div>
      {err && <div className="err">GET /api/providers: {err}</div>}
      <table className="tbl">
        <thead>
          <tr>
            <th>ИМЯ</th>
            <th>KIND</th>
            <th>BASE URL</th>
            <th>КЛЮЧ</th>
            <th className="r" />
          </tr>
        </thead>
        <tbody>
          {(providers ?? []).map(p => (
            <tr key={p.name} className={editing !== 'new' && editing?.name === p.name ? 'sel' : ''}>
              <td className="b">
                {p.name} {p.preset && <Badge color="var(--purple)">preset</Badge>}
              </td>
              <td className="dimtext">{kindLabel(p.kind)}</td>
              <td className="dimtext">{p.base_url ?? '—'}</td>
              <td>
                {p.has_key ? <span className="green">● есть</span> : <span className="red">○ нет</span>}
                {p.api_key_env && <span className="dimtext"> · ${p.api_key_env}</span>}
              </td>
              <td className="r nowrap">
                <button className="btn small" onClick={() => setEditing(p)}>
                  изменить
                </button>{' '}
                {!p.preset && (
                  <button className="btn small danger" onClick={() => void remove(p)}>
                    удалить
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {editing && (
        <ProviderForm
          key={editing === 'new' ? 'new' : editing.name}
          initial={editing === 'new' ? null : editing}
          showToast={showToast}
          onSaved={() => void load()}
          onClose={() => setEditing(null)}
          onAddRef={addRef}
        />
      )}
      <ModelsEditor models={models} setModels={setModels} params={params} setParams={setParams} showToast={showToast} />
      <ReposEditor showToast={showToast} />
    </div>
  );
}

function kindLabel(k: ProviderKind) {
  return k === 'openai' ? 'openai-compatible' : k;
}

function ProviderForm(p: {
  initial: ProviderInfo | null;
  showToast: ShowToast;
  onSaved: () => void;
  onClose: () => void;
  onAddRef: (role: Role, ref: string) => void;
}) {
  const i = p.initial;
  const [name, setName] = useState(i?.name ?? '');
  const [kind, setKind] = useState<ProviderKind>(i?.kind ?? 'openai');
  const [baseUrl, setBaseUrl] = useState(i?.base_url ?? '');
  const [apiKey, setApiKey] = useState('');
  const [keyEnv, setKeyEnv] = useState(i?.api_key_env ?? '');
  const [extra, setExtra] = useState(i?.extra ? JSON.stringify(i.extra, null, 2) : '');
  const [busy, setBusy] = useState(false);
  const [testModel, setTestModel] = useState('');
  const [testRes, setTestRes] = useState<string | null>(null);
  const [list, setList] = useState<string[] | null>(null);
  const [filter, setFilter] = useState('');
  const saved = !!i;

  const save = async (e: FormEvent) => {
    e.preventDefault();
    let extraObj: Record<string, unknown> | undefined;
    if (extra.trim()) {
      try {
        extraObj = JSON.parse(extra);
        if (!extraObj || typeof extraObj !== 'object' || Array.isArray(extraObj)) throw new Error('нужен JSON-объект');
      } catch (er) {
        p.showToast(`extra: ${(er as Error).message}`, true);
        return;
      }
    }
    setBusy(true);
    try {
      await api.putProvider(name.trim(), {
        kind,
        base_url: baseUrl.trim() || undefined,
        api_key: apiKey || undefined,
        api_key_env: keyEnv.trim() || undefined,
        extra: extraObj,
      });
      setApiKey('');
      p.showToast(`провайдер ${name} сохранён`);
      p.onSaved();
    } catch (er) {
      p.showToast(`PUT provider: ${(er as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  const test = async () => {
    const model = testModel.trim() || prompt('ID модели для теста', '') || '';
    if (!model) return;
    setTestModel(model);
    setTestRes('…');
    try {
      const r = await api.testProvider(name, model);
      setTestRes(r.ok ? `OK · ${r.ms} ms · «${r.reply ?? ''}»` : `ОШИБКА · ${r.ms} ms · ${r.error ?? ''}`);
    } catch (er) {
      setTestRes(`ОШИБКА · ${(er as Error).message}`);
    }
  };

  const loadModels = async () => {
    setList(null);
    try {
      setList(await api.providerModels(name));
    } catch (er) {
      p.showToast(`GET models: ${(er as Error).message}`, true);
    }
  };

  return (
    <form className="card" onSubmit={save}>
      <div className="colhead">
        <span>{i ? `ПРОВАЙДЕР · ${i.name}` : 'НОВЫЙ ПРОВАЙДЕР'}</span>
        <button type="button" className="x" onClick={p.onClose}>
          ×
        </button>
      </div>
      <div className="fgrid">
        <label>name</label>
        <input value={name} onChange={e => setName(e.target.value)} disabled={!!i} required placeholder="ollama" />
        <label>kind</label>
        <select value={kind} onChange={e => setKind(e.target.value as ProviderKind)}>
          <option value="anthropic">anthropic</option>
          <option value="openai">openai-compatible</option>
          {kind === 'mock' && <option value="mock">mock</option>}
        </select>
        <label>base_url</label>
        <input
          value={baseUrl}
          onChange={e => setBaseUrl(e.target.value)}
          placeholder="http://localhost:11434/v1 (Ollama) · http://localhost:8000/v1 (vLLM)"
        />
        <label>api_key</label>
        <input
          type="password"
          autoComplete="new-password"
          value={apiKey}
          onChange={e => setApiKey(e.target.value)}
          placeholder={i?.has_key ? 'ключ сохранён · введите, чтобы заменить' : 'хранится зашифрованным, обратно не отдаётся'}
        />
        <label>api_key_env</label>
        <input value={keyEnv} onChange={e => setKeyEnv(e.target.value)} placeholder="OPENROUTER_API_KEY" />
        <label>extra</label>
        <textarea className="code" rows={3} value={extra} onChange={e => setExtra(e.target.value)} placeholder='{"num_ctx": 32768}' />
      </div>
      <div className="formrow">
        <button className="btn primary" disabled={busy || !name.trim()}>
          Сохранить
        </button>
        <span className="sep" />
        <input placeholder="model id для теста" value={testModel} onChange={e => setTestModel(e.target.value)} />
        <button type="button" className="btn" disabled={!saved} onClick={() => void test()} title={saved ? '' : 'сначала сохраните'}>
          Test
        </button>
        <button type="button" className="btn" disabled={!saved} onClick={() => void loadModels()}>
          Load models
        </button>
      </div>
      {testRes && <div className={`note ${testRes.startsWith('OK') ? 'green' : testRes === '…' ? '' : 'red'}`}>{testRes}</div>}
      {list && (
        <div className="modellist">
          <input placeholder={`фильтр · ${list.length} моделей`} value={filter} onChange={e => setFilter(e.target.value)} />
          {list
            .filter(m => m.toLowerCase().includes(filter.toLowerCase()))
            .slice(0, 200)
            .map(m => (
              <div key={m} className={`mrow ${testModel === m ? 'sel' : ''}`} onClick={() => setTestModel(m)}>
                <span className="ell">{m}</span>
                <span className="nowrap">
                  {ROLES.map(r => (
                    <button
                      key={r}
                      type="button"
                      className="toggle"
                      style={{ ['--c' as string]: ROLE_COLOR[r] }}
                      title={`добавить ${name}/${m} в ${r}`}
                      onClick={e => {
                        e.stopPropagation();
                        p.onAddRef(r, `${name}/${m}`);
                      }}
                    >
                      +{r}
                    </button>
                  ))}
                </span>
              </div>
            ))}
        </div>
      )}
    </form>
  );
}

function ModelsEditor({
  models,
  setModels,
  params,
  setParams,
  showToast,
}: {
  models: ModelsConfig | null;
  setModels: (f: (m: ModelsConfig | null) => ModelsConfig | null) => void;
  params: ModelParams | null;
  setParams: (f: (p: ModelParams | null) => ModelParams | null) => void;
  showToast: ShowToast;
}) {
  const [adding, setAdding] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState('');
  if (!models) return null;

  const update = (r: Role, list: string[]) => setModels(m => (m ? { ...m, [r]: list } : m));
  const move = (r: Role, i: number, d: number) => {
    const l = [...models[r]];
    const j = i + d;
    if (j < 0 || j >= l.length) return;
    [l[i], l[j]] = [l[j], l[i]];
    update(r, l);
  };
  const hasParams = (ref: string) => !!params?.[ref] && Object.keys(params[ref]).length > 0;
  const openParams = (ref: string) => {
    setEditing(ref);
    setDraft(JSON.stringify(params?.[ref] ?? {}, null, 2));
  };
  const saveParams = (ref: string) => {
    try {
      const v: unknown = draft.trim() ? JSON.parse(draft) : {};
      if (!v || typeof v !== 'object' || Array.isArray(v)) throw new Error('нужен JSON-объект');
      setParams(p => {
        const n = { ...(p ?? {}) };
        if (Object.keys(v as Record<string, unknown>).length === 0) delete n[ref];
        else n[ref] = v as Record<string, unknown>;
        return n;
      });
      setEditing(null);
    } catch (e) {
      showToast(`params ${ref}: ${(e as Error).message}`, true);
    }
  };
  const save = async () => {
    setBusy(true);
    try {
      const saved = await api.putModels(models);
      // Drop params of refs that are no longer in any role ladder.
      const refs = new Set(Object.values(models).flat());
      const kept = Object.fromEntries(Object.entries(params ?? {}).filter(([ref]) => refs.has(ref)));
      const savedParams = await api.putModelParams(kept);
      setModels(() => saved);
      setParams(() => savedParams);
      showToast('модели ролей сохранены');
    } catch (e) {
      showToast(`PUT /api/models: ${(e as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="group">
      <div className="grouphead">
        <span>МОДЕЛИ РОЛЕЙ · ref «provider/model», от слабой к сильной</span>
        <button className="btn primary" disabled={busy} onClick={() => void save()}>
          Сохранить модели
        </button>
      </div>
      <p className="note">
        Координатор эскалирует по списку: после 2 неудач берёт следующую (сильнее) модель. Ревью делает
        координатор, поэтому воркеры всегда запускаются на модели <b className="amber">другого семейства</b>: модели
        семейства координатора из списка воркеров пропускаются. Кнопка <code>json</code> открывает параметры запроса для
        конкретной модели, например <code>{'{"reasoning": {"effort": "low"}}'}</code>; они подмешиваются в тело запроса
        после <code>extra</code> провайдера.
      </p>
      <div className="rolecols">
        {ROLES.map(r => (
          <div key={r} className="col">
            <div className="colhead" style={{ color: ROLE_COLOR[r] }}>
              {r.toUpperCase()}
            </div>
            {models[r].map((ref, i) => (
              <div key={ref}>
                <div className="mrow">
                  <span className="dimtext">{i + 1}</span>
                  <span className="ell">{ref}</span>
                  <span className="nowrap">
                    <button
                      className={`btn small ${hasParams(ref) ? 'primary' : ''}`}
                      title="Параметры запроса (JSON)"
                      onClick={() => openParams(ref)}
                    >
                      json
                    </button>
                    <button className="btn small" onClick={() => move(r, i, -1)} disabled={i === 0}>
                      ↑
                    </button>
                    <button className="btn small" onClick={() => move(r, i, 1)} disabled={i === models[r].length - 1}>
                      ↓
                    </button>
                    <button className="btn small danger" onClick={() => update(r, models[r].filter((_, j) => j !== i))}>
                      ×
                    </button>
                  </span>
                </div>
                {editing === ref && (
                  <div className="paramedit">
                    <textarea className="code" rows={4} spellCheck={false} value={draft} onChange={e => setDraft(e.target.value)} />
                    <span className="nowrap">
                      <button className="btn small primary" onClick={() => saveParams(ref)}>
                        OK
                      </button>{' '}
                      <button className="btn small" onClick={() => setEditing(null)}>
                        отмена
                      </button>
                    </span>
                  </div>
                )}
              </div>
            ))}
            <form
              className="mrow"
              onSubmit={e => {
                e.preventDefault();
                const v = (adding[r] ?? '').trim();
                if (!v) return;
                if (!v.includes('/')) return showToast('ref должен быть вида provider/model', true);
                if (!models[r].includes(v)) update(r, [...models[r], v]);
                setAdding(a => ({ ...a, [r]: '' }));
              }}
            >
              <input placeholder="provider/model" value={adding[r] ?? ''} onChange={e => setAdding(a => ({ ...a, [r]: e.target.value }))} />
              <button className="btn small">+</button>
            </form>
          </div>
        ))}
      </div>
    </section>
  );
}

function ReposEditor({ showToast }: { showToast: ShowToast }) {
  const [repos, setRepos] = useState<RepoInfo[] | null>(null);
  const [form, setForm] = useState({ name: '', path: '', base: '', remote: '', token: '' });
  const [busy, setBusy] = useState(false);
  const editing = form.name;

  const load = () =>
    api
      .repos()
      .then(setRepos)
      .catch(e => showToast(`GET /api/repos: ${(e as Error).message}`, true));
  useEffect(() => {
    void load();
  }, []);

  const save = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      await api.putRepo(form.name.trim(), {
        path: form.path.trim(),
        base: form.base.trim() || undefined,
        remote: form.remote.trim() || undefined,
        token: form.token || undefined,
      });
      showToast(`репозиторий ${form.name} сохранён`);
      setForm({ name: '', path: '', base: '', remote: '', token: '' });
      void load();
    } catch (er) {
      showToast(`PUT repo: ${(er as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };
  const remove = async (r: RepoInfo) => {
    if (!confirm(`Удалить репозиторий ${r.name} из конфига?`)) return;
    try {
      await api.deleteRepo(r.name);
      void load();
    } catch (er) {
      showToast(`${r.name}: ${(er as Error).message}`, true);
    }
  };

  return (
    <section className="group">
      <div className="grouphead">
        <span>РЕПОЗИТОРИИ</span>
      </div>
      <p className="note">
        В Docker путь указывается внутри контейнера: каталог <code>/repos</code> смонтирован из <code>./repos</code> на
        хосте. Если пути нет, code418 создаст репозиторий: с ссылкой на GitHub/GitLab он склонирует его, без ссылки
        сделает <code>git init</code> с пустым базовым коммитом. PAT хранится зашифрованным и используется для clone и
        push.
      </p>
      <table className="tbl">
        <thead>
          <tr>
            <th>ИМЯ</th>
            <th>PATH</th>
            <th>BASE</th>
            <th>REMOTE</th>
            <th>PAT</th>
            <th className="r" />
          </tr>
        </thead>
        <tbody>
          {(repos ?? []).map(r => (
            <tr key={r.name}>
              <td className="b">{r.name}</td>
              <td className="dimtext">{r.path}</td>
              <td className="dimtext">{r.base}</td>
              <td className="dimtext gist" title={r.remote}>
                {r.remote || '—'}
              </td>
              <td>{r.has_token ? <span className="green">● есть</span> : <span className="dimtext">○ нет</span>}</td>
              <td className="r nowrap">
                <button
                  className="btn small"
                  onClick={() => setForm({ name: r.name, path: r.path, base: r.base, remote: r.remote, token: '' })}
                >
                  изменить
                </button>{' '}
                <button className="btn small danger" onClick={() => void remove(r)}>
                  удалить
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <form className="formrow" onSubmit={save}>
        <input placeholder="имя" value={form.name} onChange={e => setForm({ ...form, name: e.target.value })} required />
        <input
          className="wide"
          placeholder="/repos/имя (в Docker) или любой доступный путь"
          value={form.path}
          onChange={e => setForm({ ...form, path: e.target.value })}
          required
        />
        <input placeholder="base (main)" value={form.base} onChange={e => setForm({ ...form, base: e.target.value })} />
        <input
          className="wide"
          placeholder="https://github.com/user/repo.git (необязательно)"
          value={form.remote}
          onChange={e => setForm({ ...form, remote: e.target.value })}
        />
        <input
          type="password"
          autoComplete="new-password"
          placeholder={editing ? 'PAT: оставьте пустым, чтобы не менять' : 'PAT (необязательно)'}
          value={form.token}
          onChange={e => setForm({ ...form, token: e.target.value })}
        />
        <button className="btn primary" disabled={busy || !form.name.trim() || !form.path.trim()}>
          {busy ? '…' : 'Сохранить'}
        </button>
      </form>
    </section>
  );
}
