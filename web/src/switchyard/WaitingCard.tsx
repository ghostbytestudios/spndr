import { useState } from 'react';
import { Link } from 'react-router';
import { formatMicros, formatMoment } from './format';
import { send, type Action } from './queries';
import type { WaitingApproval } from './types';

export function decideStep(
  item: Pick<WaitingApproval, 'runId' | 'nodeId'>,
  decision: 'approved' | 'rejected',
  comment = '',
): Promise<unknown> {
  const note = comment.trim();
  return send('POST', `/runs/${item.runId}/approvals`, {
    nodeId: item.nodeId,
    decision,
    ...(note ? { comment: note } : {}),
  });
}

export function WaitingCard({
  item,
  action,
  selected = false,
  onSelect,
}: {
  item: WaitingApproval;
  action: Action;
  selected?: boolean;
  onSelect?: () => void;
}) {
  const [comment, setComment] = useState('');
  const field = `comment-${item.runId}-${item.nodeId}`;
  return (
    <article
      className={selected ? 'card waiting-card is-selected' : 'card waiting-card'}
      aria-current={selected ? 'true' : undefined}
      onClick={onSelect}
    >
      <div className="waiting-text">
        <h2>
          {item.workflowName} · {item.name}
        </h2>
        {item.message ? <p>{item.message}</p> : null}
        {item.text ? <blockquote className="quote">{item.text}</blockquote> : null}
        <p className="hint">
          Waits since {formatMoment(item.since)} · {formatMicros(item.costMicros)} so far ·{' '}
          <Link to={`/switchyard/runs/${item.runId}`}>Open the run</Link>
        </p>
      </div>
      <div className="waiting-actions">
        <label className="sr-only" htmlFor={field}>
          Comment
        </label>
        <input
          id={field}
          value={comment}
          maxLength={2000}
          placeholder="Comment (optional)"
          onChange={(event) => setComment(event.target.value)}
        />
        <div className="decisions">
          <button
            type="button"
            className="btn allow"
            disabled={action.busy}
            onClick={() => void action.run(() => decideStep(item, 'approved', comment))}
          >
            Approve
          </button>
          <button
            type="button"
            className="btn deny"
            disabled={action.busy}
            onClick={() => void action.run(() => decideStep(item, 'rejected', comment))}
          >
            Reject
          </button>
        </div>
      </div>
    </article>
  );
}
