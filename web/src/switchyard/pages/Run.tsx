import { useState } from 'react';
import { Link, useNavigate } from 'react-router';
import { ConfirmDialog, QueryState, RunBadge } from '../bits';
import { Builder } from '../builder/Builder';
import {
  formatDuration,
  formatMicros,
  formatMoment,
  isActive,
  outputText,
  triggerLabel,
} from '../format';
import { send, useAction, useRunDetail, useWorkflow } from '../queries';
import type { RunDetail } from '../types';
import { useBuilderOptions } from './Workflow';

export function RunPage({ id }: { id: string }) {
  const run = useRunDetail(id);
  const data = run.data?.run;
  if (!data) {
    return (
      <section className="page-pad">
        <QueryState loading={run.isLoading} error={run.error} what="the run" />
        {run.error ? <Link to="/switchyard/runs">Go to the runs</Link> : null}
      </section>
    );
  }
  return <RunView key={data.id} run={data} />;
}

function RunView({ run }: { run: RunDetail }) {
  const navigate = useNavigate();
  const workflow = useWorkflow(run.workflowId);
  const example = workflow.data?.workflow.example === true;
  const options = useBuilderOptions(example, run.workflowId);
  const action = useAction();
  const [asking, setAsking] = useState(false);
  const name = (nodeId: string) =>
    run.graph.nodes.find((node) => node.id === nodeId)?.name ?? nodeId;

  return (
    <div className="builder-page">
      <div className="builder-head">
        <Link className="back-link" to="/switchyard/runs">
          Runs
        </Link>
        <RunBadge status={run.status} />
        <span className="hint">
          {triggerLabel[run.trigger]} · {formatMoment(run.createdAt)}
          {formatDuration(run) ? ` · ${formatDuration(run)}` : ''} · {formatMicros(run.costMicros)}{' '}
          · v{run.version}
        </span>
        <div className="top-spacer" />
        <Link className="btn-ghost btn-sm" to={`/switchyard/workflows/${run.workflowId}`}>
          Open workflow
        </Link>
        {isActive(run.status) ? null : (
          <button type="button" className="btn-danger btn-sm" onClick={() => setAsking(true)}>
            Delete run
          </button>
        )}
      </div>
      <Builder
        workflowId={run.workflowId}
        graph={run.graph}
        version={run.version}
        sampleInput={{ text: '' }}
        latestRunId={run.id}
        run={run}
        canEdit={false}
        demo={example}
        {...options}
      />
      <div className="run-facts">
        <article className="card">
          <h2>Input</h2>
          <pre className="code">{outputText(run.input)}</pre>
        </article>
        <article className="card">
          <h2>Output</h2>
          <pre className="code">{outputText(run.output) || 'No output yet.'}</pre>
        </article>
        {run.decisions.length > 0 ? (
          <article className="card">
            <h2>Decisions</h2>
            <ul className="facts">
              {run.decisions.map((item) => (
                <li key={`${item.nodeId}-${item.createdAt}`}>
                  <strong>{name(item.nodeId)}</strong>{' '}
                  {item.decision === 'approved' ? 'approved' : 'rejected'}{' '}
                  <span className="hint">{formatMoment(item.createdAt)}</span>
                  {item.comment ? <p className="muted">{item.comment}</p> : null}
                </li>
              ))}
            </ul>
          </article>
        ) : null}
      </div>
      <ConfirmDialog
        open={asking}
        title="Delete run"
        confirm="Delete run"
        busy={action.busy}
        error={action.error}
        onClose={() => {
          setAsking(false);
          action.clear();
        }}
        onConfirm={() => {
          void action.run(async () => {
            await send('DELETE', `/runs/${run.id}`);
            navigate('/switchyard/runs', { replace: true });
          });
        }}
      >
        Delete this run with its input, its output and its events? The cost stays in the audit log
        of Spndr. You cannot undo this.
      </ConfirmDialog>
    </div>
  );
}
