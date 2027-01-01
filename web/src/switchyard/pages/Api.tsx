import { useState } from 'react';
import { CopyButton } from '../../copy';
import { ConfirmDialog, Empty, ErrorText, Modal, QueryState } from '../bits';
import { formatMoment } from '../format';
import { send, useAction, useApiKeys, useWebhooks, useWorkflows } from '../queries';
import type { ApiKey, Webhook, WebhookScheme } from '../types';

const schemes: readonly { id: WebhookScheme; name: string; hint: string }[] = [
  {
    id: 'hmac-sha256',
    name: 'HMAC SHA-256 (GitHub and others)',
    hint: 'The sender puts the HMAC SHA-256 of the body in a signature header, as GitHub does.',
  },
  {
    id: 'stripe',
    name: 'Stripe',
    hint: 'The sender puts a time and a signature in the Stripe-Signature header. Spndr refuses a request that is older than 5 minutes.',
  },
  {
    id: 'standard',
    name: 'Standard Webhooks',
    hint: 'The sender uses the webhook-id, webhook-timestamp and webhook-signature headers. Spndr refuses a request that is older than 5 minutes.',
  },
];

export function exampleCall(origin: string): string {
  return [
    `curl ${origin}/switchyard/api/v1/workflows/WORKFLOW_ID/runs \\`,
    '  -H "Authorization: Bearer YOUR_KEY" \\',
    '  -H "Content-Type: application/json" \\',
    `  -d '{"input":"Hello","wait":20}'`,
  ].join('\n');
}

function pageOrigin(): string {
  return typeof window === 'undefined' ? 'http://127.0.0.1:8787' : window.location.origin;
}

export function ApiPage() {
  return (
    <div className="page-pad">
      <Keys />
      <Webhooks />
    </div>
  );
}

