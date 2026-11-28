import { useEffect, useRef, useState, type RefObject } from 'react';
import type { Toast } from '../App';

export type CmdMode = { kind: 'steer' } | { kind: 'secret'; qkey: string; name: string };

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
  onPane: (id: string) => void;
  onSubmit: (text: string) => void | Promise<void>;
  onCancelSecret: () => void;
  mock: boolean;
  connected: boolean;
}

export default function CommandLine(p: Props) {
  const [value, setValue] = useState('');
  const history = useRef<string[]>([]);
  const hpos = useRef(-1);
  const secret = p.mode.kind === 'secret';

  // entering secret mode: clear and focus; leaving: clear whatever was typed
  useEffect(() => {
    setValue('');
    if (secret) p.inputRef.current?.focus();
  }, [secret]);

  const placeholder = secret
    ? `${p.mode.kind === 'secret' ? p.mode.name : ''} · значение не отображается и не пишется в логи · Enter — зашифровать и передать · Esc — отмена`
    : p.emptyQueue
      ? ':task <repo> <текст> — поставить задачу · или POST /tasks из внешней системы'
      : `RPC-сообщение для панели ${p.focusedIndex || '—'} или команда: ${p.hasQuestion ? `:approve ${p.hasQuestion} · ` : ''}:abort · :secret · :zoom · :help`;

  return (
    <div className="cmdline">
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
