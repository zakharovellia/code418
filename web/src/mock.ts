// Fake backend for `?mock` — lets the UI be checked without the Go server.
import type {
  Agent,
  Attachment,
  Limits,
  LogLine,
  ModelParams,
  ModelsConfig,
  PromptInfo,
  Plugin,
  PluginTest,
  ProviderInfo,
  SecretInfo,
  Question,
  RepoInfo,
  Role,
  Skill,
  State,
  StreamHandlers,
  Task,
} from './api';
import { ApiError } from './api';

const now = Date.now();
const min = 60_000;

function task(p: Partial<Task> & Pick<Task, 'id' | 'key' | 'repo' | 'title' | 'state'>): Task {
  return {
    body: '',
    priority: 3,
    budget_usd: 2,
    spent_usd: 0,
    parent_key: null,
    source: 'cli',
    external_id: null,
    attempts: 0,
    model_tier: 0,
    branch: null,
    last_report: null,
    merged_sha: null,
    created_at: now - 30 * min,
    updated_at: now - 5 * min,
    ...p,
  };
}

const tasks: Task[] = [
  task({ id: 142, key: 'T-142', repo: 'trading_helper', title: 'Ретрай пачки DLQ с идемпотентным захватом', state: 'running', priority: 2, spent_usd: 0.86, branch: 't-142' }),
  task({ id: 143, key: 'T-143', repo: 'pi-code-fleet', title: 'Жнец просроченных lease и осиротевших worktrees', state: 'review', priority: 3, spent_usd: 1.18, branch: 't-143', last_report: 'PR #212 · reaper worktree' }),
  task({ id: 141, key: 'T-141', repo: 'trading_helper', title: 'Партиционирование execution_journal (миграция 018)', state: 'gate', priority: 4, spent_usd: 0.52, created_at: now - 18 * min }),
  task({ id: 144, key: 'T-144', repo: 'herdr-mux', title: 'Флаг --inherit-cwd при split панели', state: 'running', priority: 1, spent_usd: 0.21 }),
  task({ id: 146, key: 'T-146', repo: 'trading_helper', title: 'Чистая функция расчёта торговых сессий бирж', state: 'gate', priority: 3, source: 'jira', spent_usd: 0.07, created_at: now - 2 * min }),
  task({ id: 145, key: 'T-145', repo: 'pi-code-fleet', title: 'Реплей SSE потока по Last-Event-ID', state: 'queued', priority: 3, source: 'jira' }),
  task({ id: 147, key: 'T-147', repo: 'infra-k3s', title: 'Обновить cert-manager до 1.16', state: 'queued', priority: 4 }),
  task({ id: 139, key: 'T-139', repo: 'herdr-mux', title: 'split --inherit-cwd', state: 'merged', spent_usd: 0.94, merged_sha: '9c1e0a4f', last_report: 'PR #209 · split --inherit-cwd', updated_at: now - 60 * min }),
  task({ id: 138, key: 'T-138', repo: 'pi-code-fleet', title: 'Таймаут heartbeat в RPC', state: 'failed', spent_usd: 2.41, attempts: 3, updated_at: now - 9 * min }),
];

let attachments: Attachment[] = [];
let attachId = 0;

function agent(p: Partial<Agent> & Pick<Agent, 'session_id' | 'role' | 'model'>): Agent {
  return {
    task_key: null,
    state: 'running',
    pid: 28000 + Math.floor(Math.random() * 900),
    ttl_left_s: 28,
    cost_usd: 0.1,
    tokens_in: 20000,
    tokens_out: 2000,
    activity: '',
    waiting_human: false,
    started_at: now - 10 * min,
    ...p,
  };
}

