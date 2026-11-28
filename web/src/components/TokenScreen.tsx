import { useState } from 'react';

export default function TokenScreen({ failed, onToken }: { failed: boolean; onToken: (t: string) => void }) {
  const [v, setV] = useState('');
  return (
    <div className="tokenscreen">
      <form
        className="card"
        onSubmit={e => {
          e.preventDefault();
          if (v.trim()) onToken(v.trim());
        }}
      >
        <div className="logo big">
          CODE<span className="amber">//418</span>
        </div>
        <p className="dimtext">
          {failed ? 'Токен не принят (401). ' : 'Нет токена. '}
          Откройте ссылку <code>http://127.0.0.1:4180/#token=…</code>, которую печатает <code>code418 serve</code>, или вставьте
          админский токен сюда.
        </p>
        <input type="password" autoFocus placeholder="токен" value={v} onChange={e => setV(e.target.value)} />
        <button className="btn primary" disabled={!v.trim()}>
          Войти
        </button>
        <p className="dimtext small">
          Для проверки без бэкенда: <a href="?mock">?mock</a>
        </p>
      </form>
    </div>
  );
}
