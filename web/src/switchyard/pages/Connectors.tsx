import { useState } from 'react';
import { ConfirmDialog, Empty, ErrorText, Modal, QueryState } from '../bits';
import { formatMoment } from '../format';
import { parseObject } from '../json';
import { send, useAction, useConnections, useMcpServers, useTools, type Action } from '../queries';
import type { Connection, ConnectionKind, CustomTool } from '../types';

interface KindInfo {
  id: ConnectionKind;
  name: string;
  param: string | null;
  secret: string;
  hint: string;
  placeholder?: string;
}

const kinds: readonly KindInfo[] = [
  {
    id: 'bearer',
    name: 'Bearer token',
    param: null,
    secret: 'Token',
    hint: 'Switchyard sends "Authorization: Bearer" and the token.',
  },
  {
    id: 'header',
    name: 'Header',
    param: 'Header name',
    secret: 'Header value',
    hint: 'Switchyard sends the header with the secret value.',
    placeholder: 'X-API-Key',
  },
  {
    id: 'basic',
    name: 'Basic sign-in',
    param: 'User name',
    secret: 'Password',
    hint: 'Switchyard sends the user name and the password as HTTP basic authentication.',
    placeholder: 'user',
  },
  {
    id: 'query',
    name: 'Query parameter',
    param: 'Parameter name',
    secret: 'Parameter value',
    hint: 'Switchyard adds the parameter to the address of the request.',
    placeholder: 'api_key',
  },
];

const kindName = (id: string) => kinds.find((kind) => kind.id === id)?.name ?? id;

export function ConnectorsPage() {
  return (
    <div className="page-pad">
      <Connections />
      <Tools />
      <Servers />
    </div>
  );
}