let agents: Agent[] = [
  agent({ session_id: 's-c0a1d2e3', role: 'coordinator', model: 'deepseek/deepseek-v4.1-flash', task_key: null, ttl_left_s: null, cost_usd: 0.09, tokens_in: 18000, activity: 'idle · ждёт события от ядра', started_at: now - 120 * min }),
  agent({ session_id: 's-3fa1c2d0', role: 'worker', model: 'openrouter/z-ai/glm-5.3-flash', task_key: 'T-142', cost_usd: 0.86, tokens_in: 64000, activity: 'running · cargo clippy --all-targets · 1.4s', started_at: now - 9 * min }),
  agent({ session_id: 's-8b2e9910', role: 'worker', model: 'google/gemini-4-hydrogen', task_key: 'T-143', cost_usd: 1.18, ttl_left_s: 25, tokens_in: 41000, activity: 'ждёт CI · checks 3/5 · затем автомердж', started_at: now - 8 * min }),
  agent({ session_id: 's-41d7aa02', role: 'worker', model: 'openrouter/z-ai/glm-5.3-flash', task_key: 'T-141', state: 'hibernated', pid: null, ttl_left_s: null, cost_usd: 0.52, waiting_human: true, activity: 'ждёт человека · Q-19', started_at: now - 40 * min }),
  agent({ session_id: 's-5e66b0c1', role: 'worker', model: 'openrouter/z-ai/glm-5.3-flash', task_key: 'T-144', cost_usd: 0.21, ttl_left_s: 29, tokens_in: 22000, activity: 'running · cargo test pane::split', started_at: now - 5 * min }),
  agent({ session_id: 's-77a0c3f4', role: 'worker', model: 'openrouter/z-ai/glm-5.3-flash', task_key: 'T-146', state: 'hibernated', pid: null, ttl_left_s: null, cost_usd: 0.07, waiting_human: true, activity: 'ждёт секрет binance_testnet_key', started_at: now - 3 * min }),
  agent({ session_id: 's-90ff12ab', role: 'worker', model: 'deepseek/deepseek-v4.1', task_key: 'T-143', cost_usd: 0.4, ttl_left_s: 24, tokens_in: 38000, activity: 'ревью · панель 2/2', started_at: now - 7 * min }),
];

let questions: Question[] = [
  {
    key: 'Q-19', task_key: 'T-141', session_id: 's-41d7aa02', kind: 'decision',
    text: 'Меняем внешний ключ positions_audit на составной (id, created_at) для секционирования PostgreSQL или оставляем BRIN-индекс?',
    options: ['Составной РК (id, created_at)', 'BRIN-индекс, FK без изменений'],
    recommendation: 'Составной РК (id, created_at)', secret_name: null, state: 'open', created_at: now - 18 * min,
  },
  {
    key: 'S-7', task_key: 'T-146', session_id: 's-77a0c3f4', kind: 'secret',
    text: 'binance_testnet_key для интеграционных тестов', options: [], recommendation: null,
    secret_name: 'binance_testnet_key', state: 'open', created_at: now - 2 * min,
  },
];

// `?mock=empty` → empty queue, only the idle coordinator (like v4-empty.png)
if (new URLSearchParams(window.location.search).get('mock') === 'empty') {
  tasks.splice(0, tasks.length);
  agents = agents.filter(a => a.role === 'coordinator');
  questions = [];
}

