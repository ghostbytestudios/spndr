import { useState } from 'react';
import { ConfirmDialog, Empty, ErrorText, Modal, QueryState } from '../bits';
import { formatMoment } from '../format';
import { send, useAction, useVariables } from '../queries';
import type { Variable } from '../types';

export function VariablesPage() {
  const variables = useVariables();
  const action = useAction();
  const [editing, setEditing] = useState<Variable | 'new' | null>(null);
  const [removing, setRemoving] = useState<Variable | null>(null);
  const rows = variables.data?.variables ?? [];
  const item = editing === 'new' ? null : editing;

  function close() {
    setEditing(null);
    setRemoving(null);
    action.clear();
  }

  return (
    <section className="page-pad" aria-label="Variables">
      <div className="page-head">
        <p className="hint">
          Each workflow can read a variable with {'{{ $vars.name }}'}. Do not put a secret here. Use
          a connection for a secret.
        </p>
        <button type="button" className="btn allow" onClick={() => setEditing('new')}>
          Add variable
        </button>
      </div>
      <QueryState loading={variables.isLoading} error={variables.error} what="the variables" />
      {variables.data && rows.length === 0 ? <Empty title="No variables yet." /> : null}
      {rows.length > 0 ? (
        <ul className="rows card">
          {rows.map((entry) => (
            <li key={entry.id} className="row">
              <div className="row-main">
                <span className="row-title mono">{entry.name}</span>
                <p className="muted">{entry.value}</p>
                <p className="hint">
                  {entry.description ? `${entry.description} · ` : ''}changed{' '}
                  {formatMoment(entry.updatedAt)}
                </p>
              </div>
              <div className="row-actions">
                <button
                  type="button"
                  className="btn-ghost btn-sm"
                  aria-label={`Edit ${entry.name}`}
                  onClick={() => setEditing(entry)}
                >
                  Edit
                </button>
                <button
                  type="button"
                  className="btn-danger btn-sm"
                  aria-label={`Delete ${entry.name}`}
                  onClick={() => setRemoving(entry)}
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
        title={item ? 'Edit the variable' : 'Add a variable'}
        onClose={close}
      >
        <form
          className="modal-form"
          onSubmit={(event) => {
            event.preventDefault();
            const data = new FormData(event.currentTarget);
            const body = {
              name: String(data.get('name') ?? '').trim(),
              value: String(data.get('value') ?? ''),
              description: String(data.get('description') ?? '').trim(),
            };
            void action.run(() =>
              (item
                ? send('PUT', `/variables/${item.id}`, body)
                : send('POST', '/variables', body)
              ).then(close),
            );
          }}
        >
          <div className="field">
            <label htmlFor="var-name">Name</label>
            <input
              id="var-name"
              name="name"
              className="mono"
              defaultValue={item?.name}
              placeholder="company_name"
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              required
              autoFocus
            />
            <p className="hint">Use lowercase letters, digits and _.</p>
          </div>
          <div className="field">
            <label htmlFor="var-value">Value</label>
            <textarea id="var-value" name="value" rows={3} defaultValue={item?.value} required />
          </div>
          <div className="field">
            <label htmlFor="var-description">Description (optional)</label>
            <input
              id="var-description"
              name="description"
              defaultValue={item?.description}
              maxLength={300}
            />
          </div>
          <ErrorText message={action.error} />
          <div className="modal-actions">
            <button type="button" className="btn-ghost" onClick={close}>
              Cancel
            </button>
            <button type="submit" className="btn allow" disabled={action.busy}>
              {action.busy ? 'Saving…' : 'Save'}
            </button>
          </div>
        </form>
      </Modal>
      <ConfirmDialog
        open={removing !== null}
        title="Delete variable"
        confirm="Delete variable"
        busy={action.busy}
        error={action.error}
        onClose={close}
        onConfirm={() => {
          void action.run(() => send('DELETE', `/variables/${removing?.id}`).then(close));
        }}
      >
        Delete <strong>{removing?.name}</strong>? Workflows that read it get an empty value.
      </ConfirmDialog>
    </section>
  );
}
