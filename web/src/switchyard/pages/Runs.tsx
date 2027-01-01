import { Link, useNavigate, useSearchParams } from 'react-router';
import { Empty, ErrorText, QueryState, RunBadge } from '../bits';
import { formatDuration, formatMicros, formatMoment, statusLabel, triggerLabel } from '../format';
import { useAction, useRuns, useSwitchyardSummary, useWorkflows } from '../queries';
import type { RunStatus } from '../shared';
import { WaitingCard } from '../WaitingCard';

const statuses = Object.keys(statusLabel) as RunStatus[];

export function RunsPage() {
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  const status = params.get('status') ?? '';
  const workflow = params.get('workflow') ?? '';
  const runs = useRuns({ status, workflow });
  const workflows = useWorkflows();
  const summary = useSwitchyardSummary();
  const action = useAction();
  const rows = runs.data?.runs ?? [];
  const waiting = (summary.data?.waiting ?? []).filter(
    (item) => !workflow || item.workflowId === workflow,
  );

  function filter(key: 'status' | 'workflow', value: string) {
    const next = new URLSearchParams(params);
    if (value) next.set(key, value);
    else next.delete(key);
    setParams(next, { replace: true });
  }

  return (
    <section className="page-pad" aria-label="Runs">
      {waiting.length > 0 ? (
        <section className="section" aria-labelledby="waiting-title">
          <h2 id="waiting-title" className="section-title">
            Waiting for you
          </h2>
          <ul className="stack">
            {waiting.map((item) => (
              <li key={`${item.runId}-${item.nodeId}`}>
                <WaitingCard item={item} action={action} />
              </li>
            ))}
          </ul>
          <ErrorText message={action.error} />
        </section>
      ) : null}
      <search>
        <form className="filters" onSubmit={(event) => event.preventDefault()}>
          <div className="field">
            <label htmlFor="run-workflow">Workflow</label>
            <select
              id="run-workflow"
              value={workflow}
              onChange={(event) => filter('workflow', event.target.value)}
            >
              <option value="">All workflows</option>
              {(workflows.data?.workflows ?? []).map((item) => (
                <option key={item.id} value={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
          </div>
          <div className="field">
            <label htmlFor="run-status">Status</label>
            <select
              id="run-status"
              value={status}
              onChange={(event) => filter('status', event.target.value)}
            >
              <option value="">Any</option>
              {statuses.map((item) => (
                <option key={item} value={item}>
                  {statusLabel[item]}
                </option>
              ))}
            </select>
          </div>
        </form>
      </search>
      <QueryState loading={runs.isLoading} error={runs.error} what="the runs" />
      {runs.data && rows.length === 0 ? (
        <Empty title={status || workflow ? 'No runs for this filter.' : 'No runs yet.'}>
          {status || workflow ? null : (
            <p className="hint">Open a workflow and select Run workflow.</p>
          )}
        </Empty>
      ) : null}
      {rows.length > 0 ? (
        <div className="card table-card">
          <table className="log-table runs-table">
            <thead>
              <tr>
                <th scope="col">Workflow</th>
                <th scope="col">Status</th>
                <th scope="col">Cost</th>
                <th scope="col">Tokens</th>
                <th scope="col">Time</th>
                <th scope="col">Started</th>
                <th scope="col">Start</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((run) => (
                <tr
                  key={run.id}
                  className="row-link"
                  onClick={(event) => {
                    if (event.target instanceof Element && event.target.closest('a')) return;
                    navigate(`/switchyard/runs/${run.id}`);
                  }}
                >
                  <td>
                    <Link to={`/switchyard/runs/${run.id}`}>{run.workflowName}</Link>{' '}
                    <span className="mono hint">{run.id.slice(0, 8)}</span>
                  </td>
                  <td>
                    <RunBadge status={run.status} />
                  </td>
                  <td className="num">{formatMicros(run.costMicros)}</td>
                  <td className="num">{run.tokens.toLocaleString('en')}</td>
                  <td className="num">{formatDuration(run)}</td>
                  <td>
                    <time dateTime={run.createdAt} title={run.createdAt}>
                      {formatMoment(run.createdAt)}
                    </time>
                  </td>
                  <td className="muted">{triggerLabel[run.trigger]}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </section>
  );
}
