import { useEffect, useRef, useState, type DragEvent, type RefObject } from 'react';
import type { Toast } from '../App';

export type CmdMode = { kind: 'steer' } | { kind: 'secret'; qkey: string; name: string };

/** A file picked for the next :task; id is client-side while uploading, the server id once ready. */
export interface PendingAttachment {
  id: number;
  name: string;
  size: number;
  status: 'uploading' | 'ready' | 'error';
  error?: string;
}

interface Props {
  inputRef: RefObject<HTMLInputElement | null>;
  prefix: string;
  mode: CmdMode;
  toast: Toast;
  emptyQueue: boolean;
  focusedIndex: number;
  hasQuestion: string | null;
  panes: { id: string; label: string }[];
  focused: string | null;
  pending: PendingAttachment[];
  onAttach: (files: File[]) => void;
  onRemoveAttachment: (id: number) => void;
  onPane: (id: string) => void;
  onSubmit: (text: string) => void | Promise<void>;
  onCancelSecret: () => void;
  mock: boolean;
  connected: boolean;
}

function fmtSize(n: number): string {
  if (n < 1024) return `${n} Б`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} КБ`;
  return `${(n / 1024 / 1024).toFixed(1)} МБ`;
}

export default function CommandLine(p: Props) {
  const [value, setValue] = useState('');
  const [drag, setDrag] = useState(false);
  const history = useRef<string[]>([]);
  const hpos = useRef(-1);
  const fileRef = useRef<HTMLInputElement>(null);
  const secret = p.mode.kind === 'secret';

  // entering secret mode: clear and focus; leaving: clear whatever was typed
  useEffect(() => {
    setValue('');
    if (secret) p.inputRef.current?.focus();
  }, [secret]);

  const placeholder = secret
    ? `${p.mode.kind === 'secret' ? p.mode.name : ''} · значение не отображается и не пишется в логи · Enter — зашифровать и передать · Esc — отмена`
    : p.emptyQueue
      ? ':task <repo> <текст> — поставить задачу · 📎 — прикрепить файлы к :task · или POST /tasks из внешней системы'
      : `RPC-сообщение для панели ${p.focusedIndex || '—'} или команда: ${p.hasQuestion ? `:approve ${p.hasQuestion} · ` : ''}:cancel · :secret · :zoom · :help`;

  const drop = (e: DragEvent) => {
    e.preventDefault();
    setDrag(false);
    if (e.dataTransfer.files?.length) p.onAttach(Array.from(e.dataTransfer.files));
  };

  return (
    <div
      className={`cmdline ${drag ? 'drag' : ''}`}
      onDragOver={e => {
        e.preventDefault();
        setDrag(true);
      }}
      onDragLeave={e => {
        if (!e.currentTarget.contains(e.relatedTarget as Node)) setDrag(false);
      }}
      onDrop={drop}
    >
      <input
        ref={fileRef}
        type="file"
        multiple
        hidden
        onChange={e => {
          if (e.target.files?.length) p.onAttach(Array.from(e.target.files));
          e.target.value = '';
        }}
      />
      <button className="chip clip" title="Прикрепить файлы к :task (или перетащите сюда)" onClick={() => fileRef.current?.click()}>
        📎
      </button>
      <span className={`prompt ${secret ? 'amber' : ''}`}>{p.prefix}</span>
      <input
        ref={p.inputRef}
        className="cmdinput"
        type={secret ? 'password' : 'text'}
        autoComplete={secret ? 'new-password' : 'off'}
        spellCheck={false}
        value={value}
        placeholder={placeholder}
        onChange={e => setValue(e.target.value)}
        onKeyDown={e => {
          if (e.key === 'Enter') {
            const v = value;
            if (!v.trim()) return;
            if (!secret) {
              history.current = [v, ...history.current.filter(x => x !== v)].slice(0, 50);
            }
            hpos.current = -1;
            setValue('');
            void p.onSubmit(v);
          } else if (e.key === 'Escape') {
            setValue('');
            if (secret) p.onCancelSecret();
          } else if (!secret && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
            e.preventDefault();
            const h = history.current;
            if (!h.length) return;
            hpos.current = Math.max(-1, Math.min(h.length - 1, hpos.current + (e.key === 'ArrowUp' ? 1 : -1)));
            setValue(hpos.current < 0 ? '' : h[hpos.current]);
          }
        }}
      />
      {p.pending.length > 0 && (
        <div className="attachchips">
          {p.pending.map(a => (
            <span
              key={a.id}
              className={`attchip ${a.status === 'error' ? 'err' : ''}`}
              title={a.status === 'error' ? a.error : `${a.name} · ${fmtSize(a.size)} · прикрепится к следующей :task`}
            >
              <span className="nm">
                {a.status === 'uploading' ? '… ' : a.status === 'error' ? '⚠ ' : '📎 '}
                {a.name}
              </span>
              <span className="dimtext">{fmtSize(a.size)}</span>
              <button className="x" title="Убрать" onClick={() => p.onRemoveAttachment(a.id)}>
                ×
              </button>
            </span>
          ))}
        </div>
      )}
      {p.toast ? (
        <span className={`toast ${p.toast.error ? 'red' : 'green'}`} title={p.toast.text}>
          {p.toast.text}
        </span>
      ) : (
        <span className="toast dimtext">
          {p.mock && <span className="amber">MOCK</span>}
          {!p.connected && !p.mock && <span className="red">SSE offline · переподключение…</span>}
        </span>
      )}
      <div className="panebtns">
        {p.panes.map(x => (
          <button key={x.id} className={`chip ${p.focused === x.id ? 'inv' : ''}`} onClick={() => p.onPane(x.id)}>
            {x.label}
          </button>
        ))}
      </div>
    </div>
  );
}