const t0 = now - 20 * min;
let logId = 1;
const logs: LogLine[] = [];
function L(session: string | null, task_key: string | null, kind: string, text: string, dt: number) {
  logs.push({ id: logId++, ts: t0 + dt * 1000, session_id: session, task_key, kind, text });
}
L('s-c0a1d2e3', null, 'trigger', '[trigger] task_created T-144 ("herdr pane split --inherit-cwd")', 0);
L('s-c0a1d2e3', null, 'tool', 'call get_task_context({ taskId: "T-144" }) → repo bare head 91ac442', 2);
L('s-c0a1d2e3', null, 'text', '[reasoning] Затронуты только cli.rs и pane.rs. Декомпозиция не нужна — прямой запуск одного воркера.', 5);
L('s-c0a1d2e3', null, 'tool', 'call request_worker({ taskId: "T-144", model: "z-ai/glm-5.3-flash", effort: "high", budgetUsd: 1.20 })', 7);
L('s-c0a1d2e3', null, 'state', '[agent_settled] Ход координатора завершён за 7.8s, 0 слотов удерживается.', 8);
L('s-c0a1d2e3', null, 'trigger', '[trigger] lease_expired T-139 → reaper вернул слот в пул', 52);
L('s-c0a1d2e3', null, 'tool', 'call list_queue({ state: "queued" }) → T-145, T-146', 52);
L('s-3fa1c2d0', 'T-142', 'trigger', '[trigger] lease_acquired T-142 · worktree t-142-run-1 смонтирован', 0);
L('s-3fa1c2d0', 'T-142', 'tool', 'read backend/src/handlers/dlq.rs (1..160)', 12);
L('s-3fa1c2d0', 'T-142', 'text', '[thinking] Использую UPDATE dlq_messages SET replayed_at = now() WHERE id = ANY($1) AND replayed_at IS NULL.', 39);
L('s-3fa1c2d0', 'T-142', 'tool', 'edit backend/src/handlers/dlq.rs (+64 -11)', 62);
L('s-3fa1c2d0', 'T-142', 'tool', 'bash cargo test --locked dlq::tests', 101);
L('s-3fa1c2d0', 'T-142', 'result', 'stdout: running 9 tests ... test handlers::dlq::tests::idempotent_replay ... ok', 104);
L('s-3fa1c2d0', 'T-142', 'tool', 'bash git commit -m "feat(dlq): atomic batch replay claim"', 123);
L('s-3fa1c2d0', 'T-142', 'tool', 'bash cargo clippy --all-targets -- -D warnings → 0 warnings', 140);
L('s-8b2e9910', 'T-143', 'result', '[verify_cmd] bun test → 42 passed, 0 failed (3.1s)', 0);
L('s-8b2e9910', 'T-143', 'text', '[policy] Coordinator=claude-opus, worker=glm-5.3-flash (cross-family OK).', 2);
L('s-8b2e9910', 'T-143', 'tool', 'bash git diff origin/main...HEAD -- src/supervisor/reaper.ts', 45);
L('s-8b2e9910', 'T-143', 'text', '[checking] Сверяю: не удалит ли reaper директорию worktree до завершения SIGKILL дочерней группы процессов.', 89);
L('s-8b2e9910', 'T-143', 'text', '[verdict: APPROVED] Ядро пушит и открывает PR, после зелёного CI — автомердж.', 112);
L('s-8b2e9910', 'T-143', 'tool', 'call submit_review({ taskId: "T-143", verdict: "approve" })', 114);
L('s-8b2e9910', 'T-143', 'state', '[handoff] ядро: push origin t-143 → открыт PR #212', 115);
L('s-41d7aa02', 'T-141', 'text', '[escalate] Воркер запросил архитектурное решение по миграции 018_partition_journal.sql:', 0);
L('s-41d7aa02', 'T-141', 'text', 'Вопрос: меняем внешний ключ positions_audit на составной (id, created_at) для секционирования PostgreSQL или оставляем BRIN-индекс?', 0);
L('s-41d7aa02', 'T-141', 'state', '[saved] Сессия JSONL сохранена, слот контейнера освобождён под другие задачи.', 1);
L('s-5e66b0c1', 'T-144', 'trigger', '[trigger] lease_acquired T-144 · worktree t-144-run-1', 10);
L('s-5e66b0c1', 'T-144', 'tool', 'read src/cli.rs (1..220)', 14);
L('s-5e66b0c1', 'T-144', 'tool', 'edit src/pane.rs (+18 -2)', 40);
L('s-77a0c3f4', 'T-146', 'text', '[request_secret] binance_testnet_key для интеграционных тестов', 0);
L('s-77a0c3f4', 'T-146', 'text', 'Зачем: прогнать расчёт торговых сессий против testnet Binance.', 0);
L('s-77a0c3f4', 'T-146', 'state', '[saved] Сессия JSONL сохранена, слот освобождён.', 1);
L('s-77a0c3f4', 'T-146', 'text', 'Агент получит только {{secret:binance_testnet_key}}, значение в контекст модели не попадёт.', 1);
L('s-90ff12ab', 'T-143', 'tool', 'bash git diff --stat origin/main...HEAD', 30);
L('s-90ff12ab', 'T-143', 'text', '[checking] Панель ревью 2/2: проверяю тест на гонку reaper vs heartbeat.', 60);

let skills: Skill[] = [
  { name: 'rust-testing', source: 'github.com/acme/agent-skills', dir: 'skills/rust-testing', description: 'Как гонять cargo test/clippy и читать вывод', model_invocable: true, roles: ['worker'] },
  { name: 'pg-migrations', source: 'github.com/acme/agent-skills', dir: 'skills/pg-migrations', description: 'Правила безопасных миграций PostgreSQL', model_invocable: true, roles: ['worker'] },
  { name: 'release-notes', source: 'local:/home/me/skills', dir: 'release-notes', description: 'Шаблон заметок к релизу', model_invocable: false, roles: ['coordinator'] },
];

