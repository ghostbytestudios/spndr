import type { RunStatus, WorkflowGraph } from './shared';

export type RunTrigger = 'manual' | 'schedule' | 'webhook' | 'api';

export interface RunSummary {
  id: string;
  workflowId: string;
  workflowName: string;
  status: RunStatus;
  trigger: RunTrigger;
  tokens: number;
  costMicros: number;
  createdAt: string;
  startedAt: string | null;
  finishedAt: string | null;
}

export interface WaitingApproval {
  runId: string;
  workflowId: string;
  workflowName: string;
  nodeId: string;
  name: string;
  message: string;
  since: string;
  costMicros: number;
  text: string | null;
}

export interface RunDecision {
  nodeId: string;
  decision: 'approved' | 'rejected';
  comment: string | null;
  createdAt: string;
}

export interface RunDetail extends RunSummary {
  version: number;
  graph: WorkflowGraph;
  input: Record<string, unknown>;
  output: unknown;
  error: string | null;
  seed: number;
  approvals: WaitingApproval[];
  decisions: RunDecision[];
}

export interface Workflow {
  id: string;
  name: string;
  description: string;
  app: string;
  example: boolean;
  version: number;
  createdAt: string;
  updatedAt: string;
  lastRun: RunSummary | null;
  nextRunAt: string | null;
  scheduled: boolean;
  webhook: boolean;
}

export interface WorkflowDetail extends Workflow {
  graph: WorkflowGraph;
  sampleInput: { text: string } | null;
}

export interface SwitchyardSummary {
  enabled: boolean;
  engine: { ok: boolean; version: string | null; message: string | null };
  counts: { workflows: number; running: number; waiting: number };
  waiting: WaitingApproval[];
  recent: RunSummary[];
}

export interface CodeLanguageStatus {
  id: 'python' | 'javascript' | 'typescript';
  ok: boolean;
  message: string | null;
}

export interface SwitchyardSettings {
  enabled: boolean;
  codeNodes: boolean;
  privateHosts: boolean;
  retentionDays: number;
  languages: CodeLanguageStatus[];
}

export interface ModelChoice {
  provider: string;
  label: string;
  ready: boolean;
  reason: string | null;
  defaultModel: string;
  modelHint: string;
  models: string[];
}

export interface TemplateInfo {
  slug: string;
  name: string;
  description: string;
  nodes: number;
}

export interface Variable {
  id: string;
  name: string;
  value: string;
  description: string;
  updatedAt: string;
}

export type ConnectionKind = 'bearer' | 'header' | 'basic' | 'query';

export interface Connection {
  id: string;
  name: string;
  kind: ConnectionKind;
  host: string;
  param: string | null;
  hint: string;
  createdAt: string;
  usedBy: number;
}

export interface CustomTool {
  id: string;
  name: string;
  description: string;
  method: string;
  url: string;
  parameters: Record<string, unknown>;
  headers: Record<string, string>;
  body: string;
  connectionId: string | null;
}

export interface BuiltinTool {
  name: string;
  description: string;
  example: boolean;
}

export interface McpServer {
  id: string;
  name: string;
  url: string;
  connectionId: string | null;
  status: 'ok' | 'error' | 'pending';
  error: string | null;
  tools: { name: string; description: string }[];
  syncedAt: string | null;
}

export interface ApiKey {
  id: string;
  name: string;
  hint: string;
  createdAt: string;
  lastUsedAt: string | null;
}

export type WebhookScheme = 'hmac-sha256' | 'stripe' | 'standard';

export interface Webhook {
  workflowId: string;
  workflowName: string;
  scheme: WebhookScheme;
  header?: string | null;
  hint: string;
  path: string;
  lastReceivedAt: string | null;
}

export interface ActivityEntry {
  id: string | number;
  action: string;
  target: string | null;
  data: Record<string, unknown> | null;
  via: string | null;
  createdAt: string;
}

export interface VersionInfo {
  version: number;
  createdAt: string;
  nodes: number;
}
