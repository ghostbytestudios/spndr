import type { RunStatus } from './shared';
import type { RunSummary, RunTrigger } from './types';

export const statusLabel: Record<RunStatus, string> = {
  queued: 'Queued',
  running: 'Running',
  waiting: 'Waiting for approval',
  succeeded: 'Succeeded',
  failed: 'Failed',
  cancelled: 'Cancelled',
};

export const triggerLabel: Record<RunTrigger, string> = {
  manual: 'Started by hand',
  schedule: 'Started by the schedule',
  webhook: 'Started by a webhook',
  api: 'Started through the API',
};

export function isActive(status: RunStatus): boolean {
  return status === 'queued' || status === 'running' || status === 'waiting';
}

export function formatMicros(micros: number): string {
  return `$${(micros / 1_000_000).toFixed(4)}`;
}

export function formatMoment(
  iso: string | null | undefined,
  locales?: Intl.LocalesArgument,
): string {
  if (!iso) return '';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return new Intl.DateTimeFormat(locales, {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  }).format(date);
}

export function formatDuration(run: Pick<RunSummary, 'startedAt' | 'finishedAt'>): string {
  if (!run.startedAt || !run.finishedAt) return '';
  const ms = Date.parse(run.finishedAt) - Date.parse(run.startedAt);
  if (!Number.isFinite(ms) || ms < 0) return '';
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  const minutes = Math.floor(ms / 60_000);
  if (minutes < 60) return `${minutes}m ${Math.round((ms % 60_000) / 1000)}s`;
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

const actionLabel: Record<string, string> = {
  'api_key.created': 'API key made',
  'api_key.deleted': 'API key deleted',
  'approval.approved': 'Step approved',
  'approval.rejected': 'Step rejected',
  'connection.added': 'Connection added',
  'connection.changed': 'Connection changed',
  'connection.deleted': 'Connection deleted',
  'custom_tool.saved': 'Custom tool saved',
  'custom_tool.deleted': 'Custom tool deleted',
  'mcp_server.saved': 'MCP server saved',
  'mcp_server.deleted': 'MCP server deleted',
  'run.started': 'Run started',
  'run.cancelled': 'Run stopped',
  'run.deleted': 'Run deleted',
  'schedule.failed': 'Scheduled start failed',
  'settings.changed': 'Settings changed',
  'variable.set': 'Variable set',
  'variable.deleted': 'Variable deleted',
  'webhook.created': 'Webhook added',
  'webhook.changed': 'Webhook changed',
  'webhook.removed': 'Webhook deleted',
  'workflow.created': 'Workflow created',
  'workflow.version_saved': 'Workflow version saved',
  'workflow.renamed': 'Workflow details changed',
  'workflow.app_changed': 'Workflow app changed',
  'workflow.deleted': 'Workflow deleted',
};

export function activityLabel(action: string): string {
  const known = actionLabel[action];
  if (known) return known;
  const words = action.replace(/[._-]+/g, ' ').trim();
  return words ? words[0]!.toUpperCase() + words.slice(1) : action;
}

export function outputText(value: unknown): string {
  if (value === undefined || value === null) return '';
  return typeof value === 'string' ? value : JSON.stringify(value, null, 2);
}
