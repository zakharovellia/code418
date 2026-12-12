import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  api,
  clearToken,
  initToken,
  isMock,
  openStream,
  setToken,
  setUnauthorizedHandler,
  uploadAttachment,
  type Question,
  type State,
} from './api';
import { pushLog } from './logs';
import { PER_PAGE, ROLE_SHORT, mainTabLabel, sortAgents } from './ui';
import TopBar from './components/TopBar';
import LeftRail from './components/LeftRail';
import MainGrid from './components/MainGrid';
import AgentsTab from './components/AgentsTab';
import ReviewTab from './components/ReviewTab';
import SkillsTab from './components/SkillsTab';
import PromptsTab from './components/PromptsTab';
import ProvidersTab from './components/ProvidersTab';
import PluginsTab from './components/PluginsTab';
import LimitsTab from './components/LimitsTab';
import CommandLine, { type CmdMode, type PendingAttachment } from './components/CommandLine';
import TokenScreen from './components/TokenScreen';

export type Tab = string; // 'main:0', 'main:1', …, 'agents', 'review', 'skills', 'plugins', 'prompts', 'providers', 'limits'
export type Toast = { text: string; error?: boolean } | null;
export default function App() {
  const [token, setTok] = useState<string | null>(() => initToken());
  const [authFailed, setAuthFailed] = useState(false);
  const [state, setState] = useState<State | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [connected, setConnected] = useState(false);
  const [tab, setTab] = useState<Tab>(() => {
    const t = new URLSearchParams(window.location.search).get('tab');
    return t && /^(main:\d+|agents|review|skills|plugins|prompts|providers|limits)$/.test(t) ? t : 'main:0';
  });
  const [focused, setFocused] = useState<string | null>(null);
  const [zoom, setZoom] = useState(false);
  const [repoFilter, setRepoFilter] = useState<string | null>(null);
  const [selection, setSelection] = useState<Record<string, number>>({});
  const [toast, setToastState] = useState<Toast>(null);
  const [cmdMode, setCmdMode] = useState<CmdMode>({ kind: 'steer' });
  const [newTaskOpen, setNewTaskOpen] = useState(false);
  const [pending, setPending] = useState<PendingAttachment[]>([]);
  const cmdRef = useRef<HTMLInputElement>(null);
  const toastTimer = useRef<number | undefined>(undefined);
  const attSeq = useRef(0); // client-side ids stay negative, so they never collide with server ids

  const onAttach = useCallback((files: File[]) => {
    for (const f of files) {
      const cid = --attSeq.current;
      setPending(ps => [...ps, { id: cid, name: f.name, size: f.size, status: 'uploading' }]);
      uploadAttachment(f)
        .then(a => setPending(ps => ps.map(x => (x.id === cid ? { ...x, id: a.id, name: a.name, size: a.size, status: 'ready' } : x))))
        .catch(e => setPending(ps => ps.map(x => (x.id === cid ? { ...x, status: 'error', error: (e as Error).message } : x))));
    }
  }, []);

  const removeAttachment = useCallback((id: number) => {
    setPending(ps => ps.filter(x => x.id !== id));
  }, []);

  const showToast = useCallback((text: string, error = false) => {
    setToastState({ text, error });
    window.clearTimeout(toastTimer.current);
    toastTimer.current = window.setTimeout(() => setToastState(null), 6000);
  }, []);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      clearToken();
      setTok(null);
      setAuthFailed(true);
    });
  }, []);

  const refresh = useCallback(async () => {
    try {
      const s = await api.state();
      setState(s);
      setLoadError(null);
    } catch (e) {
      setLoadError((e as Error).message);
    }
  }, []);

  const debounce = useRef<number | undefined>(undefined);
  const refreshSoon = useCallback(() => {
    window.clearTimeout(debounce.current);
    debounce.current = window.setTimeout(() => void refresh(), 300);
  }, [refresh]);

  useEffect(() => {
    if (!token) return;
    void refresh();
    const iv = window.setInterval(() => void refresh(), 5000);
    const close = openStream({ onLog: pushLog, onState: refreshSoon, onStatus: setConnected });
    return () => {
      window.clearInterval(iv);
      close();
    };
  }, [token, refresh, refreshSoon]);

  const agents = useMemo(() => sortAgents(state?.agents ?? []), [state]);
  const pages = Math.max(1, Math.ceil(agents.length / PER_PAGE));
  const page = tab.startsWith('main:') ? Math.min(Number(tab.slice(5)), pages - 1) : -1;
  const pageAgents = page >= 0 ? agents.slice(page * PER_PAGE, page * PER_PAGE + PER_PAGE) : [];
  const questions = state?.questions ?? [];

  // keep focus on an existing agent; on a MAIN page, on an agent of that page
  // (agents re-sort when questions open/close, so a focused agent may move to another page)
  useEffect(() => {
    const pool = pageAgents.length ? pageAgents : agents;
    if (!pool.length) {
      if (focused) setFocused(null);
      return;
    }
    if (!focused || !pool.some(a => a.session_id === focused)) setFocused(pool[0].session_id);
  }, [agents, focused, pageAgents]);

  const focusedAgent = agents.find(a => a.session_id === focused) ?? null;
  const focusedIndex = focusedAgent ? agents.indexOf(focusedAgent) + 1 : 0;
  const focusedQuestion = focusedAgent ? questions.find(q => q.session_id === focusedAgent.session_id) ?? null : null;

  const goToAgent = useCallback(
    (sessionId: string) => {
      const i = agents.findIndex(a => a.session_id === sessionId);
      if (i < 0) {
        setTab('review'); // the session is gone; the question still lives in REVIEW
        return;
      }
      setTab(`main:${Math.floor(i / PER_PAGE)}`);
      setFocused(sessionId);
    },
    [agents],
  );

  const answer = useCallback(
    async (q: Question, text: string) => {
      try {
        await api.answer(q.key, text);
        showToast(q.kind === 'secret' ? `${q.key}: секрет зашифрован и передан агенту` : `${q.key}: ответ отправлен — ${text}`);
        setSelection(s => {
          const n = { ...s };
          delete n[q.key];
          return n;
        });
        refreshSoon();
        return true;
      } catch (e) {
        showToast(`${q.key}: ${(e as Error).message}`, true);
        return false;
      }
    },
    [showToast, refreshSoon],
  );

  const restartCoordinator = useCallback(async () => {
    try {
      const r = await api.restartCoordinator();
      showToast(`координатор перезапущен · сессия ${r.session_id}`);
      refreshSoon();
    } catch (e) {
      showToast(`restart: ${(e as Error).message}`, true);
    }
  }, [showToast, refreshSoon]);

  /** Finds an open question by its key, or the first open question of a task key. */
  const findQuestion = (key: string) =>
    questions.find(q => q.key.toLowerCase() === key.toLowerCase()) ??
    questions.find(q => q.task_key.toLowerCase() === key.toLowerCase());

  const tabByName = (name: string): Tab | null => {
    const n = name.toLowerCase().replace(/[·\-_ ]/g, '');
    if (n === 'main') return 'main:0';
    const m = n.match(/^main(\d+)$/);
    if (m) return `main:${Math.max(0, Number(m[1]) - 1)}`;
    if (['agents', 'review', 'skills', 'plugins', 'prompts', 'providers', 'limits'].includes(n)) return n;
    return null;
  };

  const runCommand = async (raw: string) => {
    const text = raw.trim();
    if (!text) return;
    if (cmdMode.kind === 'secret') {
      const q = questions.find(x => x.key === cmdMode.qkey);
      setCmdMode({ kind: 'steer' });
      if (!q) return showToast(`${cmdMode.qkey}: вопрос уже закрыт`, true);
      await answer(q, raw); // raw value, untrimmed
      return;
    }
    if (!text.startsWith(':')) {
      if (!focusedAgent) return showToast('нет панели для steer — выберите агента', true);
      try {
        await api.steer(focusedAgent.session_id, text);
        showToast(`steer → pane ${focusedIndex} (${focusedAgent.session_id})${pending.length ? ' · вложения прикрепляются только к :task' : ''}`);
      } catch (e) {
        showToast(`steer: ${(e as Error).message}`, true);
      }
      return;
    }
    const [cmd, ...args] = text.slice(1).split(/\s+/);
    const runColon = async () => {
      try {
        switch (cmd) {
          case 'task': {
            const [repo, ...title] = args;
            if (!repo || !title.length) return showToast('usage: :task <repo> <title…>', true);
            const uploading = pending.filter(a => a.status === 'uploading');
            if (uploading.length) return showToast(`дождитесь загрузки вложений: ${uploading.map(a => a.name).join(', ')}`, true);
            const ready = pending.filter(a => a.status === 'ready');
            const t = await api.createTask(ready.length ? { repo, title: title.join(' '), attachment_ids: ready.map(a => a.id) } : { repo, title: title.join(' ') });
            if (ready.length) {
              setPending(ps => ps.filter(a => a.status !== 'ready'));
              showToast(`${t.key} поставлена в очередь · прикреплено файлов: ${ready.length}`);
            } else {
              showToast(`${t.key} поставлена в очередь · ${t.repo}`);
            }
            refreshSoon();
            return;
          }
          case 'approve': {
            const [key, ...rest] = args;
            if (!key) return showToast('usage: :approve <Q-key|T-key> <n|text>', true);
            const q = findQuestion(key);
            if (!q) return showToast(`${key}: нет открытого вопроса`, true);
            if (q.kind === 'secret') return showToast(`${q.key} — секрет, используйте :secret ${q.key}`, true);
            let ans = rest.join(' ');
            const n = Number(ans);
            // For a budget question a number is the new limit, not an option index.
            const picksOption = q.kind === 'decision' || q.kind === 'failed';
            if (picksOption && ans && Number.isInteger(n) && n >= 1 && n <= q.options.length) ans = q.options[n - 1];
            if (!ans) ans = q.recommendation ?? '';
            if (!ans) return showToast(`usage: :approve ${q.key} <n|text>`, true);
            await answer(q, ans);
            return;
          }
          case 'cancel':
          case 'retry': {
            const key = args[0];
            if (!key) return showToast(`usage: :${cmd} <T-key>`, true);
            await (cmd === 'cancel' ? api.cancelTask(key) : api.retryTask(key));
            showToast(`${key}: ${cmd === 'cancel' ? 'отменена' : 'возвращена в очередь'}`);
            refreshSoon();
            return;
          }
          case 'budget': {
            const [key, usd] = args;
            const v = Number((usd ?? '').replace(/^\$/, ''));
            if (!key || !Number.isFinite(v) || v <= 0) return showToast('usage: :budget <T-key> <USD>', true);
            const t = await api.putTaskBudget(key, v);
            showToast(`${t.key}: бюджет $${t.budget_usd}`);
            refreshSoon();
            return;
          }
          case 'secret': {
            const key = args[0] ?? focusedQuestion?.key;
            const q = key ? findQuestion(key) : undefined;
            if (!q || q.kind !== 'secret') return showToast(`${key ?? '?'}: нет открытого запроса секрета`, true);
            setCmdMode({ kind: 'secret', qkey: q.key, name: q.secret_name ?? q.key });
            goToAgent(q.session_id);
            return;
          }
          case 'restart': {
            if (args.length) return showToast('usage: :restart', true);
            await restartCoordinator();
            return;
          }
          case 'zoom':
            if (page < 0) setTab('main:0');
            setZoom(z => !z);
            return;
          case 'tab': {
            const t = tabByName(args.join(''));
            if (!t) return showToast('usage: :tab main|main2|agents|review|skills|plugins|prompts|providers|limits', true);
            setTab(t);
            return;
          }
          case 'help':
            showToast(':task <repo> <title> · :approve <Q> <n|text> · :cancel <T> · :retry <T> · :budget <T> <USD> · :secret <Q> · :restart · :zoom · :tab <name>');
            return;
          default:
            showToast(`неизвестная команда :${cmd} — :help`, true);
        }
      } catch (e) {
        showToast(`:${cmd}: ${(e as Error).message}`, true);
      }
    };
    await runColon();
    if (cmd !== 'task' && cmd !== 'help' && pending.length) showToast('вложения прикрепляются только к :task', true);
  };

  // global keys: Z zoom, Esc, 1..9 option select / pane focus, Enter send, ':' command line.
  // The handler lives in a ref so state changes never re-subscribe the listener.
  const keyHandler = useRef<(e: KeyboardEvent) => void>(() => {});
  keyHandler.current = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement;
      const typing = el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT' || el.isContentEditable;
      if (e.key === 'Escape') {
        if (typing) (el as HTMLInputElement).blur();
        if (cmdMode.kind === 'secret') setCmdMode({ kind: 'steer' });
        setZoom(false);
        return;
      }
      if (typing || e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.key === ':') {
        // no preventDefault: focus moves first, so the ':' is typed into the command line
        cmdRef.current?.focus();
        return;
      }
      if (page < 0) return;
      if (e.key === 'z' || e.key === 'Z' || e.key === 'я' || e.key === 'Я') {
        if (focusedAgent) setZoom(z => !z);
        return;
      }
      if (/^[1-9]$/.test(e.key)) {
        const n = Number(e.key);
        const q = focusedQuestion;
        if (q && q.options.length && q.kind !== 'secret') {
          if (n <= q.options.length) setSelection(s => ({ ...s, [q.key]: n - 1 }));
          return;
        }
        const a = pageAgents[n - 1];
        if (a) setFocused(a.session_id);
        return;
      }
      if (e.key === 'Enter' && focusedQuestion && selection[focusedQuestion.key] !== undefined) {
        const q = focusedQuestion;
        void answer(q, q.options[selection[q.key]]);
      }
  };
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => keyHandler.current(e);
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  if (!token) {
    return (
      <TokenScreen
        failed={authFailed}
        onToken={t => {
          setToken(t);
          setAuthFailed(false);
          setTok(t);
        }}
      />
    );
  }

  const zoomOn = zoom && page >= 0 && !!focusedAgent;
  const prefix = (() => {
    if (!focusedAgent) return cmdMode.kind === 'secret' ? 'secret >' : '>';
    const label = focusedAgent.waiting_human ? 'GATE' : ROLE_SHORT[focusedAgent.role];
    const verb = cmdMode.kind === 'secret' ? ' secret' : ' steer';
    return `pane[${focusedIndex}:${label}]${verb} >`;
  })();

  const firstQuestion = questions[0];
  const settingsTabs = ['limits', 'skills', 'plugins', 'prompts', 'providers'];

  return (
    <div className="app">
      <TopBar state={state} repoFilter={repoFilter} connected={connected} />
      <div className="body">
        <LeftRail
          state={state}
          repoFilter={repoFilter}
          setRepoFilter={setRepoFilter}
          newTaskOpen={newTaskOpen}
          setNewTaskOpen={setNewTaskOpen}
          showToast={showToast}
          onCreated={refreshSoon}
          onTaskClick={key => {
            const a = agents.find(x => x.task_key === key);
            if (a) goToAgent(a.session_id);
          }}
        />
        <div className="center">
          <div className="tabs">
            {Array.from({ length: pages }, (_, i) => (
              <button key={i} className={`tab ${page === i ? 'on' : ''}`} onClick={() => setTab(`main:${i}`)}>
                {mainTabLabel(i)} <span className="cnt">{agents.slice(i * PER_PAGE, i * PER_PAGE + PER_PAGE).length}</span>
              </button>
            ))}
            <button className={`tab ${tab === 'agents' ? 'on' : ''}`} onClick={() => setTab('agents')}>
              AGENTS <span className="cnt">{agents.length}</span>
            </button>
            <button className={`tab ${tab === 'review' ? 'on' : ''}`} onClick={() => setTab('review')}>
              REVIEW <span className={`cnt ${questions.length ? 'amber' : ''}`}>{questions.length}</span>
            </button>
            <button className="tab plus" title="Новая задача" onClick={() => setNewTaskOpen(true)}>
              +
            </button>
            <div className="tabs-right">
              {page >= 0 && pages > 1 && <span className="hint">не влезли в 2×2 → {mainTabLabel(pages - 1)}</span>}
              {page >= 0 && !agents.length && <span className="hint">все панели свободны</span>}
              {page >= 0 && (
                <button className={`chip ${zoomOn ? 'inv' : ''}`} onClick={() => focusedAgent && setZoom(z => !z)}>
                  [Z] Zoom
                </button>
              )}
              {firstQuestion && (
                <button className="chip amber" onClick={() => goToAgent(firstQuestion.session_id)}>
                  [:approve] {firstQuestion.kind === 'secret' ? 'Секрет' : 'Разрешить'} {firstQuestion.task_key}
                </button>
              )}
              <span className="sep" />
              {settingsTabs.map(t => (
                <button key={t} className={`tab settings ${tab === t ? 'on' : ''}`} onClick={() => setTab(t)}>
                  {t.toUpperCase()}
                </button>
              ))}
            </div>
          </div>
          <div className="content">
            {!state && (
              <div className="placeholder">{loadError ? `не удалось получить /api/state: ${loadError}` : 'загрузка…'}</div>
            )}
            {state && page >= 0 && (
              <MainGrid
                agents={pageAgents}
                offset={page * PER_PAGE}
                state={state}
                focused={focused}
                zoom={zoomOn}
                onFocus={setFocused}
                onZoom={id => {
                  setFocused(id);
                  setZoom(z => !z);
                }}
                selection={selection}
                setSelected={(qkey, i) => setSelection(s => ({ ...s, [qkey]: i }))}
                onAnswer={answer}
                onSecretMode={q => setCmdMode({ kind: 'secret', qkey: q.key, name: q.secret_name ?? q.key })}
                onRestartCoordinator={restartCoordinator}
              />
            )}
            {state && tab === 'agents' && <AgentsTab agents={agents} state={state} onOpen={goToAgent} />}
            {state && tab === 'review' && (
              <ReviewTab state={state} onOpen={goToAgent} showToast={showToast} onChanged={refreshSoon} />
            )}
            {tab === 'skills' && <SkillsTab showToast={showToast} />}
            {tab === 'prompts' && <PromptsTab showToast={showToast} />}
            {tab === 'providers' && <ProvidersTab showToast={showToast} />}
            {tab === 'plugins' && <PluginsTab showToast={showToast} />}
            {tab === 'limits' && <LimitsTab showToast={showToast} onChanged={refreshSoon} />}
          </div>
        </div>
      </div>
      <CommandLine
        inputRef={cmdRef}
        prefix={prefix}
        mode={cmdMode}
        toast={toast}
        emptyQueue={!!state && state.tasks.length === 0}
        focusedIndex={focusedIndex}
        hasQuestion={firstQuestion?.task_key ?? null}
        panes={pageAgents.map((a, i) => ({
          id: a.session_id,
          label: `[${(page < 0 ? 0 : page * PER_PAGE) + i + 1}] ${a.waiting_human ? 'GATE' : ROLE_SHORT[a.role]}`,
        }))}
        pending={pending}
        onAttach={onAttach}
        onRemoveAttachment={removeAttachment}
        focused={focused}
        onPane={setFocused}
        onSubmit={runCommand}
        onCancelSecret={() => setCmdMode({ kind: 'steer' })}
        mock={isMock}
        connected={connected}
      />
    </div>
  );
}