const defaultTemplates: Record<Role, string> = {
  coordinator: 'Ты — координатор code418. Ты не пишешь код.\n\n## Состояние\n{{state}}\n\n## События\n{{events}}\n\n## Навыки\n{{skills}}\n',
  worker: 'Ты — воркер. Одна задача, свой worktree.\n\n## Задача\n{{task}}\n\n## Навыки\n{{skills}}\n',
};
const templates: Record<Role, string> = { ...defaultTemplates };
function promptInfo(role: Role): PromptInfo {
  const t = templates[role];
  return {
    role,
    overridden: t !== defaultTemplates[role],
    template: t,
    rendered: t
      .replace('{{state}}', '2 queued · 3 leased · 1 gate')
      .replace('{{events}}', '- task_created T-147')
      .replace('{{task}}', 'T-142 · Ретрай пачки DLQ с идемпотентным захватом')
      .replace('{{skills}}', skills.filter(s => s.model_invocable && s.roles.includes(role)).map(s => `- ${s.name}: ${s.description}`).join('\n')),
  };
}

let providers: ProviderInfo[] = [
  { name: 'anthropic', kind: 'anthropic', base_url: null, api_key_env: 'ANTHROPIC_API_KEY', has_key: true, preset: true, extra: null },
  { name: 'openrouter', kind: 'openai', base_url: 'https://openrouter.ai/api/v1', api_key_env: 'OPENROUTER_API_KEY', has_key: true, preset: true, extra: null },
  { name: 'ollama', kind: 'openai', base_url: 'http://localhost:11434/v1', api_key_env: null, has_key: false, preset: false, extra: { num_ctx: 32768 } },
];

let models: ModelsConfig = {
  coordinator: ['deepseek/deepseek-v4.1-flash', 'anthropic/claude-sonnet-5'],
  worker: ['openrouter/z-ai/glm-5.3-flash', 'deepseek/deepseek-v4.1'],
};

let modelParams: ModelParams = {
  'openrouter/z-ai/glm-5.3-flash': { reasoning: { effort: 'low' } },
};

let limits: Limits = { max_steps: 250, max_attempts: 5, budget_day_usd: 25, budget_task_usd: 2 };

let repos: RepoInfo[] = [
  { name: 'trading_helper', path: '/srv/repos/trading_helper', base: 'main', remote: 'https://github.com/acme/trading_helper.git', has_token: true },
  { name: 'pi-code-fleet', path: '/srv/repos/pi-code-fleet', base: 'main', remote: 'https://github.com/acme/pi-code-fleet.git', has_token: true },
  { name: 'herdr-mux', path: '/srv/repos/herdr-mux', base: 'main', remote: '', has_token: false },
  { name: 'infra-k3s', path: '/srv/repos/infra-k3s', base: 'master', remote: 'https://gitlab.com/acme/infra-k3s.git', has_token: false },
];

let plugins: Plugin[] = [
  { name: 'search', command: 'npx', args: ['-y', '<web-search-mcp-server>'], env: { BRAVE_API_KEY: '{{secret:brave_key}}' }, roles: ['coordinator', 'worker'] },
  { name: 'github', url: 'https://api.githubcopilot.com/mcp/', headers: { Authorization: '••••' }, roles: ['worker'], allow: ['get_issue', 'list_pull_requests', 'get_pull_request'] },
  { name: 'pg', command: 'uvx', args: ['postgres-mcp', '--access-mode=restricted'], env: { DATABASE_URL: '{{secret:pg_ro_url}}' }, roles: ['worker'], disabled: true },
];

let secrets: SecretInfo[] = [
  { name: 'brave_key', scope: 'global', expires_at: null },
  { name: 'pg_ro_url', scope: 'plugin:pg', expires_at: null },
  { name: 'binance_testnet_key', scope: 'task:146', expires_at: now + 24 * 3600_000 },
];

const pluginTools: Record<string, PluginTest['tools']> = {
  search: [
    { name: 'web_search', description: 'Поиск в вебе, возвращает заголовки, ссылки и сниппеты' },
    { name: 'local_search', description: 'Поиск организаций и мест' },
  ],
  github: [
    { name: 'get_issue', description: 'Получить issue по номеру' },
    { name: 'list_pull_requests', description: 'Список PR репозитория' },
    { name: 'get_pull_request', description: 'PR с диффом и статусом проверок' },
    { name: 'create_issue', description: 'Создать issue' },
  ],
};

