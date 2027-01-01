import { useEffect, useRef, type ReactNode } from 'react';
import { statusLabel } from './format';
import type { RunStatus } from './shared';

export function Modal({
  open,
  title,
  wide,
  onClose,
  children,
}: {
  open: boolean;
  title: string;
  wide?: boolean;
  onClose: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);

  useEffect(() => {
    const dialog = ref.current;
    if (!dialog) return;
    if (open && !dialog.open) dialog.showModal();
    if (!open && dialog.open) dialog.close();
  }, [open]);

  return (
    <dialog
      ref={ref}
      className={wide ? 'modal modal-wide' : 'modal'}
      aria-label={title}
      onClose={onClose}
      onClick={(event) => {
        if (event.target === ref.current) onClose();
      }}
    >
      {open ? (
        <div className="modal-body">
          <h2>{title}</h2>
          {children}
        </div>
      ) : null}
    </dialog>
  );
}

export function ConfirmDialog({
  open,
  title,
  confirm,
  busy,
  error,
  onClose,
  onConfirm,
  children,
}: {
  open: boolean;
  title: string;
  confirm: string;
  busy: boolean;
  error?: string;
  onClose: () => void;
  onConfirm: () => void;
  children: ReactNode;
}) {
  return (
    <Modal open={open} title={title} onClose={onClose}>
      <div className="modal-form">
        <p>{children}</p>
        <ErrorText message={error} />
        <div className="modal-actions">
          <button type="button" className="btn-ghost" onClick={onClose} autoFocus>
            Cancel
          </button>
          <button type="button" className="btn-danger" disabled={busy} onClick={onConfirm}>
            {busy ? 'Deleting…' : confirm}
          </button>
        </div>
      </div>
    </Modal>
  );
}

export function ErrorText({ message }: { message?: string | null }) {
  if (!message) return null;
  return (
    <p className="error" role="alert">
      {message}
    </p>
  );
}

export function RunBadge({ status }: { status: RunStatus }) {
  return (
    <span className="state" data-status={status}>
      {statusLabel[status]}
    </span>
  );
}

export function Empty({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="card empty-card">
      <p className="empty-title">{title}</p>
      {children}
    </div>
  );
}

export function QueryState({
  loading,
  error,
  what,
}: {
  loading: boolean;
  error: Error | null;
  what: string;
}) {
  if (error) return <ErrorText message={error.message} />;
  if (loading) {
    return (
      <p className="hint" role="status">
        Loading {what}…
      </p>
    );
  }
  return null;
}
