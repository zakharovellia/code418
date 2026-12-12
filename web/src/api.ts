// Types and a small typed client for the code418 HTTP API (docs/api.md).

export type TaskState = 'queued' | 'running' | 'review' | 'gate' | 'merged' | 'failed' | 'aborted' | 'split';

/** Read-only file the operator attached to a task. */
export interface Attachment {
  id: number;
  name: string;
  size: number;
}

export interface Task {
  id: number;
  key: string;
  repo: string;
  title: string;
  body: string;
  priority: number;
  state: TaskState;
  budget_usd: number;
  spent_usd: number;
  parent_key: string | null;
  source: string;
  external_id: string | null;
  attempts: number;
  model_tier: number;
  branch: string | null;
  last_report: string | null;
  merged_sha: string | null;
  created_at: number;
  updated_at: number;
  attachments?: Attachment[];
  attachments_count?: number;
}

export type Role = 'coordinator' | 'worker';
export const ROLES: Role[] = ['coordinator', 'worker'];

export interface Agent {
  session_id: string;
  task_key: string | null;
  role: Role;
  model: string;
  state: 'running' | 'hibernated';
  pid: number | null;
  ttl_left_s: number | null;
  cost_usd: number;
  tokens_in: number;
  tokens_out: number;
  activity: string;
  waiting_human: boolean;
  started_at: number;
}

export interface Question {
  key: string;
  task_key: string;
  session_id: string;
  kind: 'decision' | 'secret' | 'budget' | 'failed';
  text: string;
  options: string[];
  recommendation: string | null;
  secret_name: string | null;
  state: 'open' | 'answered';
  created_at: number;
}

export interface LogLine {
  id: number;
  ts: number;
  session_id: string | null;
  task_key: string | null;
  kind: string;
  text: string;
}

export interface State {
  tasks: Task[];
  agents: Agent[];
  questions: Question[];
  slots: { used: number; total: number };
  budget: { day_usd: number; spent_today_usd: number };
  queue: { queued: number; leased: number; gate: number };
  tokens_per_s: number;
  repos: string[];
}

export interface Skill {
  name: string;
  source: string;
  dir: string;
  description: string;
  model_invocable: boolean;
  roles: Role[];
}

export interface PromptInfo {
  role: Role;
  overridden: boolean;
  template: string;
  rendered: string;
}

export type ProviderKind = 'anthropic' | 'openai' | 'mock';

export interface ProviderInfo {
  name: string;
  kind: ProviderKind;
  base_url: string | null;
  api_key_env: string | null;
  has_key: boolean;
  preset: boolean;
  extra: Record<string, unknown> | null;
}

export interface ProviderPut {
  kind: ProviderKind;
  base_url?: string;
  api_key?: string;
  api_key_env?: string;
  extra?: Record<string, unknown>;
}

export interface ProviderTestResult {
  ok: boolean;
  reply?: string;
  error?: string;
  ms: number;
}

export interface RepoInfo {
  name: string;
  path: string;
  base: string;
  remote: string;
  has_token: boolean;
}

export interface RepoPut {
  path: string;
  base?: string;
  remote?: string;
  token?: string; // GitHub/GitLab PAT; empty keeps the stored one
}

export type ModelsConfig = Record<Role, string[]>;

/** Request body fields per model ref, merged after the provider's `extra`. */
export type ModelParams = Record<string, Record<string, unknown>>;

/** Worker limits: steps per attempt, attempts per task and the budget caps, editable in the LIMITS tab. */
export interface Limits {
  max_steps: number;
  max_attempts: number;
  budget_day_usd: number;
  budget_task_usd: number;
}

/** MCP server whose tools are given to agents of `roles` as "<plugin>__<tool>". */
export interface Plugin {
  name: string;
  command?: string;
  args?: string[];
  env?: Record<string, string>; // "{{secret:x}}" handles or "••••" for masked literals
  url?: string;
  headers?: Record<string, string>;
  roles: Role[];
  allow?: string[];
  disabled?: boolean;
}

/** Sending this value back in env/headers keeps the stored literal. */
export const MASKED = '••••';

export interface PluginTest {
  ok: boolean;
  ms: number;
  tools: { name: string; description: string }[];
  error?: string;
}

export interface SecretInfo {
  name: string;
  scope: string; // "global" | "plugin:<name>" | "task:<id>"
  expires_at: number | null;
}

