import { useEffect, useRef, useState, type FormEvent } from 'react';
import { MASKED, ROLES, api, type Plugin, type PluginTest, type Role, type SecretInfo } from '../api';
import { Badge, ROLE_COLOR } from '../ui';

type ShowToast = (t: string, err?: boolean) => void;
type KV = { k: string; v: string };
type TestState = PluginTest | 'loading' | { fail: string };

export default function PluginsTab({ showToast }: { showToast: ShowToast }) {
  const [plugins, setPlugins] = useState<Plugin[] | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [editing, setEditing] = useState<Plugin | 'new' | null>(null);
  const [tests, setTests] = useState<Record<string, TestState>>({});

  const load = async () => {
    try {
      setPlugins(await api.plugins());
      setErr(null);
    } catch (e) {
      setErr((e as Error).message);
    }
  };
  useEffect(() => {
    void load();
  }, []);

  const test = async (p: Plugin) => {
    setTests(t => ({ ...t, [p.name]: 'loading' }));
    try {
      const r = await api.testPlugin(p.name);
      setTests(t => ({ ...t, [p.name]: r }));
    } catch (e) {
      setTests(t => ({ ...t, [p.name]: { fail: (e as Error).message } }));
    }
  };

  const remove = async (p: Plugin) => {
    if (!confirm(`Удалить плагин ${p.name}?`)) return;
    try {
      await api.deletePlugin(p.name);
      showToast(`плагин ${p.name} удалён`);
      if (editing !== 'new' && editing?.name === p.name) setEditing(null);
      void load();
    } catch (e) {
      showToast(`${p.name}: ${(e as Error).message}`, true);
    }
  };

  const toggle = async (p: Plugin, patch: Partial<Plugin>) => {
    const { name, ...rest } = { ...p, ...patch };
    try {
      await api.putPlugin(name, rest); // env/headers still carry "••••" → stored values kept
      void load();
    } catch (e) {
      showToast(`${p.name}: ${(e as Error).message}`, true);
    }
  };

  return (
    <div className="tabpage settings">
      <div className="tabhead">
        <span>PLUGINS · MCP-серверы для агентов</span>
        <button className="btn primary" onClick={() => setEditing('new')}>
          + плагин
        </button>
      </div>
      <p className="note">
        Плагин — это MCP-сервер. Его инструменты появляются у агентов выбранных ролей под именем{' '}
        <code>&lt;plugin&gt;__&lt;tool&gt;</code> (allow-list сужает набор). stdio-серверы запускаются внутри группы процессов
        агента, и reaper убирает их вместе с агентом. Ключи не вставляйте в env/headers как есть — пишите{' '}
        <code>{'{{secret:name}}'}</code> и заведите секрет ниже.
        <br />
        Пример веб-поиска: command <code>npx</code>, args <code>-y &lt;web-search-mcp-server&gt;</code> (подставьте нужный
        пакет MCP-сервера), env <code>BRAVE_API_KEY={'{{secret:brave_key}}'}</code>, роли coordinator + worker.
      </p>
      {err && <div className="err">GET /api/plugins: {err}</div>}
      {(plugins ?? []).map(p => (
        <section key={p.name} className={`group ${p.disabled ? 'off' : ''}`}>
          <div className="grouphead">
            <span>
              <b className="txt">{p.name}</b> <Badge color={p.url ? 'var(--blue)' : 'var(--purple)'}>{p.url ? 'http' : 'stdio'}</Badge>{' '}
              {p.disabled && <Badge color="var(--dim)">disabled</Badge>}
            </span>
            <span className="nowrap">
              {ROLES.map(r => {
                const on = p.roles.includes(r);
                return (
                  <button
                    key={r}
                    className={`toggle ${on ? 'on' : ''}`}
                    style={{ ['--c' as string]: ROLE_COLOR[r] }}
                    onClick={() => void toggle(p, { roles: on ? p.roles.filter(x => x !== r) : [...p.roles, r] })}
                  >
                    {r}
                  </button>
                );
              })}
              <button
                className={`toggle ${p.disabled ? '' : 'on'}`}
                style={{ ['--c' as string]: 'var(--green)' }}
                onClick={() => void toggle(p, { disabled: !p.disabled })}
              >
                {p.disabled ? 'выключен' : 'включён'}
              </button>
              <button className="btn small" onClick={() => void test(p)}>
                Test
              </button>
              <button className="btn small" onClick={() => setEditing(p)}>
                изменить
              </button>
              <button className="btn small danger" onClick={() => void remove(p)}>
                удалить
              </button>
            </span>
          </div>
          <div className="plugbody">
            <div>
              <span className="dimtext">{p.url ? 'url ' : 'cmd '}</span>
              <code>{p.url ?? [p.command, ...(p.args ?? [])].map(quoteArg).join(' ')}</code>
            </div>
            {kvList(p.url ? p.headers : p.env).length > 0 && (
              <div>
                <span className="dimtext">{p.url ? 'headers ' : 'env '}</span>
                {kvList(p.url ? p.headers : p.env).map(({ k, v }) => (
                  <span key={k} className="kv">
                    {k}=<span className={v.startsWith('{{secret:') ? 'amber' : 'dimtext'}>{v}</span>
                  </span>
                ))}
              </div>
            )}
            <div>
              <span className="dimtext">allow </span>
              {p.allow?.length ? p.allow.join(', ') : <span className="dimtext">все инструменты</span>}
            </div>
            <TestResult plugin={p} st={tests[p.name]} />
          </div>
        </section>
      ))}
      {plugins && plugins.length === 0 && <div className="placeholder">плагинов нет · добавьте MCP-сервер</div>}
      {editing && (
        <PluginForm
          key={editing === 'new' ? 'new' : editing.name}
          initial={editing === 'new' ? null : editing}
          showToast={showToast}
          onSaved={() => {
            setEditing(null);
            void load();
          }}
          onClose={() => setEditing(null)}
        />
      )}
      <SecretsEditor plugins={plugins ?? []} showToast={showToast} />
    </div>
  );
}

