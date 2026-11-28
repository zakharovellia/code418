# code418

Агент-координатор: берёт задачи из очереди в SQLite, раздаёт их сабагентам в отдельных git worktree, сам читает дифф каждой правки (воркеры при этом всегда на модели другого семейства), проверяет и мерджит. Человека зовёт только за решением, секретом или если задача провалилась трижды.

- Спека: [docs/macro-spec.md](docs/macro-spec.md)
- HTTP API: [docs/api.md](docs/api.md)
- Макеты: `code418.penpot` (MERGED · v4), скриншоты в `docs/design/`

## Сборка

Нужны Go 1.24+ и Node 22+ (только для веб-интерфейса).

```sh
go build -o bin/code418 ./cmd/code418
cd web && npm install && npm run build && cd ..
```

## Первый запуск

```sh
# 1. Провайдер. Пресеты: anthropic, openai, openrouter, deepseek, gemini, mistral, xai, groq, ollama, vllm, lmstudio.
#    Ключ спрашивается скрыто и хранится зашифрованным (AES-256-GCM), в config.json его нет.
bin/code418 provider add openrouter --key
bin/code418 provider add mybox --url http://10.0.0.5:8000/v1 --key   # свой vLLM / Ollama / любой OpenAI-совместимый
bin/code418 provider test mybox Qwen/Qwen3-32B

# 2. Модели. Координатор ревьюит каждый дифф, поэтому воркеры из его семейства пропускаются.
#    Воркеры — лестница эскалации, от слабой к сильной.
bin/code418 models set coordinator anthropic/claude-opus-5-5
bin/code418 models set worker openrouter/z-ai/glm-4.6,openrouter/deepseek/deepseek-chat,openrouter/google/gemini-2.5-pro

# 3. Репозиторий. Если пути нет, с --remote ядро склонирует его, без ссылки сделает git init.
#    PAT для приватного GitHub/GitLab спрашивается скрыто и хранится зашифрованным.
bin/code418 repo add trading_helper ~/code/trading_helper --base main
bin/code418 repo add private ~/code/private --remote https://github.com/you/private.git --token

# 4. Сервер. В консоли будет ссылка с токеном для веб-интерфейса.
bin/code418 serve
```

Задачи ставятся из веб-интерфейса (`+ Новая задача` или `:task <repo> <текст>`), через CLI (`code418 task add`) или из внешних систем:

```sh
TOKEN=$(bin/code418 token create jira)
curl -H "authorization: Bearer $TOKEN" -d '{"repo":"trading_helper","title":"...","external_id":"JIRA-42"}' http://127.0.0.1:4180/api/tasks
```

## Docker

```sh
docker compose up -d --build
docker compose logs code418 | grep token=   # ссылка на веб-интерфейс с админ-токеном
```

`.env` не обязателен: ключи и модели добавляются в веб-интерфейсе. Скопируйте `.env.example` в `.env`, чтобы задать ключи, каталог репозиториев, UID/GID или порт до первого запуска.

Контейнер хранит конфиг, базу, сессии и worktree в томе `code418-data`. Каталог тома принадлежит UID/GID 1000; если ваш пользователь другой, выполните `docker compose run --rm --user root code418 chown -R "$UID:$GID" /var/lib/code418` один раз после первого запуска.

Репозитории добавляются на вкладке PROVIDERS. Путь указывается внутри контейнера (`/repos/...`), для приватного репозитория рядом есть поля ссылки и PAT: если пути ещё нет, code418 склонирует его по ссылке, а без ссылки сделает `git init`.

Сборка за прокси или с внутренним Debian-зеркалом:

```sh
HTTP_PROXY=http://host:3128 docker compose build \
  --build-arg APT_DEBIAN=http://mirror/debian \
  --build-arg APT_DEBIAN_SECURITY=http://mirror/debian-security
```

Модели на хосте (Ollama, vLLM) доступны из контейнера по адресу `http://host.docker.internal:11434/v1`. На Linux добавьте в сервис `extra_hosts: ["host.docker.internal:host-gateway"]`.

## Скиллы и промты

```sh
bin/code418 skills install https://github.com/cursor/plugins --path pstack --name pstack
bin/code418 skills list
bin/code418 skills auto principle-prove-it-works on      # показать скилл в каталоге промта
bin/code418 skills roles swarm coordinator               # кому доступен
bin/code418 prompt show worker                           # итоговый системный промт
bin/code418 prompt edit coordinator                      # правка в $EDITOR, сброс: prompt reset coordinator
```

То же самое есть во вкладках SKILLS, PROMPTS и PROVIDERS веб-интерфейса.

## Плагины (MCP)

Плагин — это любой MCP-сервер. Его инструменты получают агенты выбранных ролей под именем `<плагин>__<инструмент>`.

```sh
# Пример: веб-поиск для воркеров и координатора. Пакет сервера — пример, подставьте нужный (Brave, Tavily, Exa, SearXNG…).
bin/code418 secret set brave_key --plugin search                       # ключ спрашивается скрыто
bin/code418 plugin add search --command "npx -y <brave-search-mcp-server>" \
  --env 'BRAVE_API_KEY={{secret:brave_key}}' --roles worker,coordinator
bin/code418 plugin test search                                          # запустит сервер и покажет его инструменты

# Удалённый сервер по HTTP
bin/code418 plugin add github --url https://example.com/mcp --header 'Authorization=Bearer {{secret:gh_token}}' --roles worker
```

То же — на вкладке PLUGINS веб-интерфейса.

## Проверка

```sh
go test ./...
scripts/e2e.sh   # mock-провайдер, без сети: мердж, gate, секреты, 3 провала, reaper и abort, MCP-плагин
cd web && npm ci && npm run build   # проверка типов и сборка интерфейса
```

## Где что лежит

| Что | Где |
| --- | --- |
| Конфиг | `~/.config/code418/config.json` |
| Мастер-ключ секретов, админ-токен | `~/.config/code418/master.key`, `admin.token` (0600) |
| База, сессии JSONL, worktree, скиллы | `~/.local/share/code418/` |
| Переопределения промтов | `~/.config/code418/prompts/<role>.md` |

`CODE418_HOME` переносит всё это в одну папку (для тестов и нескольких экземпляров). Базу держите в Linux-разделе: блокировки SQLite на `/mnt/c` в WSL ненадёжны.