function Connections() {
  const connections = useConnections();
  const action = useAction();
  const [editing, setEditing] = useState<Connection | 'new' | null>(null);
  const [removing, setRemoving] = useState<Connection | null>(null);
  const rows = connections.data?.connections ?? [];

  function close() {
    setEditing(null);
    setRemoving(null);
    action.clear();
  }

  return (
    <section className="section" aria-labelledby="connections-title">
      <div className="page-head">
        <div>
          <h2 id="connections-title" className="section-title">
            Connections
          </h2>
          <p className="hint">
            A connection holds the secret for one API host. The secret stays in the OS keychain, and
            Switchyard sends it only to that host.
          </p>
        </div>
        <button type="button" className="btn" onClick={() => setEditing('new')}>
          Add connection
        </button>
      </div>
      <QueryState
        loading={connections.isLoading}
        error={connections.error}
        what="the connections"
      />
      {connections.data && rows.length === 0 ? <Empty title="No connections yet." /> : null}
      {rows.length > 0 ? (
        <ul className="rows card">
          {rows.map((item) => (
            <li key={item.id} className="row">
              <div className="row-main">
                <span className="row-title">{item.name}</span>
                <p className="hint">
                  {item.host}
                  {item.param ? ` · ${item.param}` : ''} · added {formatMoment(item.createdAt)}
                </p>
              </div>
              <div className="row-tags">
                <span className="pill na">{kindName(item.kind)}</span>
                <span className="mono hint">{item.hint}</span>
                <span className="hint">
                  {item.usedBy === 0
                    ? 'not in use'
                    : `in ${item.usedBy} ${item.usedBy === 1 ? 'workflow' : 'workflows'}`}
                </span>
              </div>
              <div className="row-actions">
                <button
                  type="button"
                  className="btn-ghost btn-sm"
                  aria-label={`Edit ${item.name}`}
                  onClick={() => setEditing(item)}
                >
                  Edit
                </button>
                <button
                  type="button"
                  className="btn-danger btn-sm"
                  aria-label={`Delete ${item.name}`}
                  onClick={() => setRemoving(item)}
                >
                  Delete
                </button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      <Modal
        open={editing !== null}
        title={editing === 'new' ? 'Add a connection' : 'Edit the connection'}
        onClose={close}
      >
        <ConnectionForm
          item={editing === 'new' || editing === null ? null : editing}
          action={action}
          onDone={close}
        />
      </Modal>
      <ConfirmDialog
        open={removing !== null}
        title="Delete connection"
        confirm="Delete connection"
        busy={action.busy}
        error={action.error}
        onClose={close}
        onConfirm={() => {
          void action.run(() => send('DELETE', `/connections/${removing?.id}`).then(close));
        }}
      >
        Delete <strong>{removing?.name}</strong>? Workflows that use this connection fail until you
        select a different one.
      </ConfirmDialog>
    </section>
  );
}

function ConnectionForm({
  item,
  action,
  onDone,
}: {
  item: Connection | null;
  action: Action;
  onDone: () => void;
}) {
  const [kind, setKind] = useState<ConnectionKind>(item?.kind ?? 'bearer');
  const info = kinds.find((entry) => entry.id === kind) ?? kinds[0]!;
  return (
    <form
      className="modal-form"
      onSubmit={(event) => {
        event.preventDefault();
        const data = new FormData(event.currentTarget);
        const secret = String(data.get('secret') ?? '');
        const body = {
          name: String(data.get('name') ?? '').trim(),
          kind,
          host: String(data.get('host') ?? '').trim(),
          ...(info.param ? { param: String(data.get('param') ?? '').trim() } : {}),
          ...(secret ? { secret } : {}),
        };
        void action.run(() =>
          (item
            ? send('PUT', `/connections/${item.id}`, body)
            : send('POST', '/connections', body)
          ).then(onDone),
        );
      }}
    >
      <div className="field">
        <label htmlFor="conn-name">Name</label>
        <input
          id="conn-name"
          name="name"
          className="mono"
          defaultValue={item?.name}
          placeholder="billing_api"
          autoComplete="off"
          required
          autoFocus
        />
      </div>
      <div className="field">
        <label htmlFor="conn-host">Host</label>
        <input
          id="conn-host"
          name="host"
          className="mono"
          defaultValue={item?.host}
          placeholder="api.example.com"
          autoComplete="off"
          required
        />
      </div>
      <div className="field">
        <label htmlFor="conn-kind">Type</label>
        <select
          id="conn-kind"
          value={kind}
          onChange={(event) => setKind(event.target.value as ConnectionKind)}
        >
          {kinds.map((entry) => (
            <option key={entry.id} value={entry.id}>
              {entry.name}
            </option>
          ))}
        </select>
        <p className="hint">{info.hint}</p>
      </div>
      {info.param ? (
        <div className="field">
          <label htmlFor="conn-param">{info.param}</label>
          <input
            id="conn-param"
            name="param"
            key={kind}
            className="mono"
            defaultValue={item?.kind === kind ? (item.param ?? '') : ''}
            placeholder={info.placeholder}
            autoComplete="off"
            required
          />
        </div>
      ) : null}
      <div className="field">
        <label htmlFor="conn-secret">{info.secret}</label>
        <input
          id="conn-secret"
          name="secret"
          type="password"
          className="mono"
          autoComplete="off"
          required={!item}
          aria-describedby="conn-secret-hint"
        />
        <p id="conn-secret-hint" className="hint">
          {item
            ? 'Keep this field empty to keep the stored secret.'
            : 'Spndr does not show it again.'}
        </p>
      </div>
      <ErrorText message={action.error} />
      <FormActions busy={action.busy} label={item ? 'Save' : 'Add connection'} onCancel={onDone} />
    </form>
  );
}

function FormActions({
  busy,
  label,
  onCancel,
}: {
  busy: boolean;
  label: string;
  onCancel: () => void;
}) {
  return (
    <div className="modal-actions">
      <button type="button" className="btn-ghost" onClick={onCancel}>
        Cancel
      </button>
      <button type="submit" className="btn allow" disabled={busy}>
        {busy ? 'Saving…' : label}
      </button>
    </div>
  );
}

const methods = ['GET', 'POST', 'PUT', 'PATCH', 'DELETE'] as const;

const sampleParameters = {
  type: 'object',
  required: ['title'],
  properties: { title: { type: 'string', description: 'The title of the ticket.' } },
};

function Tools() {
  const tools = useTools();
  const connections = useConnections();
  const action = useAction();
  const [editing, setEditing] = useState<CustomTool | 'new' | null>(null);
  const [removing, setRemoving] = useState<CustomTool | null>(null);
  const rows = tools.data?.tools ?? [];

  function close() {
    setEditing(null);
    setRemoving(null);
    action.clear();
  }

  return (
    <section className="section" aria-labelledby="tools-title">
      <div className="page-head">
        <div>
          <h2 id="tools-title" className="section-title">
            Custom tools
          </h2>
          <p className="hint">
            A custom tool is one HTTP request to your API. Agents and tool nodes can call it.
          </p>
        </div>
        <button type="button" className="btn" onClick={() => setEditing('new')}>
          Add tool
        </button>
      </div>
      <QueryState loading={tools.isLoading} error={tools.error} what="the tools" />
      {tools.data && rows.length === 0 ? <Empty title="No custom tools yet." /> : null}
      {rows.length > 0 ? (
        <ul className="rows card">
          {rows.map((item) => (
            <li key={item.id} className="row">
              <div className="row-main">
                <span className="row-title mono">{item.name}</span>
                <p className="muted">{item.description}</p>
                <p className="hint mono">{item.url}</p>
              </div>
              <div className="row-tags">
                <span className="pill na">{item.method}</span>
                {item.connectionId ? (
                  <span className="pill na">
                    {connections.data?.connections.find((entry) => entry.id === item.connectionId)
                      ?.name ?? 'connection'}
                  </span>
                ) : null}
              </div>
              <div className="row-actions">
                <button
                  type="button"
                  className="btn-ghost btn-sm"
                  aria-label={`Edit ${item.name}`}
                  onClick={() => setEditing(item)}
                >
                  Edit
                </button>
                <button
                  type="button"
                  className="btn-danger btn-sm"
                  aria-label={`Delete ${item.name}`}
                  onClick={() => setRemoving(item)}
                >
                  Delete
                </button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      <Modal
        open={editing !== null}
        wide
        title={editing === 'new' ? 'Add a custom tool' : 'Edit the custom tool'}
        onClose={close}
      >
        <ToolForm
          item={editing === 'new' || editing === null ? null : editing}
          connections={connections.data?.connections ?? []}
          action={action}
          onDone={close}
        />
      </Modal>
      <ConfirmDialog
        open={removing !== null}
        title="Delete tool"
        confirm="Delete tool"
        busy={action.busy}
        error={action.error}
        onClose={close}
        onConfirm={() => {
          void action.run(() => send('DELETE', `/tools/${removing?.id}`).then(close));
        }}
      >
        Delete <strong>{removing?.name}</strong>? Workflows that call this tool fail after that.
      </ConfirmDialog>
    </section>
  );
}

function ToolForm({
  item,
  connections,
  action,
  onDone,
}: {
  item: CustomTool | null;
  connections: readonly Connection[];
  action: Action;
  onDone: () => void;
}) {
  return (
    <form
      className="modal-form"
      onSubmit={(event) => {
        event.preventDefault();
        const data = new FormData(event.currentTarget);
        const text = (name: string) => String(data.get(name) ?? '');
        void action.run(async () => {
          const body = {
            name: text('name').trim(),
            description: text('description').trim(),
            method: text('method'),
            url: text('url').trim(),
            connectionId: text('connection') || null,
            parameters: parseObject(text('parameters'), 'parameters'),
            headers: parseObject(text('headers'), 'headers'),
            body: text('body'),
          };
          if (item) await send('PUT', `/tools/${item.id}`, body);
          else await send('POST', '/tools', body);
          onDone();
        });
      }}
    >
      <div className="field-row">
        <div className="field">
          <label htmlFor="tool-name">Name</label>
          <input
            id="tool-name"
            name="name"
            className="mono"
            defaultValue={item?.name}
            placeholder="tickets.create"
            autoComplete="off"
            required
            autoFocus
          />
        </div>
        <div className="field">
          <label htmlFor="tool-connection">Connection</label>
          <select id="tool-connection" name="connection" defaultValue={item?.connectionId ?? ''}>
            <option value="">None</option>
            {connections.map((entry) => (
              <option key={entry.id} value={entry.id}>
                {entry.name}
              </option>
            ))}
          </select>
        </div>
      </div>
      <div className="field">
        <label htmlFor="tool-description">Description for the model</label>
        <input
          id="tool-description"
          name="description"
          defaultValue={item?.description}
          placeholder="Create a support ticket with a title."
          maxLength={500}
          required
        />
      </div>
      <div className="method-row">
        <div className="field">
          <label htmlFor="tool-method">Method</label>
          <select id="tool-method" name="method" defaultValue={item?.method ?? 'POST'}>
            {methods.map((method) => (
              <option key={method} value={method}>
                {method}
              </option>
            ))}
          </select>
        </div>
        <div className="field">
          <label htmlFor="tool-url">URL</label>
          <input
            id="tool-url"
            name="url"
            className="mono"
            defaultValue={item?.url}
            placeholder="https://api.example.com/tickets/{{ args.queue }}"
            autoComplete="off"
            required
          />
        </div>
      </div>
      <div className="field">
        <label htmlFor="tool-parameters">Parameters (JSON Schema)</label>
        <textarea
          id="tool-parameters"
          name="parameters"
          className="mono"
          rows={7}
          spellCheck={false}
          defaultValue={JSON.stringify(item?.parameters ?? sampleParameters, null, 2)}
        />
      </div>
      <div className="field-row">
        <div className="field">
          <label htmlFor="tool-headers">Headers (JSON)</label>
          <textarea
            id="tool-headers"
            name="headers"
            className="mono"
            rows={4}
            spellCheck={false}
            defaultValue={JSON.stringify(item?.headers ?? {}, null, 2)}
          />
        </div>
        <div className="field">
          <label htmlFor="tool-body">Body</label>
          <textarea
            id="tool-body"
            name="body"
            className="mono"
            rows={4}
            spellCheck={false}
            defaultValue={item?.body}
            placeholder={'{ "title": "{{ args.title }}" }'}
          />
        </div>
      </div>
      <p className="hint">
        Use {'{{ args.name }}'} for an argument and {'{{ $vars.name }}'} for a variable. Switchyard
        encodes each argument that goes into the URL.
      </p>
      <ErrorText message={action.error} />
      <FormActions busy={action.busy} label={item ? 'Save' : 'Add tool'} onCancel={onDone} />
    </form>
  );
}

const serverStatus = { ok: 'ready', pending: 'lists its tools', error: 'failed' } as const;

function Servers() {
  const servers = useMcpServers();
  const connections = useConnections();
  const action = useAction();
  const [adding, setAdding] = useState(false);
  const [removing, setRemoving] = useState<{ id: string; name: string } | null>(null);
  const rows = servers.data?.servers ?? [];

  function close() {
    setAdding(false);
    setRemoving(null);
    action.clear();
  }

  return (
    <section className="section" aria-labelledby="mcp-title">
      <div className="page-head">
        <div>
          <h2 id="mcp-title" className="section-title">
            MCP servers
          </h2>
          <p className="hint">
            An MCP server gives a set of tools. Each tool shows in the builder as server.tool.
          </p>
        </div>
        <button type="button" className="btn" onClick={() => setAdding(true)}>
          Add server
        </button>
      </div>
      <QueryState loading={servers.isLoading} error={servers.error} what="the servers" />
      {adding || removing ? null : <ErrorText message={action.error} />}
      {servers.data && rows.length === 0 ? <Empty title="No MCP servers yet." /> : null}
      {rows.length > 0 ? (
        <ul className="rows card">
          {rows.map((item) => (
            <li key={item.id} className="row">
              <div className="row-main">
                <span className="row-title mono">{item.name}</span>
                <p className="hint mono">{item.url}</p>
                {item.status === 'error' ? <ErrorText message={item.error} /> : null}
                {item.tools.length > 0 ? (
                  <p className="muted">
                    {item.tools.length} {item.tools.length === 1 ? 'tool' : 'tools'}:{' '}
                    {item.tools
                      .slice(0, 8)
                      .map((tool) => tool.name)
                      .join(', ')}
                    {item.tools.length > 8 ? ', …' : ''}
                  </p>
                ) : null}
              </div>
              <div className="row-tags">
                <span
                  role="status"
                  className={
                    item.status === 'ok'
                      ? 'pill ok'
                      : item.status === 'error'
                        ? 'pill off'
                        : 'pill na'
                  }
                >
                  {serverStatus[item.status]}
                </span>
              </div>
              <div className="row-actions">
                <button
                  type="button"
                  className="btn-ghost btn-sm"
                  disabled={action.busy || item.status === 'pending'}
                  aria-label={`Refresh the tools of ${item.name}`}
                  onClick={() => void action.run(() => send('POST', `/mcp/${item.id}/sync`))}
                >
                  Refresh
                </button>
                <button
                  type="button"
                  className="btn-danger btn-sm"
                  aria-label={`Delete ${item.name}`}
                  onClick={() => setRemoving(item)}
                >
                  Delete
                </button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      <Modal open={adding} title="Add an MCP server" onClose={close}>
        <form
          className="modal-form"
          onSubmit={(event) => {
            event.preventDefault();
            const data = new FormData(event.currentTarget);
            const connectionId = String(data.get('connection') ?? '');
            void action.run(() =>
              send('POST', '/mcp', {
                name: String(data.get('name') ?? '').trim(),
                url: String(data.get('url') ?? '').trim(),
                ...(connectionId ? { connectionId } : {}),
              }).then(close),
            );
          }}
        >
          <div className="field">
            <label htmlFor="mcp-name">Name</label>
            <input
              id="mcp-name"
              name="name"
              className="mono"
              placeholder="docs"
              autoComplete="off"
              required
              autoFocus
            />
          </div>
          <div className="field">
            <label htmlFor="mcp-url">Server URL</label>
            <input
              id="mcp-url"
              name="url"
              className="mono"
              placeholder="https://mcp.example.com/mcp"
              autoComplete="off"
              required
            />
            <p className="hint">
              The server must use Streamable HTTP. Sign-in with OAuth in the browser is not
              available.
            </p>
          </div>
          <div className="field">
            <label htmlFor="mcp-connection">Connection</label>
            <select id="mcp-connection" name="connection" defaultValue="">
              <option value="">None</option>
              {(connections.data?.connections ?? []).map((entry) => (
                <option key={entry.id} value={entry.id}>
                  {entry.name}
                </option>
              ))}
            </select>
            <p className="hint">
              Select a connection for the same host if the server needs a token.
            </p>
          </div>
          <ErrorText message={action.error} />
          <FormActions busy={action.busy} label="Add server" onCancel={close} />
        </form>
      </Modal>
      <ConfirmDialog
        open={removing !== null}
        title="Delete MCP server"
        confirm="Delete server"
        busy={action.busy}
        error={action.error}
        onClose={close}
        onConfirm={() => {
          void action.run(() => send('DELETE', `/mcp/${removing?.id}`).then(close));
        }}
      >
        Delete <strong>{removing?.name}</strong>? Workflows that call its tools fail after that.
      </ConfirmDialog>
    </section>
  );
}
