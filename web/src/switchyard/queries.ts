import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useCallback, useState } from 'react';
import { api } from '../api';
import type {
  ActivityEntry,
  ApiKey,
  BuiltinTool,
  Connection,
  CustomTool,
  McpServer,
  ModelChoice,
  RunDetail,
  RunSummary,
  SwitchyardSettings,
  SwitchyardSummary,
  TemplateInfo,
  Variable,
  Webhook,
  Workflow,
  WorkflowDetail,
} from './types';

export const BASE = '/api/v1/switchyard';

const demo = import.meta.env.VITE_SPNDR_DEMO === 'true';

export function runsPath(options: { status?: string; workflow?: string; limit?: number }): string {
  const params = new URLSearchParams({ limit: String(options.limit ?? 100) });
  if (options.status) params.set('status', options.status);
  if (options.workflow) params.set('workflow', options.workflow);
  return `${BASE}/runs?${params}`;
}

export function send<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  return api<T>(`${BASE}${path}`, {
    method,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

export function useSwitchyardSummary() {
  return useQuery({
    queryKey: ['sy', 'summary'],
    queryFn: () => api<SwitchyardSummary>(`${BASE}/summary`),
    refetchInterval: demo ? false : 15_000,
  });
}

export function useSwitchyardSettings() {
  return useQuery({
    queryKey: ['sy', 'settings'],
    queryFn: () => api<SwitchyardSettings>(`${BASE}/settings`),
  });
}

export function useModels() {
  return useQuery({
    queryKey: ['sy', 'models'],
    queryFn: () => api<{ models: ModelChoice[] }>(`${BASE}/models`),
  });
}

export function useTemplates() {
  return useQuery({
    queryKey: ['sy', 'templates'],
    queryFn: () => api<{ templates: TemplateInfo[] }>(`${BASE}/templates`),
    staleTime: Infinity,
  });
}

export function useWorkflows() {
  return useQuery({
    queryKey: ['sy', 'workflows'],
    queryFn: () => api<{ workflows: Workflow[] }>(`${BASE}/workflows`),
  });
}

export function useWorkflow(id: string | null) {
  return useQuery({
    queryKey: ['sy', 'workflow', id],
    queryFn: () => api<{ workflow: WorkflowDetail }>(`${BASE}/workflows/${id}`),
    enabled: id !== null,
  });
}

export function useRuns(options: { status?: string; workflow?: string; limit?: number }) {
  const path = runsPath(options);
  return useQuery({
    queryKey: ['sy', 'runs', path],
    queryFn: () => api<{ runs: RunSummary[] }>(path),
  });
}

export function useRunDetail(id: string | null) {
  return useQuery({
    queryKey: ['sy', 'run', id],
    queryFn: () => api<{ run: RunDetail }>(`${BASE}/runs/${id}`),
    enabled: id !== null,
  });
}

export function useVariables() {
  return useQuery({
    queryKey: ['sy', 'variables'],
    queryFn: () => api<{ variables: Variable[] }>(`${BASE}/variables`),
  });
}

export function useConnections() {
  return useQuery({
    queryKey: ['sy', 'connections'],
    queryFn: () => api<{ connections: Connection[] }>(`${BASE}/connections`),
  });
}

export function useTools() {
  return useQuery({
    queryKey: ['sy', 'tools'],
    queryFn: () => api<{ builtin: BuiltinTool[]; tools: CustomTool[] }>(`${BASE}/tools`),
  });
}

export function useMcpServers() {
  return useQuery({
    queryKey: ['sy', 'mcp'],
    queryFn: () => api<{ servers: McpServer[] }>(`${BASE}/mcp`),
    refetchInterval: (query) =>
      query.state.data?.servers.some((server) => server.status === 'pending') ? 2000 : false,
  });
}

export function useApiKeys() {
  return useQuery({
    queryKey: ['sy', 'api-keys'],
    queryFn: () => api<{ keys: ApiKey[] }>(`${BASE}/api-keys`),
  });
}

export function useWebhooks() {
  return useQuery({
    queryKey: ['sy', 'webhooks'],
    queryFn: () => api<{ webhooks: Webhook[] }>(`${BASE}/webhooks`),
  });
}

export function useActivity() {
  return useQuery({
    queryKey: ['sy', 'activity'],
    queryFn: () => api<{ entries: ActivityEntry[] }>(`${BASE}/activity?limit=100`),
  });
}

export interface Action {
  busy: boolean;
  error: string;
  clear: () => void;
  run: <T>(work: () => Promise<T>) => Promise<T | undefined>;
}

export function useAction(): Action {
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const clear = useCallback(() => setError(''), []);
  const run = useCallback(
    async <T>(work: () => Promise<T>): Promise<T | undefined> => {
      setBusy(true);
      setError('');
      try {
        const result = await work();
        await queryClient.invalidateQueries({ queryKey: ['sy'] });
        return result;
      } catch (caught) {
        setError(
          caught instanceof Error ? caught.message : 'The request did not complete. Try again.',
        );
        return undefined;
      } finally {
        setBusy(false);
      }
    },
    [queryClient],
  );
  return { busy, error, clear, run };
}
