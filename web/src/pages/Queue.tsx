import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useMemo, useState } from 'react';
import { api } from '../api';
import { moveSelectedId, queueKeyAction, queueShortcutsBlocked, selectedRowId } from '../console';
import { useDashboard } from '../dashboard';
import { useAction } from '../switchyard/queries';
import { decideStep, WaitingCard } from '../switchyard/WaitingCard';

const stepId = (item: { runId: string; nodeId: string }) => `step:${item.runId}:${item.nodeId}`;

export function QueuePage() {
  const { pending, waiting } = useDashboard();
  const queryClient = useQueryClient();
  const action = useAction();
  const { run } = action;
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [error, setError] = useState('');
  const ids = useMemo(
    () => [...pending.map((row) => row.id), ...waiting.map(stepId)],
    [pending, waiting],
  );
  const activeId = selectedRowId(ids, selectedId);

  async function decide(id: string, decision: 'allow' | 'deny') {
    setError('');
    try {
      await api(`/api/v1/approvals/${id}`, { method: 'POST', body: JSON.stringify({ decision }) });
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : 'The decision did not go through.');
    }
    await queryClient.invalidateQueries({ queryKey: ['approvals', 'pending'] });
  }

  useEffect(() => {
    function onKey(event: KeyboardEvent) {
      const key = queueKeyAction({
        key: event.key,
        repeat: event.repeat,
        blocked: event.metaKey || event.ctrlKey || event.altKey || queueShortcutsBlocked(document),
      });
      if (!key) return;
      if (key === 'up' || key === 'down') {
        event.preventDefault();
        setSelectedId(moveSelectedId(ids, activeId, key));
        return;
      }
      const row = pending.find((item) => item.id === activeId);
      const step = waiting.find((item) => stepId(item) === activeId);
      if (!row && !step) return;
      event.preventDefault();
      if (row) void decide(row.id, key);
      else if (step) void run(() => decideStep(step, key === 'allow' ? 'approved' : 'rejected'));
    }
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [activeId, ids, pending, queryClient, run, waiting]);

  return (
    <section className="page-pad" aria-keyshortcuts="A D" aria-label="Queue">
      <p className="hint">
        A allows the selected request. D denies it. Arrow keys move the selection.
      </p>
      {error || action.error ? (
        <p className="error" role="alert">
          {error || action.error}
        </p>
      ) : null}
      {ids.length === 0 ? <p>Nothing is waiting.</p> : null}
      {pending.length > 0 ? (
        <ul className="stack">
          {pending.map((row) => (
            <li key={row.id}>
              <article
                className={row.id === activeId ? 'card queue-card is-selected' : 'card queue-card'}
                aria-current={row.id === activeId ? 'true' : undefined}
                onClick={() => setSelectedId(row.id)}
              >
                <h2>
                  {row.app} · {row.provider} · {row.model}
                </h2>
                <p className="hint">
                  Estimate ${row.estimateUsd.toFixed(4)}
                  {row.known === false ? ' · Unknown model' : ''}
                </p>
                <div className="decisions">
                  <button
                    type="button"
                    className="btn allow"
                    onClick={() => void decide(row.id, 'allow')}
                  >
                    Allow
                  </button>
                  <button
                    type="button"
                    className="btn deny"
                    onClick={() => void decide(row.id, 'deny')}
                  >
                    Deny
                  </button>
                </div>
              </article>
            </li>
          ))}
        </ul>
      ) : null}
      {waiting.length > 0 ? (
        <section className="section" aria-labelledby="queue-workflows">
          <h2 id="queue-workflows" className="section-title">
            Workflows that wait for you
          </h2>
          <ul className="stack">
            {waiting.map((item) => (
              <li key={stepId(item)}>
                <WaitingCard
                  item={item}
                  action={action}
                  selected={stepId(item) === activeId}
                  onSelect={() => setSelectedId(stepId(item))}
                />
              </li>
            ))}
          </ul>
        </section>
      ) : null}
    </section>
  );
}
