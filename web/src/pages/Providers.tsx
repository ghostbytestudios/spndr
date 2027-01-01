import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useRef, useState, type FormEvent } from 'react';
import { api } from '../api';
import { providerName, providerState, type KeyStatus } from '../providers';

interface CustomStatus {
  baseUrl: string;
  inputPerMillion: number;
  outputPerMillion: number;
}

export function ProvidersPage() {
  const queryClient = useQueryClient();
  const keys = useQuery({
    queryKey: ['keys'],
    queryFn: () => api<{ keys: KeyStatus[] }>('/api/v1/keys'),
  });
  const customQuery = useQuery({
    queryKey: ['custom-provider'],
    queryFn: () => api<{ custom: CustomStatus | null }>('/api/v1/providers/custom'),
  });
  const values = customQuery.data?.custom;
  const dialog = useRef<HTMLDialogElement>(null);
  const keyField = useRef<HTMLInputElement>(null);
  const [target, setTarget] = useState('');
  const [provider, setProvider] = useState('openai');
  const [message, setMessage] = useState('');
  const [error, setError] = useState('');
  const rows = keys.data?.keys ?? [];
  const custom = rows.find((item) => item.provider === 'custom');
  const keyed = rows.filter((item) => item.provider !== 'ollama' && item.configured !== false);

  async function attempt(work: () => Promise<string>) {
    setMessage('');
    setError('');
    try {
      setMessage(await work());
      await queryClient.invalidateQueries({ queryKey: ['keys'] });
      await queryClient.invalidateQueries({ queryKey: ['custom-provider'] });
      await queryClient.invalidateQueries({ queryKey: ['sy', 'models'] });
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : 'The request did not complete.');
    }
  }

  function saveKey(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const key = String(new FormData(form).get('key') ?? '');
    void attempt(async () => {
      await api(`/api/v1/keys/${provider}`, { method: 'POST', body: JSON.stringify({ key }) });
      if (keyField.current) keyField.current.value = '';
      return `Stored the ${providerName(rows, provider)} key in the OS keychain. It is not shown again.`;
    });
  }

  function saveCustom(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    void attempt(async () => {
      await api('/api/v1/providers/custom', {
        method: 'PUT',
        body: JSON.stringify({
          baseUrl: String(data.get('baseUrl') ?? '').trim(),
          inputPerMillion: Number(data.get('input')),
          outputPerMillion: Number(data.get('output')),
        }),
      });
      return 'Saved the custom provider. Store its key above if it needs one.';
    });
  }

  function removeTarget() {
    if (!target) return;
    void attempt(async () => {
      if (target === 'custom-provider') {
        await api('/api/v1/providers/custom', { method: 'DELETE' });
        return 'Removed the custom provider.';
      }
      await api(`/api/v1/keys/${target}`, { method: 'DELETE' });
      return `Removed the ${providerName(rows, target)} key.`;
    }).then(() => dialog.current?.close());
  }

  function ask(id: string) {
    setTarget(id);
    dialog.current?.showModal();
  }

  const removingProvider = target === 'custom-provider';

  return (
    <section className="page-pad stack" aria-label="Providers">
      <p className="hint">
        A key is either stored or not. Spndr never sends the key back to this page.
      </p>
      <p role="status" className="hint">
        {message}
      </p>
      {error ? (
        <p className="error" role="alert">
          {error}
        </p>
      ) : null}
      <ul className="rows card">
        {rows.map((item) => {
          const state = providerState(item);
          return (
            <li key={item.provider} className="row">
              <div className="row-main">
                <span className="row-title">{item.label ?? item.provider}</span>
              </div>
              <div className="row-tags">
                <span className={`pill ${state.tone}`}>{state.text}</span>
              </div>
              <div className="row-actions">
                {item.set ? (
                  <button
                    type="button"
                    className="btn-danger btn-sm"
                    onClick={() => ask(item.provider)}
                  >
                    Delete {item.label ?? item.provider} key
                  </button>
                ) : item.provider === 'ollama' || item.configured === false ? null : (
                  <button
                    type="button"
                    className="btn-ghost btn-sm"
                    aria-label={`Store a key for ${item.label ?? item.provider}`}
                    onClick={() => {
                      setProvider(item.provider);
                      keyField.current?.focus();
                    }}
                  >
                    Store a key
                  </button>
                )}
              </div>
            </li>
          );
        })}
      </ul>
      <form
        method="post"
        action="/api/v1/keys"
        className="card form-card"
        aria-labelledby="rotate-title"
        onSubmit={saveKey}
      >
        <h2 id="rotate-title">Store or replace a key</h2>
        <div className="form-body">
          <div className="field">
            <label htmlFor="provider">Provider</label>
            <select
              id="provider"
              name="provider"
              required
              value={provider}
              onChange={(event) => setProvider(event.target.value)}
            >
              {keyed.map((item) => (
                <option key={item.provider} value={item.provider}>
                  {item.label ?? item.provider}
                </option>
              ))}
            </select>
          </div>
          <div className="field">
            <label htmlFor="key">Provider key</label>
            <input
              ref={keyField}
              id="key"
              name="key"
              type="password"
              required
              minLength={8}
              autoComplete="off"
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              aria-describedby="key-help"
            />
            <p id="key-help" className="hint">
              Pasted once. Cleared from this form after it is stored.
            </p>
          </div>
          <button type="submit" className="btn">
            Store key
          </button>
        </div>
      </form>
      <form className="card form-card" aria-labelledby="custom-title" onSubmit={saveCustom}>
        <h2 id="custom-title">
          Custom provider
          {custom ? <span>{custom.configured === false ? 'not set up' : 'set up'}</span> : null}
        </h2>
        <div className="form-body">
          <p className="hint">
            Use any server with an OpenAI-compatible API. You set its prices, because Spndr cannot
            know them. The caps use these prices.
          </p>
          <div className="field">
            <label htmlFor="custom-url">Base URL</label>
            <input
              id="custom-url"
              name="baseUrl"
              type="url"
              className="mono"
              required
              placeholder="https://llm.example.com/v1"
              defaultValue={values?.baseUrl}
              key={`url-${values?.baseUrl ?? ''}`}
              autoComplete="off"
            />
          </div>
          <div className="field-row">
            <div className="field">
              <label htmlFor="custom-input">Input USD per million tokens</label>
              <input
                id="custom-input"
                name="input"
                type="number"
                min={0}
                step="any"
                required
                defaultValue={values?.inputPerMillion}
                key={`in-${values?.inputPerMillion ?? ''}`}
              />
            </div>
            <div className="field">
              <label htmlFor="custom-output">Output USD per million tokens</label>
              <input
                id="custom-output"
                name="output"
                type="number"
                min={0}
                step="any"
                required
                defaultValue={values?.outputPerMillion}
                key={`out-${values?.outputPerMillion ?? ''}`}
              />
            </div>
          </div>
          <div className="decisions">
            <button type="submit" className="btn">
              Save provider
            </button>
            {custom && custom.configured !== false ? (
              <button type="button" className="btn-danger" onClick={() => ask('custom-provider')}>
                Remove provider
              </button>
            ) : null}
          </div>
        </div>
      </form>
      <dialog ref={dialog} className="modal" aria-labelledby="delete-title">
        <div className="modal-body">
          <h2 id="delete-title">
            {removingProvider
              ? 'Remove the custom provider?'
              : `Delete the ${providerName(rows, target)} key?`}
          </h2>
          <p className="muted">
            {removingProvider
              ? 'Apps and workflows that use it fail until you set it up again.'
              : 'Apps using this provider will fail until you store a new key.'}
          </p>
          <form method="dialog" className="modal-actions">
            <button type="submit" value="cancel" className="btn-ghost" autoFocus>
              Keep {removingProvider ? 'provider' : 'key'}
            </button>
            <button type="button" className="btn-danger" onClick={removeTarget}>
              {removingProvider ? 'Remove provider' : 'Delete key'}
            </button>
          </form>
        </div>
      </dialog>
    </section>
  );
}