const listeners = new Set<StreamHandlers>();
function emitState() {
  listeners.forEach(h => h.onState());
}
function pushLog(session: string | null, task_key: string | null, kind: string, text: string) {
  const l: LogLine = { id: logId++, ts: Date.now(), session_id: session, task_key, kind, text };
  logs.push(l);
  listeners.forEach(h => h.onLog(l));
}

function state(): State {
  const running = agents.filter(a => a.state === 'running').length;
  return {
    tasks,
    agents,
    questions: questions.filter(q => q.state === 'open'),
    slots: { used: running, total: 8 },
    budget: { day_usd: 25, spent_today_usd: 6.42 },
    queue: {
      queued: tasks.filter(t => t.state === 'queued').length,
      leased: running,
      gate: tasks.filter(t => t.state === 'gate').length,
    },
    tokens_per_s: 100 + Math.floor(Math.random() * 60),
    repos: repos.map(r => r.name),
  };
}

function resolveQuestion(q: Question) {
  q.state = 'answered';
  const a = agents.find(x => x.session_id === q.session_id);
  if (a) {
    a.waiting_human = false;
    a.state = 'running';
    a.ttl_left_s = 30;
    a.activity = 'running · продолжает после ответа';
  }
  const t = tasks.find(x => x.key === q.task_key);
  if (t) t.state = 'running';
}

const delay = (ms: number) => new Promise(r => setTimeout(r, ms));

