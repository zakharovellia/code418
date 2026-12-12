# code418

An agent coordinator for a queue of coding tasks. It gives each task to a subagent in its own git worktree, reads the diff itself, and merges when the work is proven. You hear from it for a decision, a secret, a merge, or a failure. The name is a nod to HTTP 418, the teapot.

## Why it is built this way

**You are not the dispatcher.** Tasks go into a SQLite queue. The coordinator picks the model, writes the brief, watches the worker, reviews the result, and merges. Notifications are limited to four things: a question, a secret request, a merged change, and a failure.

**Every change gets a second model family.** The coordinator reviews each diff, and workers never run on the coordinator's model family. Cross-family review is the mechanism, not a setting.

**Evidence, not promises.** A worker cannot finish without a commit, and its report carries the commands it ran and their output. The coordinator reads the report and the diff before approving.

**Secrets stay out of the model context.** Values are encrypted with AES-256-GCM and reach commands as environment variables through `{{secret:name}}` handles. The model sees the handle, and output is redacted before it reaches the log.

**State survives anything.** One core process is the only database writer, so a killed worker or a restarted server loses no task state. Agents run in their own process groups, and a lease reaper kills hung ones and requeues the task.

## Features

- **Queue and lifecycle.** SQLite queue with priorities, per-task budgets, attempts, and the states queued, running, review, gate, merged, failed.
- **Git worktrees.** One branch and worktree per task. Retries continue on the same branch. A merge rebases and fast-forwards, and the push happens before the local ref moves.
- **Repositories from the UI.** Point at a GitHub or GitLab URL with a PAT and code418 clones the repository. Give a missing path and it runs `git init`. The PAT is stored encrypted and used for clone and push; workers resolve git-token requests for the same repository from that PAT, so they never ask for it.
- **Model ladder.** Models per role, weakest first. A second failed attempt moves the task to a stronger model; when the attempt limit runs out (default 5), the task goes to you.
- **Limits.** Steps per worker attempt and attempts per task are editable in the LIMITS tab and stored in config.json (defaults: 250 and 5).
- **Gates.** `ask_human` for decisions, `request_secret` for credentials, and budget limits per task and per day.
- **Budgets.** Every task has a spend cap; `:budget <T-key> <USD>`, the REVIEW tab, `POST /api/tasks/:key/budget`, and `code418 task budget` change it after creation. The daily cap and the default task budget live in the LIMITS tab.
- **Providers.** Anthropic and any OpenAI-compatible endpoint: OpenAI, OpenRouter, DeepSeek, Gemini, Mistral, xAI, Groq, and local vLLM, Ollama, or LM Studio.
- **MCP plugins.** Any MCP server becomes tools for the roles you choose, named `<plugin>__<tool>`. Secrets in env and headers are substituted at start and masked in output.
- **Attachments.** Attach files (specs, logs, screenshots, CSVs) to a task from the web UI — the 📎 button or drag&drop onto the command line — via `POST /api/attachments`, or with `code418 task add --attach <file>`. Files are stored outside the repositories and reach the worker as read-only paths in its sandbox.
- **Skills.** Install SKILL.md bundles from git or a directory. The system prompt carries a one-line catalog, and the model loads the full skill when the task matches.
- **Prompts.** Editable per role from the CLI or the UI, with `{{skills}}`, `{{task}}`, `{{state}}`, and `{{events}}` placeholders.
- **Web UI.** A 2x2 wall of live agent panes, gates on the first tab, a review tab, and a command line with `:task`, `:approve`, `:cancel`, `:retry`, `:secret`, and `:zoom`.
- **Coordinator restart.** `:restart` in the command line or the ↻ button on the coordinator pane closes the current coordinator session and opens a clean one. Running workers and the queue are untouched.
- **Automation.** A bearer-token HTTP API for external systems. A repeated `external_id` returns the existing task instead of a duplicate.

## Quick start

Docker, with no configuration file required:

```sh
docker compose up -d --build
docker compose logs code418 | grep token=   # open the printed URL with the admin token
```

Or run the binary. Go 1.24+ and Node 22+ are required to build it.

```sh
go build -o bin/code418 ./cmd/code418
cd web && npm ci && npm run build && cd ..
bin/code418 serve
```

Then add a provider, models, and a repository:

```sh
bin/code418 provider add openrouter --key
bin/code418 models set coordinator openrouter/anthropic/claude-sonnet-4
bin/code418 models set worker openrouter/deepseek/deepseek-chat,openrouter/google/gemini-2.5-pro
bin/code418 repo add myrepo ~/code/myrepo --base main
```

`serve` prints a URL with the admin token, and the same settings live in the web UI. In Docker, `REPOS_DIR` (default `./repos`) is mounted at `/repos`, so repository paths look like `/repos/myrepo`. Config, database, sessions, and worktrees stay in the `code418-data` volume. `CODE418_HOME` moves config and data into one directory.

## Docs

- [docs/macro-spec.md](docs/macro-spec.md) covers roles, the task lifecycle, and the design.
- [docs/api.md](docs/api.md) is the HTTP API.
- [docs/design](docs/design) holds the UI mockups.

## Tests

```sh
go test ./...
scripts/e2e.sh   # mock provider, no network: merge, gates, secrets, retries, reaper, MCP plugin
cd web && npm run build
```
