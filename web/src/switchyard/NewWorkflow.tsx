import { useRef, useState } from 'react';
import { useNavigate } from 'react-router';
import { ErrorText, Modal } from './bits';
import { kindLabel } from './graph-edit';
import { convertN8n, isN8nWorkflow, N8nImportError, type N8nImport } from './n8n-import';
import { send, useAction } from './queries';
import type { WorkflowDetail } from './types';

const MAX_FILE_BYTES = 2_000_000;

export function NewWorkflow() {
  const navigate = useNavigate();
  const fileRef = useRef<HTMLInputElement>(null);
  const action = useAction();
  const [open, setOpen] = useState(false);
  const [importError, setImportError] = useState('');
  const [n8n, setN8n] = useState<N8nImport>();
  const [n8nName, setN8nName] = useState('');

  async function create(body: unknown): Promise<boolean> {
    const made = await action.run(() =>
      send<{ workflow: WorkflowDetail }>('POST', '/workflows', body),
    );
    if (made) navigate(`/switchyard/workflows/${made.workflow.id}`);
    return made !== undefined;
  }

  async function importFile(file: File) {
    action.clear();
    setImportError('');
    if (file.size > MAX_FILE_BYTES) {
      setImportError('The file is too large. A workflow file is smaller than 2 MB.');
      return;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(await file.text());
    } catch {
      setImportError('The file is not JSON. Select a workflow file from Switchyard or from n8n.');
      return;
    }
    if (!isN8nWorkflow(parsed)) {
      await create({ import: parsed });
      return;
    }
    try {
      const result = convertN8n(parsed);
      setN8nName(result.name);
      setN8n(result);
    } catch (caught) {
      if (!(caught instanceof N8nImportError)) throw caught;
      setImportError(caught.message);
    }
  }

  function close() {
    setOpen(false);
    action.clear();
  }

  const dialogOpen = open || n8n !== undefined;

  return (
    <div className="head-actions">
      <button
        type="button"
        className="btn-ghost"
        disabled={action.busy}
        title="Import a workflow file from Switchyard or from n8n"
        onClick={() => fileRef.current?.click()}
      >
        Import JSON
      </button>
      <input
        ref={fileRef}
        type="file"
        accept="application/json,.json"
        hidden
        aria-label="Workflow file to import"
        onChange={(event) => {
          const file = event.target.files?.[0];
          event.target.value = '';
          if (file) void importFile(file);
        }}
      />
      <button
        type="button"
        className="btn allow"
        disabled={action.busy}
        onClick={() => setOpen(true)}
      >
        New workflow
      </button>
      {dialogOpen ? null : <ErrorText message={importError || action.error} />}
      <Modal open={open} title="New workflow" onClose={close}>
        <form
          className="modal-form"
          onSubmit={(event) => {
            event.preventDefault();
            const data = new FormData(event.currentTarget);
            void create({ name: String(data.get('name') ?? '').trim() });
          }}
        >
          <p className="muted">
            The workflow starts with one start node. You add and connect the other nodes.
          </p>
          <div className="field">
            <label htmlFor="wf-new-name">Name</label>
            <input id="wf-new-name" name="name" maxLength={80} required autoFocus />
          </div>
          <ErrorText message={action.error} />
          <div className="modal-actions">
            <button type="button" className="btn-ghost" onClick={close}>
              Cancel
            </button>
            <button type="submit" className="btn allow" disabled={action.busy}>
              {action.busy ? 'Creating…' : 'Create workflow'}
            </button>
          </div>
        </form>
      </Modal>
      <Modal
        open={n8n !== undefined}
        title="Import from n8n"
        wide
        onClose={() => {
          setN8n(undefined);
          action.clear();
        }}
      >
        {n8n ? (
          <form
            className="modal-form"
            onSubmit={(event) => {
              event.preventDefault();
              void create({
                import: {
                  name: n8nName.trim(),
                  description: 'Imported from n8n.',
                  graph: n8n.graph,
                },
              });
            }}
          >
            <p>
              {n8n.converted.length + n8n.merged.length} of {n8n.total} nodes have an equivalent in
              Switchyard.
              {n8n.unsupported.length > 0
                ? ' Each node that has no equivalent becomes a note on the canvas, and the connection goes around it.'
                : ''}
            </p>
            <div className="field">
              <label htmlFor="wf-n8n-name">Name</label>
              <input
                id="wf-n8n-name"
                value={n8nName}
                onChange={(event) => setN8nName(event.target.value)}
                maxLength={80}
                required
              />
            </div>
            <ImportReport result={n8n} />
            <ErrorText message={action.error} />
            <div className="modal-actions">
              <button type="button" className="btn-ghost" onClick={() => setN8n(undefined)}>
                Cancel
              </button>
              <button type="submit" className="btn allow" disabled={action.busy || !n8nName.trim()}>
                {action.busy ? 'Importing…' : 'Import workflow'}
              </button>
            </div>
          </form>
        ) : null}
      </Modal>
    </div>
  );
}

function ImportReport({ result }: { result: N8nImport }) {
  return (
    <div className="import-report">
      {result.unsupported.length > 0 ? (
        <section aria-labelledby="n8n-unsupported">
          <h3 id="n8n-unsupported" data-tone="warn">
            No equivalent ({result.unsupported.length})
          </h3>
          <ul>
            {result.unsupported.map((item) => (
              <li key={item.name}>
                <strong>{item.name}</strong> <span className="mono muted">{item.from}</span>
                <div className="muted">{item.reason}</div>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {result.warnings.length > 0 ? (
        <section aria-labelledby="n8n-checks">
          <h3 id="n8n-checks">Checks after the import ({result.warnings.length})</h3>
          <ul>
            {result.warnings.map((warning) => (
              <li key={warning}>{warning}</li>
            ))}
          </ul>
        </section>
      ) : null}
      <section aria-labelledby="n8n-converted">
        <h3 id="n8n-converted">Converted ({result.converted.length + result.merged.length})</h3>
        <ul>
          {result.converted.map((item) => (
            <li key={item.name}>
              <strong>{item.name}</strong>{' '}
              <span className="muted">becomes a node of the type {kindLabel[item.to]}</span>
            </li>
          ))}
          {result.merged.map((item) => (
            <li key={item.name}>
              <strong>{item.name}</strong>{' '}
              <span className="muted">becomes the model setting of {item.into}</span>
            </li>
          ))}
        </ul>
      </section>
    </div>
  );
}
