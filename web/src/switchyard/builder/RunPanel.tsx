import { useState, type ReactNode } from 'react';
import type { WorkflowNode } from '../shared';
import type { RunView } from '../run-state';
import { ErrorText } from '../bits';
import { formatMicros, outputText, statusLabel } from '../format';
import { StatusIcon } from '../icons';

type Props = {
  runId: string | null;
  view: RunView;
  nodes: WorkflowNode[];
  onDecide: (nodeId: string, decision: 'approved' | 'rejected', comment: string) => Promise<void>;
  onCancel: () => Promise<void>;
  tab: PanelTab;
  onTab: (tab: PanelTab) => void;
  settings: ReactNode;
  demo: boolean;
};

export const panelTabs = ['Output', 'Events', 'State', 'Node settings'] as const;
export type PanelTab = (typeof panelTabs)[number];
const tabs = panelTabs;

export function RunPanel({
  runId,
  view,
  nodes,
  onDecide,
  onCancel,
  tab,
  onTab: setTab,
  settings,
  demo,
}: Props) {
  const [comment, setComment] = useState('');
  const [busy, setBusy] = useState(false);
  const name = (id?: string) => nodes.find((n) => n.id === id)?.name ?? id ?? '';
  const waitingId = Object.entries(view.nodes).find(([, n]) => n.status === 'waiting')?.[0];
  const textNode = view.lastTextNode;
  const streaming = textNode ? view.nodes[textNode] : undefined;
  const steps = Object.values(view.nodes).filter((n) => n.status === 'done').length;
  const active = view.status === 'queued' || view.status === 'running' || view.status === 'waiting';

  return (
    <aside className="panel" aria-label="Run and node settings">
      {!runId ? (
        <p className="panel-empty">
          No runs yet. Press Run workflow to start one. Its steps stream in here.
        </p>
      ) : (
        <div className="panel-head">
          <div className="panel-title">
            <h2>
              Run <span className="mono muted">{runId.slice(0, 8)}</span>
            </h2>
            <span className="panel-status">
              <StatusIcon
                status={
                  view.status === 'succeeded'
                    ? 'done'
                    : view.status === 'queued'
                      ? 'pending'
                      : view.status
                }
              />
              {statusLabel[view.status]}
            </span>
            {active && (
              <button type="button" className="btn btn-sm deny" onClick={onCancel}>
                Stop run
              </button>
            )}
          </div>
          <dl className="stats">
            <div>
              <dt>Steps</dt>
              <dd>
                {steps}/{nodes.length}
              </dd>
            </div>
            <div>
              <dt>Elapsed</dt>
              <dd>{(view.t / 1000).toFixed(1)}s</dd>
            </div>
            <div>
              <dt>Tokens</dt>
              <dd>{view.tokens.toLocaleString('en')}</dd>
            </div>
            <div>
              <dt>Cost</dt>
              <dd>{formatMicros(view.costMicros)}</dd>
            </div>
          </dl>
          <p className="muted">
            {demo
              ? 'This example uses a simulated model. It spends nothing.'
              : 'The cost comes from the calls that Spndr recorded for this run.'}
          </p>
          {view.status === 'queued' && (
            <p className="muted">Waiting for the engine to pick this up…</p>
          )}
          <ErrorText message={view.error} />
        </div>
      )}

      {runId && active && waitingId && (
        <div className="panel-approval">
          <div className="decision">
            <strong>{name(waitingId)}</strong>
            <span className="muted">{view.nodes[waitingId]?.waitingMessage}</span>
            <label htmlFor="approval-comment" className="muted">
              Comment (optional)
            </label>
            <textarea
              id="approval-comment"
              rows={2}
              value={comment}
              onChange={(e) => setComment(e.target.value)}
            />
            <div className="decisions">
              <button
                type="button"
                className="btn btn-sm allow"
                disabled={busy}
                onClick={async () => {
                  setBusy(true);
                  await onDecide(waitingId, 'approved', comment);
                  setComment('');
                  setBusy(false);
                }}
              >
                Approve
              </button>
              <button
                type="button"
                className="btn btn-sm deny"
                disabled={busy}
                onClick={async () => {
                  setBusy(true);
                  await onDecide(waitingId, 'rejected', comment);
                  setComment('');
                  setBusy(false);
                }}
              >
                Reject
              </button>
            </div>
          </div>
        </div>
      )}

      <div role="tablist" aria-label="Run details and node settings" className="tabs">
        {tabs.map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            id={`tab-${t.replace(' ', '-')}`}
            className="tab"
            aria-selected={tab === t}
            tabIndex={tab === t ? 0 : -1}
            onClick={() => setTab(t)}
            onKeyDown={(e) => {
              const i = tabs.indexOf(tab);
              const step = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? tabs.length - 1 : 0;
              if (step === 0) return;
              const next = tabs[(i + step) % tabs.length]!;
              setTab(next);
              document.getElementById(`tab-${next.replace(' ', '-')}`)?.focus();
            }}
          >
            {t}
          </button>
        ))}
      </div>

      <div
        role="tabpanel"
        aria-labelledby={`tab-${tab.replace(' ', '-')}`}
        tabIndex={0}
        className="tabpanel"
      >
        <div className="tabpanel-body">
          {tab === 'Output' && !runId && (
            <p className="muted">Agent output appears here as it streams.</p>
          )}
          {tab === 'Output' &&
            runId &&
            (streaming ? (
              <>
                <h3>{name(textNode)}</h3>
                <p className="stream" aria-live="polite">
                  {streaming.text}
                  {streaming.status === 'running' && <span className="caret" />}
                </p>
                {view.output !== undefined && view.status === 'succeeded' && (
                  <>
                    <h3>Final output</h3>
                    <p className="stream">{outputText(view.output)}</p>
                  </>
                )}
              </>
            ) : (
              <p className="muted">Agent output appears here as it streams.</p>
            ))}
          {tab === 'Events' && <EventList view={view} name={name} />}
          {tab === 'State' && (
            <pre className="state-json">{JSON.stringify(view.state, null, 2)}</pre>
          )}
          {tab === 'Node settings' && settings}
        </div>
      </div>
    </aside>
  );
}

function EventList({ view, name }: { view: RunView; name: (id?: string) => string }) {
  const rows = Object.entries(view.nodes).flatMap(([id, n]) =>
    n.attempts.map((a, i) => ({
      id,
      t: a.start,
      text: a.failed
        ? `attempt ${i + 1} failed: ${a.error}`
        : `attempt ${i + 1}${a.end !== undefined ? ` ${((a.end - a.start) / 1000).toFixed(2)}s` : ' running'}`,
    })),
  );
  for (const [id, n] of Object.entries(view.nodes)) {
    for (const note of n.notes ?? []) rows.push({ id, t: note.t, text: note.text });
  }
  rows.sort((a, b) => b.t - a.t);
  return (
    <ul className="events">
      {rows.map((r, i) => (
        <li key={i}>
          {(r.t / 1000).toFixed(2)}s <b>{name(r.id)}</b> {r.text}
        </li>
      ))}
    </ul>
  );
}