export interface NewTask {
  repo: string;
  title: string;
  body?: string;
  priority?: number;
  budget_usd?: number;
  external_id?: string;
  attachment_ids?: number[];
}

// ---------- token ----------

const TOKEN_KEY = 'code418.token';

export const isMock = new URLSearchParams(window.location.search).has('mock');

/** Reads `#token=` from the URL (stores it and clears the hash), then returns the stored token. */
export function initToken(): string | null {
  const m = window.location.hash.match(/token=([^&]+)/);
  if (m) {
    setToken(decodeURIComponent(m[1]));
    history.replaceState(null, '', window.location.pathname + window.location.search);
  }
  return getToken();
}

export function getToken(): string | null {
  if (isMock) return 'mock';
  try {
    return localStorage.getItem(TOKEN_KEY);
  } catch {
    return null;
  }
}

export function setToken(t: string) {
  try {
    localStorage.setItem(TOKEN_KEY, t);
  } catch {
    /* ignore */
  }
}

export function clearToken() {
  try {
    localStorage.removeItem(TOKEN_KEY);
  } catch {
    /* ignore */
  }
}

let onUnauthorized: () => void = () => {};
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

// ---------- fetch ----------

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';

async function req<T>(method: Method, path: string, body?: unknown): Promise<T> {
  if (isMock) {
    const { mockRequest } = await import('./mock');
    return mockRequest(method, path, body) as Promise<T>;
  }
  const headers: Record<string, string> = {};
  const token = getToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const res = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 401) {
    onUnauthorized();
    throw new ApiError(401, 'unauthorized');
  }
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  if (!res.ok) {
    const errField = data && typeof data === 'object' ? (data as { error?: unknown }).error : undefined;
    const msg = errField ? String(errField) : `HTTP ${res.status}`;
    throw new ApiError(res.status, msg);
  }
  return data as T;
}

/** Uploads one file to POST /api/attachments (multipart). Follows the req error handling. */
export async function uploadAttachment(file: File): Promise<Attachment> {
  if (isMock) {
    const { mockRequest } = await import('./mock');
    return mockRequest('POST', '/api/attachments', file) as Promise<Attachment>;
  }
  const headers: Record<string, string> = {};
  const token = getToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  const body = new FormData();
  body.append('file', file);
  const res = await fetch('/api/attachments', { method: 'POST', headers, body });
  if (res.status === 401) {
    onUnauthorized();
    throw new ApiError(401, 'unauthorized');
  }
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  if (!res.ok) {
    const errField = data && typeof data === 'object' ? (data as { error?: unknown }).error : undefined;
    throw new ApiError(res.status, errField ? String(errField) : `HTTP ${res.status}`);
  }
  return data as Attachment;
}

const e = encodeURIComponent;
type Empty = Record<string, never>;

