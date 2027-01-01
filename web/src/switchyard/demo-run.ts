import type { RunEventBody, StoredRunEvent, WorkflowGraph, WorkflowNode } from './shared';

export interface ScriptText {
  text?: string;
  output?: unknown;
}

const fallbackText: Partial<Record<WorkflowNode['type'], string>> = {
  agent: 'This is a sample answer. The demo does not call a model.',
  tool: 'A sample result of the tool.',
  http: 'A sample reply of the API.',
  subworkflow: 'The sample output of the workflow.',
};

const speed: Partial<Record<WorkflowNode['type'], number>> = {
  agent: 1500,
  model_router: 700,
  http: 450,
  tool: 320,
  code: 260,
  subworkflow: 900,
};

const tokenUse: Partial<Record<WorkflowNode['type'], number>> = { agent: 640, model_router: 180 };

export const MICROS_PER_TOKEN = 9;

function order(graph: WorkflowGraph): WorkflowNode[] {
  const edges = graph.edges.filter((edge) => !edge.loop);
  const left = new Map(graph.nodes.map((node) => [node.id, 0]));
  for (const edge of edges) left.set(edge.target, (left.get(edge.target) ?? 0) + 1);
  const ready = graph.nodes.filter((node) => node.type !== 'note' && left.get(node.id) === 0);
  const sorted: WorkflowNode[] = [];
  while (ready.length > 0) {
    const node = ready.shift()!;
    sorted.push(node);
    for (const edge of edges) {
      if (edge.source !== node.id) continue;
      const count = (left.get(edge.target) ?? 1) - 1;
      left.set(edge.target, count);
      const target = graph.nodes.find((item) => item.id === edge.target);
      if (count === 0 && target) ready.push(target);
    }
  }
  return sorted;
}

function routeOf(node: WorkflowNode): string | undefined {
  if (node.type === 'router' || node.type === 'model_router') return node.config.routes[0]?.route;
  if (node.type === 'foreach' || node.type === 'loop') return 'done';
  return undefined;
}

export interface DemoScript {
  events: StoredRunEvent[];
  status: 'succeeded' | 'failed' | 'waiting';
  tokens: number;
  output?: unknown;
  error?: string;
  waitingNode?: string;
}

export function scriptRun(
  graph: WorkflowGraph,
  options: {
    texts?: Record<string, ScriptText>;
    decisions?: Record<string, 'approved' | 'rejected'>;
    failAt?: { nodeId: string; error: string };
  } = {},
): DemoScript {
  const events: StoredRunEvent[] = [];
  let clock = 0;
  let tokens = 0;
  let last: unknown;
  const add = (body: RunEventBody) =>
    events.push({ ...body, t: clock, id: events.length + 1, seq: events.length + 1 });
  const finish = (
    status: DemoScript['status'],
    extra: Pick<DemoScript, 'output' | 'error' | 'waitingNode'> = {},
  ): DemoScript => {
    add({
      type: 'run.completed',
      status,
      tokens,
      costMicros: tokens * MICROS_PER_TOKEN,
      ...(extra.output === undefined ? {} : { output: extra.output }),
      ...(extra.error === undefined ? {} : { error: extra.error }),
    });
    return { events, status, tokens, ...extra };
  };

  const done = new Set<string>();
  const routes = new Map<string, string | undefined>();
  add({ type: 'run.started', resumed: false });
  for (const node of order(graph)) {
    const incoming = graph.edges.filter((edge) => edge.target === node.id && !edge.loop);
    const open = incoming.some((edge) => {
      if (!done.has(edge.source) || edge.when === 'error') return false;
      if (edge.when) return options.decisions?.[edge.source] === edge.when;
      return edge.route === undefined || routes.get(edge.source) === edge.route;
    });
    if (incoming.length > 0 && !open) {
      add({ type: 'node.skipped', nodeId: node.id, reason: 'This path was not taken.' });
      continue;
    }
    add({ type: 'node.started', nodeId: node.id, attempt: 1 });
    if (node.type === 'approval' && !options.decisions?.[node.id]) {
      clock += 40;
      add({ type: 'node.waiting', nodeId: node.id, message: node.config.message });
      return finish('waiting', { waitingNode: node.id });
    }
    if (options.failAt?.nodeId === node.id) {
      clock += 600;
      add({ type: 'node.failed', nodeId: node.id, error: options.failAt.error });
      return finish('failed', { error: options.failAt.error });
    }
    const length = speed[node.type] ?? 20;
    const given = options.texts?.[node.id];
    const text = given?.text ?? (node.type === 'agent' ? fallbackText.agent : undefined);
    if (text && node.type === 'agent') {
      const words = text.split(/(?<=\s)/);
      const size = Math.max(1, Math.ceil(words.length / 12));
      for (let at = 0; at < words.length; at += size) {
        clock += length / 12;
        add({ type: 'node.token', nodeId: node.id, text: words.slice(at, at + size).join('') });
      }
    } else {
      clock += length;
    }
    tokens += tokenUse[node.type] ?? 0;
    const route = routeOf(node);
    routes.set(node.id, route);
    done.add(node.id);
    const output =
      given?.output ??
      (route !== undefined ? { route } : text !== undefined ? { text } : fallbackText[node.type]);
    add({
      type: 'node.completed',
      nodeId: node.id,
      output: output ?? null,
      tokens,
      ms: Math.round(length),
    });
    if (node.type !== 'approval' && output !== undefined) {
      last = text ?? (typeof output === 'string' ? output : last);
    }
  }
  return finish('succeeded', { output: last ?? 'Done.' });
}