export async function mockRequest(method: string, fullPath: string, body: unknown): Promise<unknown> {
  await delay(80);
  const [path, qs] = fullPath.split('?');
  const params = new URLSearchParams(qs ?? '');
  const seg = path.replace(/^\/api\//, '').split('/').map(decodeURIComponent);
  const b = (body ?? {}) as Record<string, unknown>;
  const k = `${method} ${seg[0]}`;

  if (k === 'GET state') return structuredClone(state());
  if (k === 'GET log') {
    const s = params.get('session');
    const lim = Number(params.get('limit') ?? 200);
    return logs.filter(l => !s || l.session_id === s).slice(-lim);
  }
  if (seg[0] === 'attachments' && method === 'POST' && seg.length === 1) {
    const f = body as File;
    if (!(f instanceof File) || !f.name) throw new ApiError(400, 'file is required');
    const a: Attachment = { id: ++attachId, name: f.name, size: f.size };
    attachments.push(a);
    return a;
  }
  if (seg[0] === 'tasks') {
    if (method === 'POST' && seg.length === 1) {
      if (!b.repo || !b.title) throw new ApiError(400, 'repo and title are required');
      const ids = (b.attachment_ids as number[] | undefined) ?? [];
      const atts = ids.map(id => attachments.find(a => a.id === id)).filter((a): a is Attachment => !!a);
      const id = Math.max(...tasks.map(t => t.id)) + 1;
      const t = task({ id, key: `T-${id}`, repo: String(b.repo), title: String(b.title), body: String(b.body ?? ''), state: 'queued', priority: Number(b.priority ?? 3), budget_usd: Number(b.budget_usd ?? 2), source: 'ui', created_at: Date.now(), updated_at: Date.now(), attachments: atts.length ? atts : undefined, attachments_count: atts.length || undefined });
      tasks.push(t);
      pushLog('s-c0a1d2e3', null, 'trigger', `[trigger] task_created ${t.key} ("${t.title}")`);
      emitState();
      return t;
    }
    const t = tasks.find(x => x.key === seg[1]);
    if (!t) throw new ApiError(404, `task ${seg[1]} not found`);
    if (method === 'GET') return t;
    if (seg[2] === 'cancel') {
      t.state = 'aborted';
      agents = agents.filter(a => a.task_key !== t.key);
      questions = questions.filter(q => q.task_key !== t.key);
      emitState();
      return {};
    }
    if (seg[2] === 'retry') {
      if (t.state !== 'failed' && t.state !== 'aborted') throw new ApiError(409, `task ${t.key} is ${t.state}`);
      t.state = 'queued';
      emitState();
      return {};
    }
    if (seg[2] === 'budget') {
      const usd = Number(b.budget_usd);
      if (!(usd > 0)) throw new ApiError(400, 'budget must be greater than 0');
      t.budget_usd = usd;
      t.updated_at = Date.now();
      pushLog(null, t.key, 'budget', `budget set to $${usd} by the operator`);
      emitState();
      return t;
    }
  }
  if (seg[0] === 'questions' && seg[2] === 'answer') {
    const q = questions.find(x => x.key === seg[1] && x.state === 'open');
    if (!q) throw new ApiError(404, `question ${seg[1]} not open`);
    const ans = String(b.answer ?? '');
    if (!ans) throw new ApiError(400, 'empty answer');
    resolveQuestion(q);
    pushLog(q.session_id, q.task_key, 'state', q.kind === 'secret' ? `[secret] ${q.secret_name} сохранён (AES-256-GCM)` : `[answered] ${q.key}: ${ans}`);
    emitState();
    return {};
  }
  if (seg[0] === 'sessions' && seg[2] === 'steer') {
    const a = agents.find(x => x.session_id === seg[1]);
    if (!a) throw new ApiError(404, 'no such session');
    pushLog(a.session_id, a.task_key, 'steer', `[steer] ${String(b.text)}`);
    return {};
  }
  if (seg[0] === 'coordinator' && seg[1] === 'restart') {
    const a = agents.find(x => x.role === 'coordinator');
    if (!a) throw new ApiError(404, 'no coordinator session');
    a.session_id = `s-${Math.random().toString(16).slice(2, 10)}`;
    a.cost_usd = 0;
    a.tokens_in = 0;
    a.tokens_out = 0;
    a.activity = 'restarted · clean session';
    pushLog(a.session_id, null, 'state', `coordinator restarted: clean session ${a.session_id}`);
    emitState();
    return { session_id: a.session_id };
  }
  if (seg[0] === 'skills') {
    if (method === 'GET') return skills;
    if (method === 'POST' && seg[1] === 'install') {
      const name = String(b.name || String(b.source).split('/').pop() || 'skill');
      const s: Skill = { name, source: String(b.source), dir: String(b.path ?? '.'), description: 'Установлен из ' + String(b.source), model_invocable: true, roles: ['worker'] };
      skills = [...skills.filter(x => x.name !== name), s];
      return [s];
    }
    if (method === 'PATCH') {
      const s = skills.find(x => x.name === seg[1]);
      if (!s) throw new ApiError(404, 'no such skill');
      if (b.roles) s.roles = b.roles as Role[];
      if (typeof b.model_invocable === 'boolean') s.model_invocable = b.model_invocable;
      return s;
    }
    if (method === 'DELETE' && seg[1] === 'source') {
      skills = skills.filter(x => x.source !== seg[2]);
      return {};
    }
  }
  if (seg[0] === 'prompts') {
    if (method === 'GET') return (['coordinator', 'worker'] as Role[]).map(promptInfo);
    const role = seg[1] as Role;
    if (method === 'PUT') templates[role] = String(b.template ?? '');
    if (method === 'DELETE') templates[role] = defaultTemplates[role];
    return promptInfo(role);
  }
  if (seg[0] === 'providers') {
    if (method === 'GET') return providers;
    const name = seg[1];
    if (method === 'PUT') {
      const prev = providers.find(p => p.name === name);
      const p: ProviderInfo = {
        name,
        kind: (b.kind as ProviderInfo['kind']) ?? 'openai',
        base_url: (b.base_url as string) || null,
        api_key_env: (b.api_key_env as string) || null,
        has_key: !!b.api_key || !!b.api_key_env || !!prev?.has_key,
        preset: false,
        extra: (b.extra as Record<string, unknown>) ?? null,
      };
      providers = [...providers.filter(x => x.name !== name), p];
      return p;
    }
    if (method === 'DELETE') {
      providers = providers.filter(x => x.name !== name);
      return {};
    }
    if (seg[2] === 'test') {
      await delay(400);
      return name === 'ollama' ? { ok: false, error: 'connect ECONNREFUSED 127.0.0.1:11434', ms: 3 } : { ok: true, reply: 'pong', ms: 412 };
    }
    if (seg[2] === 'models') return name === 'ollama' ? ['qwen3-coder:30b', 'llama4:16x17b'] : ['z-ai/glm-5.3-flash', 'deepseek/deepseek-v4.1', 'google/gemini-4-hydrogen'];
  }
  if (seg[0] === 'models') {
    if (method === 'PUT') models = b as unknown as ModelsConfig;
    return models;
  }
  if (seg[0] === 'model-params') {
    if (method === 'PUT') modelParams = b as unknown as ModelParams;
    return modelParams;
  }
  if (seg[0] === 'limits') {
    if (method === 'PUT') limits = { ...limits, ...(b as Partial<Limits>) };
    return { ...limits };
  }
  if (seg[0] === 'repos') {
    if (method === 'GET') return repos;
    if (method === 'PUT') {
      const prev = repos.find(x => x.name === seg[1]);
      const r: RepoInfo = {
        name: seg[1],
        path: String(b.path),
        base: String(b.base || 'main'),
        remote: String(b.remote || ''),
        has_token: !!b.token || !!prev?.has_token,
      };
      repos = [...repos.filter(x => x.name !== seg[1]), r];
      emitState();
      return r;
    }
    if (method === 'DELETE') {
      repos = repos.filter(x => x.name !== seg[1]);
      emitState();
      return {};
    }
  }
  if (seg[0] === 'plugins') {
    if (method === 'GET') return plugins;
    const name = seg[1];
    if (method === 'PUT') {
      const hasCmd = !!b.command, hasUrl = !!b.url;
      if (hasCmd === hasUrl) throw new ApiError(400, 'exactly one of command or url is required');
      const prev = plugins.find(x => x.name === name);
      const keep = (m: unknown, old?: Record<string, string>) => {
        if (!m) return undefined;
        const out: Record<string, string> = {};
        for (const [k, v] of Object.entries(m as Record<string, string>)) out[k] = v === '••••' ? (old?.[k] ?? '') && '••••' : v.startsWith('{{secret:') ? v : '••••';
        return out;
      };
      const p: Plugin = { ...(b as Omit<Plugin, 'name'>), name, env: keep(b.env, prev?.env), headers: keep(b.headers, prev?.headers) };
      plugins = [...plugins.filter(x => x.name !== name), p];
      return plugins;
    }
    if (method === 'DELETE') {
      plugins = plugins.filter(x => x.name !== name);
      return {};
    }
    if (seg[2] === 'test') {
      await delay(500);
      const pl = plugins.find(x => x.name === name);
      if (!pl) throw new ApiError(404, 'no such plugin');
      const tools = pluginTools[name];
      return tools ? { ok: true, ms: 840, tools } : { ok: false, ms: 1203, tools: [], error: `spawn ${pl.command ?? pl.url}: process exited with code 1` };
    }
  }
  if (seg[0] === 'secrets') {
    if (method === 'GET') return secrets;
    const name = seg[1];
    if (method === 'PUT') {
      if (!b.value) throw new ApiError(400, 'empty value');
      const scope = String(b.scope ?? 'global');
      secrets = [...secrets.filter(x => !(x.name === name && x.scope === scope)), { name, scope, expires_at: null }];
      return {};
    }
    if (method === 'DELETE') {
      const scope = params.get('scope') ?? 'global';
      secrets = secrets.filter(x => !(x.name === name && x.scope === scope));
      return {};
    }
  }
  throw new ApiError(404, `mock: no route ${method} ${path}`);
}

const chatter: Record<string, string[]> = {
  worker: ['tool|read src/lib.rs (1..120)', 'tool|bash cargo test --locked', 'result|stdout: test result: ok. 12 passed', 'text|[thinking] Проверю граничный случай пустой пачки.', 'tool|edit src/lib.rs (+8 -3)'],
  coordinator: ['trigger|[trigger] heartbeat T-142', 'tool|call list_queue({ state: "queued" }) → T-145, T-147'],
};

export function mockStream(h: StreamHandlers): () => void {
  listeners.add(h);
  h.onStatus?.(true);
  const iv = window.setInterval(() => {
    const live = agents.filter(a => a.state === 'running');
    if (!live.length) return;
    const a = live[Math.floor(Math.random() * live.length)];
    const lines = chatter[a.role];
    const [kind, text] = lines[Math.floor(Math.random() * lines.length)].split('|');
    pushLog(a.session_id, a.task_key, kind, text);
    agents.forEach(x => {
      if (x.ttl_left_s != null) x.ttl_left_s = x.ttl_left_s <= 1 ? 30 : x.ttl_left_s - 2;
    });
    a.cost_usd = +(a.cost_usd + 0.01).toFixed(2);
    a.tokens_in += 800;
    if (Math.random() < 0.3) emitState();
  }, 2000);
  return () => {
    window.clearInterval(iv);
    listeners.delete(h);
  };
}