function kvList(m?: Record<string, string>): KV[] {
  return Object.entries(m ?? {}).map(([k, v]) => ({ k, v }));
}

function quoteArg(a: string | undefined): string {
  if (a === undefined) return '';
  return /\s/.test(a) ? JSON.stringify(a) : a;
}

function TestResult({ plugin, st }: { plugin: Plugin; st: TestState | undefined }) {
  if (!st) return null;
  if (st === 'loading') return <div className="dimtext">тест: запускаю сервер…</div>;
  if ('fail' in st) return <div className="red">тест: {st.fail}</div>;
  if (!st.ok) return <div className="red">тест: ОШИБКА · {st.ms} ms · {st.error ?? ''}</div>;
  const allow = plugin.allow ?? [];
  return (
    <div>
      <div className="green">
        тест: OK · {st.ms} ms · {st.tools.length} инструментов
      </div>
      <table className="tbl compact">
        <tbody>
          {st.tools.map(t => {
            const off = allow.length > 0 && !allow.includes(t.name);
            return (
              <tr key={t.name} className={off ? 'muted' : ''} title={off ? 'не в allow-list — агенты не увидят' : ''}>
                <td className="nowrap">
                  <code>
                    {plugin.name}__{t.name}
                  </code>
                </td>
                <td className="dimtext">{t.description}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function parseArgs(line: string): string[] {
  const s = line.trim();
  if (!s) return [];
  if (s.startsWith('[')) {
    const v: unknown = JSON.parse(s);
    if (!Array.isArray(v) || !v.every(x => typeof x === 'string')) throw new Error('args: нужен JSON-массив строк');
    return v;
  }
  return s.split(/\s+/);
}

function formatArgs(args: string[] | undefined): string {
  if (!args?.length) return '';
  return args.some(a => /\s/.test(a) || a === '') ? JSON.stringify(args) : args.join(' ');
}

function KVRows({ rows, setRows, keyPh }: { rows: KV[]; setRows: (r: KV[]) => void; keyPh: string }) {
  const set = (i: number, patch: Partial<KV>) => setRows(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  return (
    <div className="kvrows">
      {rows.map((r, i) => {
        // handles and the "••••" placeholder are shown; literal values are masked
        const plain = r.v === '' || r.v === MASKED || r.v.startsWith('{');
        return (
          <div key={i} className="mrow">
            <input placeholder={keyPh} value={r.k} onChange={e => set(i, { k: e.target.value })} />
            <input
              type={plain ? 'text' : 'password'}
              autoComplete="new-password"
              placeholder="{{secret:name}}"
              value={r.v}
              onChange={e => set(i, { v: e.target.value })}
              title={r.v === MASKED ? 'сохранённое значение — оставьте ••••, чтобы не менять' : ''}
            />
            <button type="button" className="btn small danger" onClick={() => setRows(rows.filter((_, j) => j !== i))}>
              ×
            </button>
          </div>
        );
      })}
      <button type="button" className="btn small" onClick={() => setRows([...rows, { k: '', v: '' }])}>
        + строка
      </button>
    </div>
  );
}

function PluginForm(p: { initial: Plugin | null; showToast: ShowToast; onSaved: () => void; onClose: () => void }) {
  const i = p.initial;
  const [name, setName] = useState(i?.name ?? '');
  const [transport, setTransport] = useState<'stdio' | 'http'>(i?.url ? 'http' : 'stdio');
  const [command, setCommand] = useState(i?.command ?? '');
  const [args, setArgs] = useState(formatArgs(i?.args));
  const [url, setUrl] = useState(i?.url ?? '');
  const [env, setEnv] = useState<KV[]>(kvList(i?.env));
  const [headers, setHeaders] = useState<KV[]>(kvList(i?.headers));
  const [roles, setRoles] = useState<Role[]>(i?.roles ?? ['worker']);
  const [allow, setAllow] = useState((i?.allow ?? []).join(', '));
  const [disabled, setDisabled] = useState(!!i?.disabled);
  const [busy, setBusy] = useState(false);
  const formRef = useRef<HTMLFormElement>(null);
  useEffect(() => formRef.current?.scrollIntoView({ block: 'nearest', behavior: 'smooth' }), []);

  const toMap = (rows: KV[], what: string): Record<string, string> | undefined => {
    const out: Record<string, string> = {};
    for (const r of rows) {
      const k = r.k.trim();
      if (!k && !r.v) continue;
      if (!k) throw new Error(`${what}: пустой ключ`);
      if (k in out) throw new Error(`${what}: повтор ключа ${k}`);
      out[k] = r.v;
    }
    return Object.keys(out).length ? out : undefined;
  };

  const save = async (e: FormEvent) => {
    e.preventDefault();
    const n = name.trim();
    let body: Omit<Plugin, 'name'>;
    try {
      if (!/^[A-Za-z0-9_-]+$/.test(n)) throw new Error('имя: только буквы, цифры, _ и -');
      const allowList = allow.split(',').map(s => s.trim()).filter(Boolean);
      body = { roles, allow: allowList.length ? allowList : undefined, disabled: disabled || undefined };
      if (transport === 'stdio') {
        if (!command.trim()) throw new Error('stdio: нужна command');
        body.command = command.trim();
        const a = parseArgs(args);
        if (a.length) body.args = a;
        body.env = toMap(env, 'env');
      } else {
        if (!url.trim()) throw new Error('http: нужен url');
        if (!/^https?:\/\//.test(url.trim())) throw new Error('url должен начинаться с http:// или https://');
        body.url = url.trim();
        body.headers = toMap(headers, 'headers');
      }
    } catch (er) {
      p.showToast((er as Error).message, true);
      return;
    }
    setBusy(true);
    try {
      await api.putPlugin(n, body);
      p.showToast(`плагин ${n} сохранён`);
      p.onSaved();
    } catch (er) {
      p.showToast(`PUT plugin: ${(er as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="card" ref={formRef} onSubmit={save}>
      <div className="colhead">
        <span>{i ? `ПЛАГИН · ${i.name}` : 'НОВЫЙ ПЛАГИН'}</span>
        <button type="button" className="x" onClick={p.onClose}>
          ×
        </button>
      </div>
      <div className="fgrid">
        <label>name</label>
        <input value={name} onChange={e => setName(e.target.value)} disabled={!!i} required placeholder="search" />
        <label>transport</label>
        <span>
          {(['stdio', 'http'] as const).map(t => (
            <button
              key={t}
              type="button"
              className={`toggle ${transport === t ? 'on' : ''}`}
              style={{ ['--c' as string]: t === 'http' ? 'var(--blue)' : 'var(--purple)' }}
              onClick={() => setTransport(t)}
            >
              {t === 'stdio' ? 'stdio · command' : 'http · url'}
            </button>
          ))}
        </span>
        {transport === 'stdio' ? (
          <>
            <label>command</label>
            <input value={command} onChange={e => setCommand(e.target.value)} placeholder="npx" />
            <label>args</label>
            <input
              value={args}
              onChange={e => setArgs(e.target.value)}
              placeholder='-y <web-search-mcp-server>   или JSON: ["-y", "pkg", "--flag value"]'
            />
          </>
        ) : (
          <>
            <label>url</label>
            <input value={url} onChange={e => setUrl(e.target.value)} placeholder="https://example.com/mcp" />
            <label>headers</label>
            <KVRows rows={headers} setRows={setHeaders} keyPh="Authorization" />
          </>
        )}
        {transport === 'stdio' && (
          <>
            <label>env</label>
            <KVRows rows={env} setRows={setEnv} keyPh="BRAVE_API_KEY" />
          </>
        )}
        <label>roles</label>
        <span>
          {ROLES.map(r => {
            const on = roles.includes(r);
            return (
              <button
                key={r}
                type="button"
                className={`toggle ${on ? 'on' : ''}`}
                style={{ ['--c' as string]: ROLE_COLOR[r] }}
                onClick={() => setRoles(on ? roles.filter(x => x !== r) : [...roles, r])}
              >
                {r}
              </button>
            );
          })}
        </span>
        <label>allow</label>
        <input value={allow} onChange={e => setAllow(e.target.value)} placeholder="через запятую; пусто = все инструменты" />
        <label>disabled</label>
        <span>
          <button
            type="button"
            className={`toggle ${disabled ? 'on' : ''}`}
            style={{ ['--c' as string]: 'var(--red)' }}
            onClick={() => setDisabled(!disabled)}
          >
            {disabled ? 'выключен' : 'нет'}
          </button>
        </span>
      </div>
      <p className="note">
        Значения — <code>{'{{secret:name}}'}</code>, а не сами ключи. <code>{MASKED}</code> означает сохранённое значение: оставьте как есть,
        чтобы не менять.
      </p>
      <div className="formrow">
        <button className="btn primary" disabled={busy || !name.trim()}>
          Сохранить
        </button>
      </div>
    </form>
  );
}

function SecretsEditor({ plugins, showToast }: { plugins: Plugin[]; showToast: ShowToast }) {
  const [secrets, setSecrets] = useState<SecretInfo[] | null>(null);
  const [name, setName] = useState('');
  const [scope, setScope] = useState('global');
  const [value, setValue] = useState('');
  const [busy, setBusy] = useState(false);

  const load = () =>
    api
      .secrets()
      .then(setSecrets)
      .catch(e => showToast(`GET /api/secrets: ${(e as Error).message}`, true));
  useEffect(() => {
    void load();
  }, []);

  const save = async (e: FormEvent) => {
    e.preventDefault();
    const n = name.trim();
    if (!n || !value) return;
    setBusy(true);
    try {
      await api.putSecret(n, value, scope);
      setValue('');
      setName('');
      showToast(`секрет ${n} (${scope}) зашифрован и сохранён`);
      void load();
    } catch (er) {
      showToast(`PUT secret: ${(er as Error).message}`, true);
    } finally {
      setBusy(false);
    }
  };

  const remove = async (s: SecretInfo) => {
    if (!confirm(`Удалить секрет ${s.name} (${s.scope})?`)) return;
    try {
      await api.deleteSecret(s.name, s.scope);
      showToast(`секрет ${s.name} удалён`);
      void load();
    } catch (er) {
      showToast(`${s.name}: ${(er as Error).message}`, true);
    }
  };

  return (
    <section className="group">
      <div className="grouphead">
        <span>СЕКРЕТЫ · AES-256-GCM · значения не отдаются никогда</span>
        <span>{secrets ? secrets.length : ''}</span>
      </div>
      <p className="note">
        Агент и конфиг плагина видят только <code>{'{{secret:name}}'}</code>; ядро подставляет значение в env/headers при запуске.
        Ключи провайдеров здесь не показываются — они в PROVIDERS.
      </p>
      <table className="tbl">
        <thead>
          <tr>
            <th>ИМЯ</th>
            <th>SCOPE</th>
            <th>ИСТЕКАЕТ</th>
            <th className="r" />
          </tr>
        </thead>
        <tbody>
          {(secrets ?? []).map(s => (
            <tr key={`${s.scope}/${s.name}`}>
              <td className="b">
                <code>{`{{secret:${s.name}}}`}</code>
              </td>
              <td className="dimtext">{s.scope}</td>
              <td className="dimtext">{s.expires_at ? new Date(s.expires_at).toLocaleString() : 'бессрочно'}</td>
              <td className="r">
                <button className="btn small danger" onClick={() => void remove(s)}>
                  удалить
                </button>
              </td>
            </tr>
          ))}
          {secrets && secrets.length === 0 && (
            <tr>
              <td colSpan={4} className="dimtext">
                секретов нет
              </td>
            </tr>
          )}
        </tbody>
      </table>
      <form className="formrow" onSubmit={save}>
        <input placeholder="имя (brave_key)" value={name} onChange={e => setName(e.target.value)} required />
        <select value={scope} onChange={e => setScope(e.target.value)}>
          <option value="global">global</option>
          {plugins.map(p => (
            <option key={p.name} value={`plugin:${p.name}`}>
              plugin:{p.name}
            </option>
          ))}
        </select>
        <input
          className="wide"
          type="password"
          autoComplete="new-password"
          spellCheck={false}
          placeholder="значение · ввод скрыт"
          value={value}
          onChange={e => setValue(e.target.value)}
          required
        />
        <button className="btn primary" disabled={busy || !name.trim() || !value}>
          Зашифровать и сохранить
        </button>
      </form>
    </section>
  );
}
