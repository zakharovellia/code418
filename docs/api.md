# code418 HTTP API (v1)

Бэкенд на Go (`code418 serve`) слушает `127.0.0.1:4180` по умолчанию. Веб-интерфейс (Vite + React, `web/`) собирается в `web/dist` и раздаётся тем же сервером с `/`. Всё, что под `/api`, — JSON.

## Авторизация

Каждый запрос несёт `Authorization: Bearer <token>`. Только SSE (`GET /api/stream`) принимает токен в `?token=`: EventSource не умеет заголовки. На остальных маршрутах токен в строке запроса игнорируется.

- Админский токен создаётся при первом `code418 serve` и печатается в консоль ссылкой `http://127.0.0.1:4180/#token=<token>`. Веб-интерфейс забирает токен из hash, кладёт в `localStorage` и чистит hash.
- Токены внешних систем: `code418 token create <name>`. Имя токена становится `source` задачи.
- Внешние токены имеют доступ только к `/api/tasks*`, видят созданные ими задачи и не могут задать бюджет выше дневного лимита. Админский — ко всему.

Ошибки: HTTP 4xx/5xx и тело `{"error": "текст"}`.

## Типы

```ts
type TaskState = 'queued' | 'running' | 'review' | 'gate' | 'merged' | 'failed' | 'aborted' | 'split';

interface Task {
  id: number; key: string;            // "T-12"
  repo: string; title: string; body: string;
  priority: number;                   // 1 (высший) .. 4
  state: TaskState;
  budget_usd: number; spent_usd: number;
  parent_key: string | null;
  source: string;                     // "cli" | "ui" | имя токена API
  external_id: string | null;
  attempts: number; model_tier: number;
  branch: string | null;
  last_report: string | null;         // последний отчёт воркера или замечания координатора
  merged_sha: string | null;
  created_at: number; updated_at: number;   // unix ms
  attachments?: Attachment[];         // список вложений; в списке задач вместо него приходит только attachments_count
  attachments_count?: number;
}

interface Attachment {              // файл, приложенный оператором к задаче (read-only вход для воркера)
  id: number; name: string; size: number;
  mime?: string;                    // из заголовка part, по умолчанию application/octet-stream
  created_at: number;
}

type Role = 'coordinator' | 'worker';

interface Agent {
  session_id: string;                 // "s-3fa1c2d0"
  task_key: string | null;            // null у координатора
  role: Role;
  model: string;                      // "openrouter/z-ai/glm-4.6"
  state: 'running' | 'hibernated';
  pid: number | null;
  ttl_left_s: number | null;          // сколько осталось до истечения аренды
  cost_usd: number; tokens_in: number; tokens_out: number;
  activity: string;                   // одна строка: что делает сейчас
  waiting_human: boolean;             // есть открытый вопрос → панель поднимается на первую вкладку
  started_at: number;
}

interface Question {
  key: string;                        // "Q-7"
  task_key: string; session_id: string;
  kind: 'decision' | 'secret' | 'budget' | 'failed';
  text: string;
  options: string[];                  // для decision; пусто для secret
  recommendation: string | null;
  secret_name: string | null;         // для kind=secret
  state: 'open' | 'answered';
  created_at: number;
}

interface LogLine {
  id: number; ts: number;
  session_id: string | null; task_key: string | null;
  kind: string;                       // 'text' | 'tool' | 'result' | 'error' | 'trigger' | 'state' | 'steer' | ...
  text: string;                       // уже без секретов
}

interface State {
  tasks: Task[];                      // все незавершённые + последние 50 завершённых
  agents: Agent[];                    // живые и спящие сессии
  questions: Question[];              // только open
  slots: { used: number; total: number };
  budget: { day_usd: number; spent_today_usd: number };
  queue: { queued: number; leased: number; gate: number };
  tokens_per_s: number;               // за последние 60 с
  repos: string[];
}

interface Skill {
  name: string; source: string; dir: string; description: string;
  model_invocable: boolean;           // false → не попадает в каталог промта, только явный вызов
  roles: Role[];
}

interface PromptInfo { role: Role; overridden: boolean; template: string; rendered: string }

interface ProviderInfo {
  name: string; kind: 'anthropic' | 'openai' | 'mock';
  base_url: string | null; api_key_env: string | null;
  has_key: boolean;                   // ключ есть (в базе или в env); сам ключ не отдаётся никогда
  preset: boolean;                    // это встроенный пресет, а не запись из конфига
  extra: Record<string, unknown> | null;
}

interface RepoInfo { name: string; path: string; base: string; remote: string; has_token: boolean }

interface Plugin {                    // MCP-сервер, чьи инструменты получают агенты указанных ролей
  name: string;
  command?: string; args?: string[];  // stdio: команда запуска (например "npx", ["-y", "some-mcp-server"])
  env?: Record<string, string>;       // значения могут содержать {{secret:name}}; литеральные значения ключей отдаются как "••••"
  url?: string;                       // Streamable HTTP вместо command
  headers?: Record<string, string>;   // так же: {{secret:name}} или "••••"
  roles: Role[];                      // кому доступны инструменты
  allow?: string[];                   // только эти инструменты сервера; пусто = все
  disabled?: boolean;
}

interface PluginTest { ok: boolean; ms: number; tools: { name: string; description: string }[]; error?: string }
// tools — все инструменты сервера под их собственными именами, allow-list не применён.
// Модель видит их как "<plugin>__<tool>", и только те, что прошли allow-list.

interface SecretInfo { name: string; scope: string; expires_at: number | null }  // scope: "global" | "plugin:<name>" | "task:<id>"

type ModelsConfig = Record<Role, string[]>;   // ref "<provider>/<model>", от слабой к сильной; воркеры семейства координатора пропускаются
type ModelParams = Record<string, Record<string, unknown>>;   // ref -> поля тела запроса, например {"reasoning": {"effort": "low"}}
type Limits = { max_steps: number; max_attempts: number; budget_day_usd: number; budget_task_usd: number };   // шаги воркера на попытку, попыток на задачу, дневной лимит расходов и бюджет по умолчанию (0 = без ограничения)
```

