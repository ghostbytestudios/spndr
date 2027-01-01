import { formatLocalTime } from '../../time';
import { Empty, QueryState } from '../bits';
import { activityLabel } from '../format';
import { useActivity } from '../queries';
import type { ActivityEntry } from '../types';

export function activityDetail(entry: Pick<ActivityEntry, 'target' | 'data'>): string {
  const data = entry.data ?? {};
  const parts = Object.entries(data)
    .filter(([, value]) => value !== null && value !== undefined && value !== '')
    .map(([key, value]) => `${key}: ${typeof value === 'object' ? JSON.stringify(value) : value}`);
  if (entry.target) parts.push(entry.target);
  return parts.join(' · ');
}

export function ActivityPage() {
  const activity = useActivity();
  const rows = activity.data?.entries ?? [];
  return (
    <section className="page-pad" aria-label="Activity">
      <p className="hint">
        The changes to workflows, connectors and keys, and the decisions on runs. The model calls
        are in the audit log of Spndr.
      </p>
      <QueryState loading={activity.isLoading} error={activity.error} what="the activity" />
      {activity.data && rows.length === 0 ? <Empty title="Nothing yet." /> : null}
      {rows.length > 0 ? (
        <div className="card table-card">
          <table className="log-table activity-table">
            <thead>
              <tr>
                <th scope="col">Time</th>
                <th scope="col">Action</th>
                <th scope="col">Detail</th>
                <th scope="col">From</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((entry) => (
                <tr key={entry.id}>
                  <td>
                    <time dateTime={entry.createdAt} title={entry.createdAt}>
                      {formatLocalTime(entry.createdAt)}
                    </time>
                  </td>
                  <td>{activityLabel(entry.action)}</td>
                  <td className="muted wrap-cell">{activityDetail(entry)}</td>
                  <td className="muted">{entry.via ?? 'dashboard'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </section>
  );
}
