import { useState } from 'react';
import { Link, useNavigate } from 'react-router';
import { useDashboard } from '../../dashboard';
import { ConfirmDialog, Empty, ErrorText, Modal, QueryState, RunBadge } from '../bits';
import { formatMoment } from '../format';
import { NewWorkflow } from '../NewWorkflow';
import { send, useAction, useTemplates, useWorkflows } from '../queries';
import type { Workflow, WorkflowDetail } from '../types';

export function WorkflowsPage() {
  const workflows = useWorkflows();
  const rows = workflows.data?.workflows ?? [];
  return (
    <section className="page-pad" aria-label="Workflows">
      <div className="page-head">
        <p className="hint">
          A workflow connects models, tools and people. Each model call goes through Spndr, thus the
          caps and the approvals of its app apply.
        </p>
        <NewWorkflow />
      </div>
      <QueryState loading={workflows.isLoading} error={workflows.error} what="the workflows" />
      {workflows.data && rows.length === 0 ? (
        <Empty title="No workflows yet.">
          <p className="hint">Make a new one, import a file, or start from an example below.</p>
        </Empty>
      ) : null}
      {rows.length > 0 ? (
        <ul className="rows card">
          {rows.map((item) => (
            <WorkflowRow key={item.id} item={item} />
          ))}
        </ul>
      ) : null}
      <Templates />
    </section>
  );
}

function WorkflowRow({ item }: { item: Workflow }) {
  const action = useAction();
  const [mode, setMode] = useState<'edit' | 'delete' | null>(null);

  function close() {
    setMode(null);
    action.clear();
  }

  return (
    <li className="row">
      <div className="row-main">
        <Link className="row-title" to={`/switchyard/workflows/${item.id}`}>
          {item.name}
        </Link>
        {item.description ? <p className="muted">{item.description}</p> : null}
        <p className="hint">
          v{item.version} · app {item.app} · edited {formatMoment(item.updatedAt)}
          {item.nextRunAt ? ` · next run ${formatMoment(item.nextRunAt)}` : ''}
        </p>
        {mode === null ? <ErrorText message={action.error} /> : null}
      </div>
      <div className="row-tags">
        {item.example ? <span className="pill na">example</span> : null}
        {item.scheduled ? <span className="pill na">schedule</span> : null}
        {item.webhook ? <span className="pill na">webhook</span> : null}
        {item.lastRun ? (
          <Link to={`/switchyard/runs/${item.lastRun.id}`} aria-label={`Last run of ${item.name}`}>
            <RunBadge status={item.lastRun.status} />
          </Link>
        ) : (
          <span className="hint">no runs</span>
        )}
      </div>
      <div className="row-actions">
        <button
          type="button"
          className="btn-ghost btn-sm"
          disabled={action.busy}
          aria-label={`Duplicate ${item.name}`}
          onClick={() => void action.run(() => send('POST', `/workflows/${item.id}/duplicate`))}
        >
          Duplicate
        </button>
        <button
          type="button"
          className="btn-ghost btn-sm"
          aria-label={`Edit the details of ${item.name}`}
          onClick={() => setMode('edit')}
        >
          Details
        </button>
        <button
          type="button"
          className="btn-danger btn-sm"
          aria-label={`Delete ${item.name}`}
          onClick={() => setMode('delete')}
        >
          Delete
        </button>
      </div>
      <Modal open={mode === 'edit'} title="Workflow details" onClose={close}>
        <WorkflowDetails item={item} action={action} onDone={close} />
      </Modal>
      <ConfirmDialog
        open={mode === 'delete'}
        title="Delete workflow"
        confirm="Delete workflow"
        busy={action.busy}
        error={action.error}
        onClose={close}
        onConfirm={() => {
          void action.run(() => send('DELETE', `/workflows/${item.id}`).then(close));
        }}
      >
        Delete <strong>{item.name}</strong>? This also deletes its versions and its runs. You cannot
        undo this.
      </ConfirmDialog>
    </li>
  );
}

export function WorkflowDetails({
  item,
  action,
  onDone,
}: {
  item: Workflow;
  action: ReturnType<typeof useAction>;
  onDone: () => void;
}) {
  const { apps } = useDashboard();
  const names = apps.some((app) => app.name === item.app)
    ? apps.map((app) => app.name)
    : [item.app, ...apps.map((app) => app.name)];
  return (
    <form
      className="modal-form"
      onSubmit={(event) => {
        event.preventDefault();
        const data = new FormData(event.currentTarget);
        const body = {
          name: String(data.get('name') ?? '').trim(),
          description: String(data.get('description') ?? '').trim(),
          app: String(data.get('app') ?? item.app),
        };
        void action.run(() => send('PATCH', `/workflows/${item.id}`, body).then(onDone));
      }}
    >
      <div className="field">
        <label htmlFor={`name-${item.id}`}>Name</label>
        <input
          id={`name-${item.id}`}
          name="name"
          defaultValue={item.name}
          maxLength={80}
          required
          autoFocus
        />
      </div>
      <div className="field">
        <label htmlFor={`description-${item.id}`}>Description</label>
        <textarea
          id={`description-${item.id}`}
          name="description"
          rows={3}
          defaultValue={item.description}
          maxLength={500}
        />
      </div>
      <div className="field">
        <label htmlFor={`app-${item.id}`}>Spndr app</label>
        <select id={`app-${item.id}`} name="app" defaultValue={item.app}>
          {names.map((name) => (
            <option key={name} value={name}>
              {name}
            </option>
          ))}
        </select>
        <p className="hint">The caps and the approval rule of this app apply to the model calls.</p>
      </div>
      <ErrorText message={action.error} />
      <div className="modal-actions">
        <button type="button" className="btn-ghost" onClick={onDone}>
          Cancel
        </button>
        <button type="submit" className="btn allow" disabled={action.busy}>
          {action.busy ? 'Saving…' : 'Save'}
        </button>
      </div>
    </form>
  );
}

function Templates() {
  const templates = useTemplates();
  const action = useAction();
  const navigate = useNavigate();
  const rows = templates.data?.templates ?? [];
  if (rows.length === 0) return null;

  async function use(slug: string) {
    const body = await action.run(() =>
      send<{ workflow: WorkflowDetail }>('POST', '/workflows', { template: slug }),
    );
    if (body) navigate(`/switchyard/workflows/${body.workflow.id}`);
  }

  return (
    <section className="section" aria-labelledby="examples-title">
      <h2 id="examples-title" className="section-title">
        Examples
      </h2>
      <p className="hint">
        An example uses a simulated model and sample tools. It needs no key and it spends nothing.
      </p>
      <ErrorText message={action.error} />
      <div className="tiles">
        {rows.map((item) => (
          <article key={item.slug} className="card tile">
            <h3>{item.name}</h3>
            <p className="muted">{item.description}</p>
            <div className="tile-foot">
              <span className="hint">{item.nodes} nodes</span>
              <button
                type="button"
                className="btn btn-sm"
                disabled={action.busy}
                aria-label={`Use the example ${item.name}`}
                onClick={() => void use(item.slug)}
              >
                Use example
              </button>
            </div>
          </article>
        ))}
      </div>
    </section>
  );
}
