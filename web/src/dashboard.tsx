import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { useLocation, useNavigate } from 'react-router';
import { api, ApiError } from './api';
import { useSwitchyardSummary } from './switchyard/queries';
import type { RunSummary, WaitingApproval } from './switchyard/types';
import {
  announceStatus,
  approvalArrivalAction,
  logPath,
  readPrefs,
  readQueueJumpBlock,
  rejectionNotice,
  startOfUtcDay,
  streamClosedAction,
  usageRecordedNotice,
  type LiveStatus,
} from './console';

export interface ApprovalRow {
  id: string;
  app: string;
  provider: string;
  model: string;
  estimateUsd: number;
  createdAt?: string;
  expiresAt?: string;
  known?: boolean;
}

export interface LogEntry {
  id: string;
  createdAt: string;
  app: string;
  provider: string;
  model: string;
  inputTokens: number;
  outputTokens: number;
  costUsd: number;
  costSource?: string;
  known?: boolean;
  status: string;
  httpStatus: number;
  runId?: string;
}

export interface AppRow {
  name: string;
  tokenHint: string;
  dailyUsd: number | null;
  monthlyUsd: number | null;
}

interface DashboardValue {
  app: string;
  setApp: (app: string) => void;
  apps: AppRow[];
  live: LiveStatus;
  pending: ApprovalRow[];
  waiting: WaitingApproval[];
  recentRuns: RunSummary[];
  recent: LogEntry[];
  announcement: string;
  port: number;
  notice: string;
  dismissNotice: () => void;
}

const DashboardContext = createContext<DashboardValue | null>(null);

export function useDashboard(): DashboardValue {
  const value = useContext(DashboardContext);
  if (!value) throw new Error('Dashboard context is missing.');
  return value;
}