export const api = {
  state: () => req<State>('GET', '/api/state'),
  log: (session?: string, limit = 200, after = 0) =>
    req<LogLine[]>(
      'GET',
      `/api/log?${session ? `session=${e(session)}&` : ''}limit=${limit}${after > 0 ? `&after=${after}` : ''}`,
    ),

  createTask: (t: NewTask) => req<Task>('POST', '/api/tasks', t),
  task: (key: string) => req<Task>('GET', `/api/tasks/${e(key)}`),
  cancelTask: (key: string) => req<Empty>('POST', `/api/tasks/${e(key)}/cancel`),
  retryTask: (key: string) => req<Empty>('POST', `/api/tasks/${e(key)}/retry`),
  putTaskBudget: (key: string, budget_usd: number) => req<Task>('POST', `/api/tasks/${e(key)}/budget`, { budget_usd }),

  answer: (qkey: string, answer: string) => req<Empty>('POST', `/api/questions/${e(qkey)}/answer`, { answer }),
  steer: (session: string, text: string) => req<Empty>('POST', `/api/sessions/${e(session)}/steer`, { text }),
  restartCoordinator: () => req<{ session_id: string }>('POST', '/api/coordinator/restart'),

  skills: () => req<Skill[]>('GET', '/api/skills'),
  installSkill: (b: { source: string; path?: string; name?: string }) => req<Skill[]>('POST', '/api/skills/install', b),
  patchSkill: (name: string, b: { roles?: Role[]; model_invocable?: boolean }) =>
    req<Skill>('PATCH', `/api/skills/${e(name)}`, b),
  deleteSkillSource: (source: string) => req<Empty>('DELETE', `/api/skills/source/${e(source)}`),

  prompts: () => req<PromptInfo[]>('GET', '/api/prompts'),
  putPrompt: (role: Role, template: string) => req<PromptInfo>('PUT', `/api/prompts/${role}`, { template }),
  resetPrompt: (role: Role) => req<PromptInfo>('DELETE', `/api/prompts/${role}`),

  providers: () => req<ProviderInfo[]>('GET', '/api/providers'),
  putProvider: (name: string, b: ProviderPut) => req<ProviderInfo>('PUT', `/api/providers/${e(name)}`, b),
  deleteProvider: (name: string) => req<Empty>('DELETE', `/api/providers/${e(name)}`),
  testProvider: (name: string, model: string) =>
    req<ProviderTestResult>('POST', `/api/providers/${e(name)}/test`, { model }),
  providerModels: (name: string) => req<string[]>('GET', `/api/providers/${e(name)}/models`),

  models: () => req<ModelsConfig>('GET', '/api/models'),
  putModels: (m: ModelsConfig) => req<ModelsConfig>('PUT', '/api/models', m),
  modelParams: () => req<ModelParams>('GET', '/api/model-params'),
  putModelParams: (m: ModelParams) => req<ModelParams>('PUT', '/api/model-params', m),
  limits: () => req<Limits>('GET', '/api/limits'),
  putLimits: (l: Limits) => req<Limits>('PUT', '/api/limits', l),

  repos: () => req<RepoInfo[]>('GET', '/api/repos'),
  putRepo: (name: string, b: RepoPut) => req<RepoInfo>('PUT', `/api/repos/${e(name)}`, b),
  deleteRepo: (name: string) => req<Empty>('DELETE', `/api/repos/${e(name)}`),

  plugins: () => req<Plugin[]>('GET', '/api/plugins'),
  putPlugin: (name: string, b: Omit<Plugin, 'name'>) => req<Plugin[]>('PUT', `/api/plugins/${e(name)}`, b),
  deletePlugin: (name: string) => req<Empty>('DELETE', `/api/plugins/${e(name)}`),
  testPlugin: (name: string) => req<PluginTest>('POST', `/api/plugins/${e(name)}/test`),

  secrets: () => req<SecretInfo[]>('GET', '/api/secrets'),
  putSecret: (name: string, value: string, scope?: string) =>
    req<Empty>('PUT', `/api/secrets/${e(name)}`, { scope, value }),
  deleteSecret: (name: string, scope: string) =>
    req<Empty>('DELETE', `/api/secrets/${e(name)}?scope=${e(scope)}`),
};

// ---------- SSE ----------

export interface StreamHandlers {
  onLog: (l: LogLine) => void;
  onState: () => void;
  onStatus?: (connected: boolean) => void;
}

/** Opens /api/stream with reconnect (exponential backoff up to 15 s). Returns a close function. */
export function openStream(h: StreamHandlers): () => void {
  if (isMock) {
    let stop: (() => void) | null = null;
    let closed = false;
    import('./mock').then(m => {
      if (!closed) stop = m.mockStream(h);
    });
    return () => {
      closed = true;
      stop?.();
    };
  }
  let es: EventSource | null = null;
  let timer: number | undefined;
  let delay = 1000;
  let closed = false;

  const connect = () => {
    if (closed) return;
    es = new EventSource(`/api/stream?token=${e(getToken() ?? '')}`);
    es.onopen = () => {
      delay = 1000;
      h.onStatus?.(true);
      h.onState(); // resync after (re)connect
    };
    es.addEventListener('log', ev => {
      try {
        h.onLog(JSON.parse((ev as MessageEvent).data) as LogLine);
      } catch {
        /* ignore malformed */
      }
    });
    es.addEventListener('state', () => h.onState());
    es.onerror = () => {
      h.onStatus?.(false);
      es?.close();
      es = null;
      if (closed) return;
      timer = window.setTimeout(connect, delay);
      delay = Math.min(delay * 2, 15000);
    };
  };
  connect();
  return () => {
    closed = true;
    window.clearTimeout(timer);
    es?.close();
  };
}
