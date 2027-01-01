import { useEffect, useState } from 'react';
import { api } from '../../api';
import { BASE } from '../queries';
import type { WorkflowGraph } from '../shared';
import type { VersionInfo } from '../types';
import { Modal } from '../bits';

type Props = {
  workflowId: string;
  open: boolean;
  canEdit: boolean;
  onClose: () => void;
  onLoad: (graph: WorkflowGraph, version: number) => void;
};

const fmt = new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' });

export function VersionHistory({ workflowId, open, canEdit, onClose, onLoad }: Props) {
  const [rows, setRows] = useState<VersionInfo[]>();
  const current = rows ? Math.max(...rows.map((row) => row.version)) : 0;
  const [busy, setBusy] = useState<number>();
  const [error, setError] = useState<string>();

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setRows(undefined);
    setError(undefined);
    api<{ versions: VersionInfo[] }>(`${BASE}/workflows/${workflowId}/versions`)
      .then((body) => {
        if (!cancelled) setRows(body.versions);
      })
      .catch((caught: unknown) => {
        if (!cancelled)
          setError(
            caught instanceof Error ? caught.message : 'The request did not complete. Try again.',
          );
      });
    return () => {
      cancelled = true;
    };
  }, [open, workflowId]);

  async function load(version: number) {
    setBusy(version);
    setError(undefined);
    try {
      const body = await api<{ graph: WorkflowGraph }>(
        `${BASE}/workflows/${workflowId}/versions/${version}`,
      );
      onLoad(body.graph, version);
    } catch (caught) {
      setError(
        caught instanceof Error ? caught.message : 'The request did not complete. Try again.',
      );
    } finally {
      setBusy(undefined);
    }
  }

  return (
    <Modal open={open} title="Version history" wide onClose={onClose}>
      <div className="modal-form">
        <p className="muted">
          {canEdit
            ? 'Each save makes a new version. Put an old version on the canvas to look at it. To restore it, select Save version. The history keeps all versions.'
            : 'Each save makes a new version. Put an old version on the canvas to look at it.'}
        </p>
        {error && (
          <p className="error" role="alert">
            {error}
          </p>
        )}
        {!rows && !error && (
          <p className="muted" role="status">
            Loading the versions…
          </p>
        )}
        {rows && (
          <ul className="version-list">
            {rows.map((row) => (
              <li key={row.version}>
                <span className="chip">v{row.version}</span>
                <span className="version-meta">
                  <span>{fmt.format(new Date(row.createdAt))}</span>
                  <span className="muted">
                    {row.nodes} {row.nodes === 1 ? 'node' : 'nodes'}
                    {row.version === current ? ', current version' : ''}
                  </span>
                </span>
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={busy !== undefined}
                  aria-label={`Put version ${row.version} on the canvas`}
                  onClick={() => load(row.version)}
                >
                  {busy === row.version ? 'Loading…' : 'Put on canvas'}
                </button>
              </li>
            ))}
          </ul>
        )}
        <div className="modal-actions">
          <button type="button" className="btn" onClick={onClose}>
            Close
          </button>
        </div>
      </div>
    </Modal>
  );
}