export function DashboardProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const location = useLocation();
  const pathRef = useRef(location.pathname);
  pathRef.current = location.pathname;
  const [app, setApp] = useState('');
  const [live, setLive] = useState<LiveStatus>(
    import.meta.env.VITE_SPNDR_DEMO === 'true' ? 'demo' : 'connecting',
  );
  const [announcement, setAnnouncement] = useState('');
  const [notice, setNotice] = useState('');
  const dismissNotice = useCallback(() => setNotice(''), []);
  const dayStart = startOfUtcDay();

  const apps = useQuery({
    queryKey: ['apps'],
    queryFn: () => api<{ apps: AppRow[] }>('/api/v1/apps'),
  });
  const pendingQuery = useQuery({
    queryKey: ['approvals', 'pending'],
    queryFn: () => api<{ approvals: ApprovalRow[] }>('/api/v1/approvals?status=pending'),
    refetchInterval: live === 'demo' ? false : 5000,
  });
  const recentQuery = useQuery({
    queryKey: ['log', 'today', app, dayStart],
    queryFn: () => api<{ entries: LogEntry[] }>(logPath(app, '8', dayStart)),
  });
  const switchyard = useSwitchyardSummary();
  const status = useQuery({
    queryKey: ['status'],
    queryFn: () => api<{ port?: number }>('/api/v1/status'),
  });

  useEffect(() => {
    if (import.meta.env.VITE_SPNDR_DEMO === 'true') return;
    const source = new EventSource('/api/v1/events', { withCredentials: true });
    const hold = (message: string, title: string, body: string) => {
      const action = approvalArrivalAction({
        openQueue: readPrefs().openQueue,
        onQueue: pathRef.current === '/queue',
        blocked: readQueueJumpBlock(document),
      });
      if (action === 'navigate') {
        setAnnouncement(message);
        navigate('/queue');
      } else if (action === 'notify') {
        const held = `${message} The queue stayed put so this form keeps what you typed.`;
        setNotice(held);
        const announced = announceStatus(document, `${held} Actions available`);
        setAnnouncement(announced ? message : `${held} Actions available`);
      } else {
        setAnnouncement(message);
      }
      if ('Notification' in window && Notification.permission === 'granted') {
        new Notification(title, { body });
      }
    };
    source.onopen = () => setLive('live');
    source.onerror = () => {
      if (source.readyState !== EventSource.CLOSED) {
        setLive('reconnecting');
        return;
      }
      void api('/api/v1/session')
        .then(() => setLive('reconnecting'))
        .catch((error: unknown) => {
          if (error instanceof ApiError && streamClosedAction(error.status) === 'setup') {
            void queryClient.invalidateQueries({ queryKey: ['session'] });
            return;
          }
          setLive('reconnecting');
        });
    };
    source.addEventListener('approval.requested', (event) => {
      const data = JSON.parse((event as MessageEvent<string>).data) as {
        id?: string;
        app?: string;
        model?: string;
        estimateMicros?: number;
        known?: boolean;
      };
      const who = data.app ?? 'An app';
      const unknown =
        data.known === false
          ? ' The model is not in the price table, so the estimate uses the highest listed rate.'
          : '';
      const dollars = ((data.estimateMicros ?? 0) / 1_000_000).toFixed(4);
      void queryClient.invalidateQueries({ queryKey: ['approvals', 'pending'] });
      hold(
        `${who} is waiting for approval${data.model ? ` on ${data.model}` : ''}.${unknown}`,
        'Spndr is holding a request',
        `${who} wants to spend about $${dollars}. Open the queue to allow or deny it.`,
      );
    });
    source.addEventListener('run.changed', (event) => {
      const data = JSON.parse((event as MessageEvent<string>).data) as {
        runId?: string;
        workflowName?: string;
        status?: string;
      };
      void queryClient.invalidateQueries({ queryKey: ['sy', 'summary'] });
      void queryClient.invalidateQueries({ queryKey: ['sy', 'runs'] });
      void queryClient.invalidateQueries({ queryKey: ['sy', 'run', data.runId] });
      void queryClient.invalidateQueries({ queryKey: ['sy', 'workflows'] });
      if (data.status !== 'waiting') return;
      const who = data.workflowName ?? 'A workflow';
      hold(
        `${who} is waiting for your approval.`,
        'A workflow is waiting for you',
        `${who} needs a decision. Open the queue to approve or reject the step.`,
      );
    });
    source.addEventListener('workflow.changed', () => {
      void queryClient.invalidateQueries({ queryKey: ['sy', 'summary'] });
      void queryClient.invalidateQueries({ queryKey: ['sy', 'workflows'] });
    });
    source.addEventListener('approval.resolved', () => {
      void queryClient.invalidateQueries({ queryKey: ['approvals', 'pending'] });
    });
    source.addEventListener('usage.recorded', (event) => {
      const data = JSON.parse((event as MessageEvent<string>).data) as {
        app?: string;
        model?: string;
        httpStatus?: number;
        known?: boolean;
      };
      void queryClient.invalidateQueries({ queryKey: ['usage'] });
      void queryClient.invalidateQueries({ queryKey: ['log'] });
      const notice = usageRecordedNotice(data);
      if (notice) setAnnouncement(notice);
    });
    source.addEventListener('request.rejected', (event) => {
      const data = JSON.parse((event as MessageEvent<string>).data) as {
        app?: string;
        reason?: string;
      };
      void queryClient.invalidateQueries({ queryKey: ['log'] });
      const notice = rejectionNotice(data);
      if (notice) setAnnouncement(notice);
    });
    source.addEventListener('app.changed', () => {
      void queryClient.invalidateQueries({ queryKey: ['apps'] });
    });
    source.addEventListener('cap.changed', () => {
      void queryClient.invalidateQueries({ queryKey: ['apps'] });
      void queryClient.invalidateQueries({ queryKey: ['usage'] });
    });
    source.addEventListener('key.changed', () => {
      void queryClient.invalidateQueries({ queryKey: ['keys'] });
    });
    return () => source.close();
  }, [navigate, queryClient]);

  useEffect(() => {
    if (location.pathname === '/queue') setNotice('');
  }, [location.pathname]);

  const pending = useMemo(() => {
    const rows = pendingQuery.data?.approvals ?? [];
    return app ? rows.filter((row) => row.app === app) : rows;
  }, [app, pendingQuery.data?.approvals]);

  const waiting = useMemo(
    () => (app || !switchyard.data?.enabled ? [] : switchyard.data.waiting),
    [app, switchyard.data],
  );
  const recentRuns = useMemo(
    () => (switchyard.data?.enabled ? switchyard.data.recent : []),
    [switchyard.data],
  );

  const value = useMemo<DashboardValue>(
    () => ({
      app,
      setApp,
      apps: apps.data?.apps ?? [],
      live,
      pending,
      waiting,
      recentRuns,
      recent: recentQuery.data?.entries ?? [],
      announcement,
      port: status.data?.port ?? 8787,
      notice,
      dismissNotice,
    }),
    [
      announcement,
      app,
      apps.data?.apps,
      dismissNotice,
      live,
      notice,
      pending,
      recentQuery.data?.entries,
      recentRuns,
      status.data?.port,
      waiting,
    ],
  );

  return (
    <DashboardContext.Provider value={value}>
      {children}
      <div className="sr-only" role="status" aria-live="polite">
        {announcement}
      </div>
    </DashboardContext.Provider>
  );
}