function Keys() {
  const keys = useApiKeys();
  const action = useAction();
  const [adding, setAdding] = useState(false);
  const [made, setMade] = useState('');
  const [removing, setRemoving] = useState<ApiKey | null>(null);
  const rows = keys.data?.keys ?? [];

  function close() {
    setAdding(false);
    setRemoving(null);
    action.clear();
  }

  return (
    <section className="section" aria-labelledby="keys-title">
      <div className="page-head">
        <div>
          <h2 id="keys-title" className="section-title">
            API keys
          </h2>
          <p className="hint">
            Other software on this computer uses a key to start a workflow and to read its result.
          </p>
        </div>
        <button type="button" className="btn" onClick={() => setAdding(true)}>
          Make a key
        </button>
      </div>
      {made ? (
        <div className="card once" role="status">
          <h3>Copy this key now. Spndr cannot show it again.</h3>
          <pre id="new-api-key" className="code">
            {made}
          </pre>
          <div className="decisions">
            <CopyButton targetId="new-api-key" label="Copy key" />
            <button type="button" className="btn-ghost" onClick={() => setMade('')}>
              Done
            </button>
          </div>
        </div>
      ) : null}
      <QueryState loading={keys.isLoading} error={keys.error} what="the keys" />
      {keys.data && rows.length === 0 ? <Empty title="No API keys yet." /> : null}
      {rows.length > 0 ? (
        <ul className="rows card">
          {rows.map((item) => (
            <li key={item.id} className="row">
              <div className="row-main">
                <span className="row-title">{item.name}</span>
                <p className="hint">
                  Made {formatMoment(item.createdAt)} ·{' '}
                  {item.lastUsedAt ? `last used ${formatMoment(item.lastUsedAt)}` : 'not used yet'}
                </p>
              </div>
              <div className="row-tags">
                <span className="mono hint">{item.hint}</span>
              </div>
              <div className="row-actions">
                <button
                  type="button"
                  className="btn-danger btn-sm"
                  aria-label={`Delete the key ${item.name}`}
                  onClick={() => setRemoving(item)}
                >
                  Delete
                </button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      <details className="card how">
        <summary>How to call a workflow</summary>
        <pre id="api-example" className="code">
          {exampleCall(pageOrigin())}
        </pre>
        <div className="decisions">
          <CopyButton targetId="api-example" label="Copy example" />
        </div>
        <p className="hint">
          The Switchyard SDKs work too. Set their base URL to {pageOrigin()}/switchyard. The API
          description is at /switchyard/api/v1/openapi.json.
        </p>
      </details>
      <Modal open={adding} title="Make an API key" onClose={close}>
        <form
          className="modal-form"
          onSubmit={(event) => {
            event.preventDefault();
            const name = String(new FormData(event.currentTarget).get('name') ?? '').trim();
            void action.run(async () => {
              const body = await send<{ key: string }>('POST', '/api-keys', { name });
              setMade(body.key);
              close();
            });
          }}
        >
          <div className="field">
            <label htmlFor="api-key-name">Name</label>
            <input
              id="api-key-name"
              name="name"
              placeholder="Billing service"
              maxLength={60}
              required
              autoFocus
            />
            <p className="hint">Spndr shows a new key one time and stores only its hash.</p>
          </div>
          <ErrorText message={action.error} />
          <div className="modal-actions">
            <button type="button" className="btn-ghost" onClick={close}>
              Cancel
            </button>
            <button type="submit" className="btn allow" disabled={action.busy}>
              {action.busy ? 'Saving…' : 'Make key'}
            </button>
          </div>
        </form>
      </Modal>
      <ConfirmDialog
        open={removing !== null}
        title="Delete API key"
        confirm="Delete key"
        busy={action.busy}
        error={action.error}
        onClose={close}
        onConfirm={() => {
          void action.run(() => send('DELETE', `/api-keys/${removing?.id}`).then(close));
        }}
      >
        Delete <strong>{removing?.name}</strong>? Software that uses this key cannot start a
        workflow after that.
      </ConfirmDialog>
    </section>
  );
}

function Webhooks() {
  const webhooks = useWebhooks();
  const workflows = useWorkflows();
  const action = useAction();
  const [adding, setAdding] = useState(false);
  const [scheme, setScheme] = useState<WebhookScheme>('hmac-sha256');
  const [made, setMade] = useState<{ address: string; secret: string } | null>(null);
  const [removing, setRemoving] = useState<Webhook | null>(null);
  const rows = webhooks.data?.webhooks ?? [];
  const options = workflows.data?.workflows ?? [];
  const info = schemes.find((item) => item.id === scheme) ?? schemes[0]!;

  function close() {
    setAdding(false);
    setRemoving(null);
    action.clear();
  }

  return (
    <section className="section" aria-labelledby="webhooks-title">
      <div className="page-head">
        <div>
          <h2 id="webhooks-title" className="section-title">
            Signed webhooks
          </h2>
          <p className="hint">
            A service such as GitHub or Stripe signs each request with a secret. Spndr checks the
            signature and then starts one workflow. The workflow reads {'{{ $input.body }}'} and{' '}
            {'{{ $input.headers }}'}.
          </p>
          <p className="hint">
            Spndr listens only on this computer. A service on the internet needs a tunnel to reach
            it.
          </p>
        </div>
        <button
          type="button"
          className="btn"
          disabled={options.length === 0}
          onClick={() => setAdding(true)}
        >
          Add webhook
        </button>
      </div>
      {made ? (
        <div className="card once" role="status">
          <h3>Give this address and this secret to the sender.</h3>
          <pre className="code">{made.address}</pre>
          {made.secret ? (
            <>
              <pre id="new-webhook-secret" className="code">
                {made.secret}
              </pre>
              <p className="hint">Copy the secret now. Spndr cannot show it again.</p>
            </>
          ) : null}
          <div className="decisions">
            {made.secret ? <CopyButton targetId="new-webhook-secret" label="Copy secret" /> : null}
            <button type="button" className="btn-ghost" onClick={() => setMade(null)}>
              Done
            </button>
          </div>
        </div>
      ) : null}
      <QueryState loading={webhooks.isLoading} error={webhooks.error} what="the webhooks" />
      {webhooks.data && rows.length === 0 ? (
        <Empty title="No signed webhooks yet.">
          {options.length === 0 ? <p className="hint">Make a workflow first.</p> : null}
        </Empty>
      ) : null}
      {rows.length > 0 ? (
        <ul className="rows card">
          {rows.map((item) => (
            <li key={item.workflowId} className="row">
              <div className="row-main">
                <span className="row-title">{item.workflowName}</span>
                <p className="hint mono">
                  {pageOrigin()}
                  {item.path}
                </p>
                <p className="hint">
                  {item.lastReceivedAt
                    ? `Last request ${formatMoment(item.lastReceivedAt)}`
                    : 'No request yet'}
                </p>
              </div>
              <div className="row-tags">
                <span className="pill na">
                  {schemes.find((entry) => entry.id === item.scheme)?.name ?? item.scheme}
                  {item.header ? ` · ${item.header}` : ''}
                </span>
                <span className="mono hint">{item.hint}</span>
              </div>
              <div className="row-actions">
                <button
                  type="button"
                  className="btn-danger btn-sm"
                  aria-label={`Delete the webhook of ${item.workflowName}`}
                  onClick={() => setRemoving(item)}
                >
                  Delete
                </button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      <Modal open={adding} title="Add a signed webhook" onClose={close}>
        <form
          className="modal-form"
          onSubmit={(event) => {
            event.preventDefault();
            const data = new FormData(event.currentTarget);
            const workflowId = String(data.get('workflow') ?? '');
            const secret = String(data.get('secret') ?? '').trim();
            const header = String(data.get('header') ?? '').trim();
            void action.run(async () => {
              const body = await send<{ item: Webhook; secret?: string }>(
                'PUT',
                `/webhooks/${workflowId}`,
                { scheme, ...(header ? { header } : {}), ...(secret ? { secret } : {}) },
              );
              setMade({ address: `${pageOrigin()}${body.item.path}`, secret: body.secret ?? '' });
              close();
            });
          }}
        >
          <div className="field">
            <label htmlFor="webhook-workflow">Workflow</label>
            <select id="webhook-workflow" name="workflow" required>
              {options.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
            <p className="hint">Each workflow has one signed webhook. A new one replaces it.</p>
          </div>
          <div className="field">
            <label htmlFor="webhook-scheme">Signature</label>
            <select
              id="webhook-scheme"
              value={scheme}
              onChange={(event) => setScheme(event.target.value as WebhookScheme)}
            >
              {schemes.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
            <p className="hint">{info.hint}</p>
          </div>
          {scheme === 'hmac-sha256' ? (
            <div className="field">
              <label htmlFor="webhook-header">Signature header</label>
              <input
                id="webhook-header"
                name="header"
                className="mono"
                autoComplete="off"
                placeholder="X-Hub-Signature-256"
              />
            </div>
          ) : null}
          <div className="field">
            <label htmlFor="webhook-secret">Signing secret</label>
            <input
              id="webhook-secret"
              name="secret"
              type="password"
              className="mono"
              autoComplete="off"
              placeholder="Empty: Spndr makes one"
            />
            <p className="hint">The secret stays in the OS keychain.</p>
          </div>
          <ErrorText message={action.error} />
          <div className="modal-actions">
            <button type="button" className="btn-ghost" onClick={close}>
              Cancel
            </button>
            <button type="submit" className="btn allow" disabled={action.busy}>
              {action.busy ? 'Saving…' : 'Add webhook'}
            </button>
          </div>
        </form>
      </Modal>
      <ConfirmDialog
        open={removing !== null}
        title="Delete webhook"
        confirm="Delete webhook"
        busy={action.busy}
        error={action.error}
        onClose={close}
        onConfirm={() => {
          void action.run(() => send('DELETE', `/webhooks/${removing?.workflowId}`).then(close));
        }}
      >
        Delete the webhook of <strong>{removing?.workflowName}</strong>? Spndr refuses requests to
        its address after that.
      </ConfirmDialog>
    </section>
  );
}