## Эндпоинты

| Метод и путь | Тело | Ответ |
| --- | --- | --- |
| `GET /api/state` | | `State` |
| `GET /api/stream?token=` | | SSE: `event: log` с `LogLine`, `event: state` с `{}` (сигнал перечитать `/api/state`) |
| `GET /api/log?session=<id>&limit=200&after=<id>` | | `LogLine[]`, старые первыми. Без `session` — общий лог. `after` возвращает строки новее указанного id (догон после потери событий SSE) |
| `POST /api/attachments` | multipart/form-data, ровно один файл в поле `file`, до 20 МиБ | `Attachment`, код 201. Только админский токен. Имя файла сводится к базовому (без управляющих символов, до 200 символов); пустое тело и пустое имя — ошибка. Файл хранится вне репозиториев и попадает воркеру как read-only путь |
| `POST /api/tasks` | `{repo, title, body?, priority?, budget_usd?, external_id?, attachment_ids?}` | `Task`. Повтор с тем же `external_id` от того же источника возвращает существующую задачу, код 200 вместо 201 (уже привязанные вложения не перевешиваются). `budget_usd` внешнего токена ограничен `budget.day_usd`. `attachment_ids` принимает только админский токен, иначе 400; несуществующий или уже занятый id — 400 |
| `GET /api/tasks/:key` | | `Task` с полями `attachments` и `attachments_count` |
| `POST /api/tasks/:key/cancel` | | `{}` |
| `POST /api/tasks/:key/retry` | | `{}` — вернуть `failed`/`aborted` в очередь |
| `POST /api/tasks/:key/budget` | `{budget_usd}` | `Task` — изменить бюджет задачи; задача с исчерпанным бюджетом снова может запуститься |
| `POST /api/questions/:key/answer` | `{answer: string}` | `{}`. Для `decision` — текст варианта или свой текст. Для `secret` — значение секрета (шифруется, в логи не попадает). Для `budget` — новая сумма в $ или `"stop"` |
| `POST /api/sessions/:id/steer` | `{text}` | `{}` |
| `POST /api/coordinator/restart` | | `{"session_id": "s-…"}` — перезапуск координатора с чистой сессией; воркеры и задачи не затрагиваются |
| `GET /api/skills` | | `Skill[]` |
| `POST /api/skills/install` | `{source, path?, name?}` — git URL или локальный путь | `Skill[]` установленных |
| `PATCH /api/skills/:name` | `{roles?: Role[], model_invocable?: boolean}` | `Skill` |
| `DELETE /api/skills/source/:source` | | `{}` |
| `GET /api/prompts` | | `PromptInfo[]` |
| `PUT /api/prompts/:role` | `{template}` | `PromptInfo` |
| `DELETE /api/prompts/:role` | | `PromptInfo` (сброс к дефолту) |
| `GET /api/providers` | | `ProviderInfo[]` (из конфига + пресеты) |
| `PUT /api/providers/:name` | `{kind, base_url?, api_key?, api_key_env?, extra?}` | `ProviderInfo`. `api_key` шифруется и хранится в базе |
| `DELETE /api/providers/:name` | | `{}` |
| `POST /api/providers/:name/test` | `{model}` | `{ok: boolean, reply?: string, error?: string, ms: number}` |
| `GET /api/providers/:name/models` | | `string[]` (через `GET <base_url>/models`) |
| `GET /api/models` | | `ModelsConfig` |
| `PUT /api/models` | `ModelsConfig` | `ModelsConfig` |
| `GET /api/model-params` | | `ModelParams` |
| `PUT /api/model-params` | `ModelParams` | `ModelParams`. По ключу-ref модели; значения подмешиваются в тело запроса после `extra` провайдера, так что могут переопределить `max_tokens`, `reasoning` и прочее |
| `GET /api/limits` | | `Limits` |
| `PUT /api/limits` | `{max_steps?, max_attempts?, budget_day_usd?, budget_task_usd?}` | `Limits`. Бюджеты: 0 — без ограничения. Действует для сессий, запущенных после сохранения |
| `GET /api/plugins` | | `Plugin[]` |
| `PUT /api/plugins/:name` | `Plugin` без `name`. Ровно одно из `command` или `url`. Значение `"••••"` в env/headers оставляет сохранённое | `Plugin[]` |
| `DELETE /api/plugins/:name` | | `{}` |
| `POST /api/plugins/:name/test` | | `PluginTest`: запускает сервер, читает список инструментов, останавливает |
| `GET /api/secrets` | | `SecretInfo[]` (без ключей провайдеров; значения не отдаются никогда) |
| `PUT /api/secrets/:name` | `{scope?, value}` | `{}`. `scope` по умолчанию `global` |
| `DELETE /api/secrets/:name?scope=` | | `{}` |
| `GET /api/repos` | | `RepoInfo[]` |
| `PUT /api/repos/:name` | `{path, base?, remote?, token?}` | `RepoInfo`. Нет пути: с `remote` ядро клонирует репозиторий, без него делает `git init` с пустым базовым коммитом. `token` (GitHub/GitLab PAT) шифруется и используется для clone и push; пустой сохраняет прежний. Запрос воркера на общий git-токен (`github_token`, `gh_token`, `git_token`, …) разрешается из PAT этого репозитория, и вопрос оператору не задаётся |
| `DELETE /api/repos/:name` | | `{}` |
