import { templates } from './demo-templates';
import { MICROS_PER_TOKEN, scriptRun, type DemoScript, type ScriptText } from './demo-run';
import { graphProblems } from './graph-edit';
import { simulatedModelUse, type StoredRunEvent, type WorkflowGraph } from './shared';
import type {
  ActivityEntry,
  ApiKey,
  Connection,
  CustomTool,
  McpServer,
  RunDecision,
  RunDetail,
  RunSummary,
  SwitchyardSettings,
  Variable,
  WaitingApproval,
  Webhook,
  Workflow,
} from './types';

interface DemoWorkflow {
  id: string;
  name: string;
  description: string;
  app: string;
  example: boolean;
  graph: WorkflowGraph;
  sample: string;
  versions: { version: number; createdAt: string; graph: WorkflowGraph }[];
  createdAt: string;
  texts?: Record<string, ScriptText>;
}

interface DemoRun {
  id: string;
  workflowId: string;
  trigger: RunSummary['trigger'];
  input: Record<string, unknown>;
  createdAt: string;
  finishedAt: string | null;
  graph: WorkflowGraph;
  version: number;
  script: DemoScript;
  decisions: RunDecision[];
  cancelled: boolean;
  live: boolean;
}

export class DemoError extends Error {}

const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();

const retry = { retries: 2, timeoutMs: 20_000, writeState: {} };

const supportGraph: WorkflowGraph = {
  state: { category: null },
  nodes: [
    {
      id: 'ticket',
      name: 'Ticket received',
      type: 'trigger',
      position: { x: 200, y: 0 },
      config: { kind: 'webhook' },
    },
    {
      id: 'topic',
      name: 'Pick a topic',
      type: 'model_router',
      position: { x: 200, y: 110 },
      config: {
        ...retry,
        model: 'openai',
        modelName: 'gpt-4o-mini',
        instructions: '',
        input: '{{ $input.text }}',
        routes: [
          { route: 'billing', description: 'Invoices, refunds and charges' },
          { route: 'technical', description: 'Errors, outages and login problems' },
        ],
        defaultRoute: 'technical',
      },
    },
    {
      id: 'invoice',
      name: 'Look up invoice',
      type: 'http',
      position: { x: 50, y: 230 },
      config: {
        ...retry,
        method: 'GET',
        url: 'https://billing.example.com/invoices?email={{ $input.email }}',
        headers: {},
        body: '',
        connectionId: 'demo-connection-1',
      },
    },
    {
      id: 'articles',
      name: 'Find help articles',
      type: 'tool',
      position: { x: 350, y: 230 },
      config: { ...retry, tool: 'docs.search', args: { query: '{{ $input.text }}' } },
    },
    {
      id: 'writer',
      name: 'Write the reply',
      type: 'agent',
      position: { x: 200, y: 350 },
      config: {
        ...retry,
        persona: 'writer',
        instructions: 'Write a short and friendly reply. Never promise an amount.',
        prompt: 'Ticket: {{ $input.text }}\nInvoice: {{ nodes.invoice.output.body }}',
        tools: [],
        model: 'openrouter',
        fallbacks: [{ model: 'openai', modelName: 'gpt-4o-mini' }],
      },
    },
    {
      id: 'check',
      name: 'Check the reply',
      type: 'approval',
      position: { x: 200, y: 460 },
      config: {
        message: 'Read the draft before it goes to the customer.',
        role: 'approver',
        maxRevisions: 2,
      },
    },
    {
      id: 'send',
      name: 'Send reply',
      type: 'output',
      position: { x: 200, y: 570 },
      config: { template: '{{ nodes.writer.output.text }}' },
    },
  ],
  edges: [
    { id: 'e1', source: 'ticket', target: 'topic' },
    { id: 'e2', source: 'topic', target: 'invoice', route: 'billing' },
    { id: 'e3', source: 'topic', target: 'articles', route: 'technical' },
    { id: 'e4', source: 'invoice', target: 'writer' },
    { id: 'e5', source: 'articles', target: 'writer' },
    { id: 'e6', source: 'writer', target: 'check' },
    { id: 'e7', source: 'check', target: 'send', when: 'approved' },
    { id: 'e8', source: 'check', target: 'writer', when: 'rejected', loop: true },
  ],
};

const digestGraph: WorkflowGraph = {
  state: {},
  nodes: [
    {
      id: 'morning',
      name: 'Weekdays at 08:30',
      type: 'schedule',
      position: { x: 200, y: 0 },
      config: {
        cron: '30 8 * * 1-5',
        timezone: 'America/New_York',
        input: { text: 'Morning digest' },
      },
    },
    {
      id: 'issues',
      name: 'Open issues',
      type: 'http',
      position: { x: 60, y: 110 },
      config: {
        ...retry,
        method: 'GET',
        url: 'https://tracker.example.com/api/issues?state=open',
        headers: {},
        body: '',
      },
    },
    {
      id: 'releases',
      name: 'New releases',
      type: 'tool',
      position: { x: 340, y: 110 },
      config: { ...retry, tool: 'docs.releases', args: {} },
    },
    {
      id: 'digest',
      name: 'Write the digest',
      type: 'agent',
      position: { x: 200, y: 230 },
      config: {
        ...retry,
        persona: 'generic',
        instructions: 'Write five short lines. Start with what needs a person today.',
        prompt: 'Issues: {{ nodes.issues.output.body }}\nReleases: {{ nodes.releases.output }}',
        tools: [],
        model: 'openai',
      },
    },
    {
      id: 'post',
      name: 'Digest',
      type: 'output',
      position: { x: 200, y: 340 },
      config: { template: '{{ nodes.digest.output.text }}' },
    },
  ],
  edges: [
    { id: 'e1', source: 'morning', target: 'issues' },
    { id: 'e2', source: 'morning', target: 'releases' },
    { id: 'e3', source: 'issues', target: 'digest' },
    { id: 'e4', source: 'releases', target: 'digest' },
    { id: 'e5', source: 'digest', target: 'post' },
  ],
};

const supportTexts: Record<string, ScriptText> = {
  invoice: { output: { status: 200, body: { id: 'INV-2291', payments: 2, total: 49 } } },
  writer: {
    text: 'Hi Dana,\n\nYou are right, and I am sorry. Invoice INV-2291 shows two payments for the same month. I have asked our billing team to return the second one. You get an email from them when it is on its way.\n\nIs there anything else that looks wrong on your account?',
  },
};

const digestTexts: Record<string, ScriptText> = {
  issues: { output: { status: 200, body: { open: 14, blocked: 2 } } },
  digest: {
    text: 'Needs a person today: two issues are blocked, both on the sign-in page.\nTwelve more issues are open, and none is older than a week.\nVersion 2.4 of the editor came out last night.\nNo release waits for a review.\nNothing else changed since yesterday.',
  },
};

const exampleTexts: Record<string, ScriptText> = {
  triage: { text: '{"category":"billing","urgency":"normal"}' },
  writer: {
    text: 'Hi Dana, thank you for the message. I can see two payments for INV-2291, and I have passed this to our billing team. They will write to you soon.',
  },
};

let workflows: DemoWorkflow[] = [];
let runs: DemoRun[] = [];
let variables: Variable[] = [];
let connections: Connection[] = [];
let tools: CustomTool[] = [];
let servers: McpServer[] = [];
let apiKeys: ApiKey[] = [];
let webhooks: Webhook[] = [];
let activity: ActivityEntry[] = [];
let settings: SwitchyardSettings;
let counter = 0;
const listeners = new Map<string, Set<() => void>>();

const nextId = (kind: string) => `demo-${kind}-${++counter}`;

function log(action: string, target: string, data: Record<string, unknown> = {}, minutes = 0) {
  activity.unshift({
    id: nextId('activity'),
    action,
    target,
    data,
    via: null,
    createdAt: ago(minutes),
  });
}

function addWorkflow(
  item: Omit<DemoWorkflow, 'versions' | 'createdAt'>,
  minutes = 0,
  versions = 1,
): DemoWorkflow {
  const made: DemoWorkflow = {
    ...item,
    createdAt: ago(minutes),
    versions: Array.from({ length: versions }, (_, index) => ({
      version: index + 1,
      createdAt: ago(minutes - index * Math.min(60, minutes / versions)),
      graph: item.graph,
    })),
  };
  workflows.push(made);
  return made;
}

function addRun(
  workflow: DemoWorkflow,
  minutes: number,
  options: Parameters<typeof scriptRun>[1] & {
    trigger?: RunSummary['trigger'];
    text?: string;
    live?: boolean;
  } = {},
): DemoRun {
  const script = scriptRun(workflow.graph, { texts: workflow.texts, ...options });
  const createdAt = ago(minutes);
  const length = script.events.at(-1)?.t ?? 0;
  const run: DemoRun = {
    id: nextId('run'),
    workflowId: workflow.id,
    trigger: options.trigger ?? 'manual',
    input: { text: options.text ?? workflow.sample },
    createdAt,
    finishedAt:
      script.status === 'waiting' ? null : new Date(Date.parse(createdAt) + length).toISOString(),
    graph: workflow.graph,
    version: workflow.versions.length,
    script,
    decisions: Object.entries(options.decisions ?? {}).map(([nodeId, decision]) => ({
      nodeId,
      decision,
      comment: null,
      createdAt: ago(Math.max(0, minutes - 4)),
    })),
    cancelled: false,
    live: options.live ?? false,
  };
  runs.unshift(run);
  return run;
}

export function resetSwitchyardDemo(): void {
  counter = 0;
  workflows = [];
  runs = [];
  activity = [];
  listeners.clear();
  settings = {
    enabled: true,
    codeNodes: false,
    privateHosts: false,
    retentionDays: 30,
    languages: [
      { id: 'python', ok: true, message: 'Python 3.12' },
      { id: 'javascript', ok: true, message: 'Node.js 22' },
      { id: 'typescript', ok: true, message: 'Node.js 22' },
    ],
  };
  variables = [
    {
      id: 'demo-variable-1',
      name: 'company_name',
      value: 'Northwind Supplies',
      description: 'The name in replies to customers',
      updatedAt: ago(8600),
    },
    {
      id: 'demo-variable-2',
      name: 'reply_language',
      value: 'English',
      description: '',
      updatedAt: ago(8600),
    },
  ];
  connections = [
    {
      id: 'demo-connection-1',
      name: 'billing_api',
      kind: 'bearer',
      host: 'billing.example.com',
      param: null,
      hint: '····7Q2m',
      createdAt: ago(8700),
      usedBy: 1,
    },
    {
      id: 'demo-connection-2',
      name: 'tickets_api',
      kind: 'header',
      host: 'tickets.example.com',
      param: 'X-API-Key',
      hint: '····c41e',
      createdAt: ago(6100),
      usedBy: 0,
    },
  ];
  tools = [
    {
      id: 'demo-tool-1',
      name: 'tickets.create',
      description: 'Create a support ticket with a title and a queue.',
      method: 'POST',
      url: 'https://tickets.example.com/v2/tickets',
      parameters: {
        type: 'object',
        required: ['title'],
        properties: { title: { type: 'string' }, queue: { type: 'string' } },
      },
      headers: {},
      body: '{ "title": "{{ args.title }}", "queue": "{{ args.queue }}" }',
      connectionId: 'demo-connection-2',
    },
  ];
  servers = [
    {
      id: 'demo-mcp-1',
      name: 'docs',
      url: 'https://mcp.example.com/docs',
      connectionId: null,
      status: 'ok',
      error: null,
      tools: [
        { name: 'search', description: 'Search the help articles.' },
        { name: 'releases', description: 'List the releases of the last day.' },
      ],
      syncedAt: ago(240),
    },
  ];
  apiKeys = [
    {
      id: 'demo-key-1',
      name: 'Help desk',
      hint: 'sy_····demo',
      createdAt: ago(7200),
      lastUsedAt: ago(52),
    },
  ];
  const support = addWorkflow(
    {
      id: 'demo-workflow-support',
      name: 'Support reply',
      description: 'Sorts a ticket, looks up the invoice, writes a reply and waits for your check.',
      app: 'switchyard',
      example: false,
      graph: supportGraph,
      sample: 'I was charged twice for invoice INV-2291 this month. Can you help?',
      texts: supportTexts,
    },
    8640,
    4,
  );
  const digest = addWorkflow(
    {
      id: 'demo-workflow-digest',
      name: 'Morning digest',
      description: 'Each weekday at 08:30, sums up open issues and new releases in five lines.',
      app: 'scripts',
      example: false,
      graph: digestGraph,
      sample: 'Morning digest',
      texts: digestTexts,
    },
    7100,
    2,
  );
  const template = templates[0]!;
  const example = addWorkflow(
    {
      id: 'demo-workflow-example',
      name: template.name,
      description: template.description,
      app: 'switchyard',
      example: true,
      graph: template.graph,
      sample: template.sampleInput.text,
      texts: exampleTexts,
    },
    9000,
  );
  webhooks = [
    {
      workflowId: support.id,
      workflowName: support.name,
      scheme: 'standard',
      hint: '····b83k',
      path: `/switchyard/api/v1/hooks/${support.id}`,
      lastReceivedAt: ago(9),
    },
  ];
  addRun(example, 4300, { decisions: { approve: 'approved' } });
  addRun(digest, 1700, { trigger: 'schedule' });
  addRun(support, 410, {
    trigger: 'webhook',
    failAt: { nodeId: 'writer', error: 'The daily cap of the app switchyard stopped this call.' },
  });
  addRun(digest, 260, { trigger: 'schedule' });
  addRun(support, 52, { trigger: 'api', decisions: { check: 'approved' } });
  addRun(support, 9, { trigger: 'webhook' });
  log('workflow.created', support.name, {}, 8640);
  log('connection.added', 'billing_api', { host: 'billing.example.com' }, 8600);
  log('workflow.version_saved', digest.name, { version: 2 }, 7000);
  log('api_key.created', 'Help desk', {}, 7200);
  log('approval.approved', support.name, { step: 'Check the reply' }, 48);
}

function runSummary(run: DemoRun): RunSummary {
  const example = workflows.find((item) => item.id === run.workflowId)?.example;
  const finished = run.live ? null : run.finishedAt;
  return {
    id: run.id,
    workflowId: run.workflowId,
    workflowName: workflows.find((item) => item.id === run.workflowId)?.name ?? 'Workflow',
    status: run.cancelled ? 'cancelled' : run.live ? 'running' : run.script.status,
    trigger: run.trigger,
    tokens: run.script.tokens,
    costMicros: example ? 0 : run.script.tokens * MICROS_PER_TOKEN,
    createdAt: run.createdAt,
    startedAt: run.createdAt,
    finishedAt: finished,
  };
}

function waitingOf(run: DemoRun): WaitingApproval[] {
  const summary = runSummary(run);
  const nodeId = run.script.waitingNode;
  if (summary.status !== 'waiting' || !nodeId) return [];
  const node = run.graph.nodes.find((item) => item.id === nodeId);
  const texts = run.script.events.filter((event) => event.type === 'node.token');
  const last = texts.at(-1);
  return [
    {
      runId: run.id,
      workflowId: run.workflowId,
      workflowName: summary.workflowName,
      nodeId,
      name: node?.name ?? nodeId,
      message: node?.type === 'approval' ? node.config.message : '',
      since: run.createdAt,
      costMicros: summary.costMicros,
      text:
        last?.type === 'node.token'
          ? texts
              .map((event) =>
                event.type === 'node.token' && event.nodeId === last.nodeId ? event.text : '',
              )
              .join('')
          : null,
    },
  ];
}

function runDetail(run: DemoRun): RunDetail {
  return {
    ...runSummary(run),
    version: run.version,
    graph: run.graph,
    input: run.input,
    output: run.live ? null : (run.script.output ?? null),
    error: run.live ? null : (run.script.error ?? null),
    seed: 4812,
    approvals: waitingOf(run),
    decisions: run.decisions,
  };
}

function nextWeekday(hour: number, minute: number): string {
  const date = new Date();
  date.setHours(hour, minute, 0, 0);
  while (date.getTime() <= Date.now() || date.getDay() === 0 || date.getDay() === 6) {
    date.setDate(date.getDate() + 1);
  }
  return date.toISOString();
}

function workflowRow(item: DemoWorkflow): Workflow {
  const last = runs.find((run) => run.workflowId === item.id);
  const scheduled = item.graph.nodes.some((node) => node.type === 'schedule');
  return {
    id: item.id,
    name: item.name,
    description: item.description,
    app: item.app,
    example: item.example,
    version: item.versions.length,
    createdAt: item.createdAt,
    updatedAt: item.versions.at(-1)!.createdAt,
    lastRun: last ? runSummary(last) : null,
    nextRunAt: scheduled ? nextWeekday(8, 30) : null,
    scheduled,
    webhook: webhooks.some((hook) => hook.workflowId === item.id),
  };
}

const workflowDetail = (item: DemoWorkflow) => ({
  ...workflowRow(item),
  graph: item.graph,
  sampleInput: { text: item.sample },
});

const blankGraph: WorkflowGraph = {
  state: {},
  nodes: [
    {
      id: 'start',
      name: 'Start',
      type: 'trigger',
      position: { x: 160, y: 0 },
      config: { kind: 'manual' },
    },
  ],
  edges: [],
};

const providers = [
  ['openai', 'OpenAI', true, 'gpt-4o'],
  ['openrouter', 'OpenRouter', true, 'openai/gpt-4o-mini'],
  ['ollama', 'Ollama', true, 'llama3.3'],
  ['anthropic', 'Anthropic', false, 'claude-sonnet-5-6'],
  ['gemini', 'Google Gemini', false, 'gemini-3.8-flash'],
  ['groq', 'Groq', false, 'openai/gpt-oss-120b'],
  ['mistral', 'Mistral', false, 'mistral-large-4-0'],
  ['together', 'Together AI', false, 'moonshotai/Kimi-K3'],
  ['deepseek', 'DeepSeek', false, 'deepseek-flash'],
  ['xai', 'xAI', false, 'grok-4.7'],
  ['custom', 'Custom', false, 'model-name'],
] as const;

type Body = Record<string, unknown>;

function find<T extends { id: string }>(items: readonly T[], id: string | undefined): T {
  const item = items.find((entry) => entry.id === id);
  if (!item) throw new DemoError('Spndr did not find this item.');
  return item;
}

function emit(runId: string): void {
  for (const listener of listeners.get(runId) ?? []) listener();
}

export function switchyardDemo(path: string, method: string, body: Body = {}): unknown {
  const url = new URL(path, 'http://demo.local');
  const [area = '', id, part, extra] = url.pathname
    .slice('/api/v1/switchyard'.length)
    .split('/')
    .filter(Boolean)
    .map(decodeURIComponent);
  switch (area) {
    case 'summary':
      return {
        enabled: settings.enabled,
        engine: { ok: true, version: '2.0.0', message: null },
        counts: {
          workflows: workflows.length,
          running: runs.filter((run) => run.live).length,
          waiting: runs.flatMap(waitingOf).length,
        },
        waiting: runs.flatMap(waitingOf),
        recent: runs.slice(0, 8).map(runSummary),
      };
    case 'settings':
      if (method === 'PATCH') settings = { ...settings, ...body };
      return settings;
    case 'models':
      return {
        models: providers.map(([provider, label, ready, model]) => ({
          provider,
          label,
          ready,
          reason: ready
            ? null
            : provider === 'custom'
              ? 'The custom provider is not set up.'
              : 'This provider has no key.',
          defaultModel: provider === 'custom' ? '' : model,
          modelHint: model,
          models: [],
        })),
      };
    case 'templates':
      return {
        templates: templates.map(({ slug, name, description, graph }) => ({
          slug,
          name,
          description,
          nodes: graph.nodes.length,
        })),
      };
    case 'workflows':
      return workflowsDemo(method, id, part, extra, body);
    case 'runs':
      return runsDemo(url.searchParams, method, id, part, body);
    case 'variables':
      variables = listDemo(variables, method, id, () => ({
        id: id ?? nextId('variable'),
        name: String(body.name),
        value: String(body.value),
        description: String(body.description ?? ''),
        updatedAt: ago(0),
      }));
      return { variables };
    case 'connections':
      connections = listDemo(connections, method, id, (old) => ({
        createdAt: ago(0),
        usedBy: 0,
        ...old,
        id: id ?? nextId('connection'),
        name: String(body.name),
        kind: body.kind as Connection['kind'],
        host: String(body.host),
        param: body.param ? String(body.param) : null,
        hint: '····demo',
      }));
      return { connections };
    case 'tools':
      tools = listDemo(tools, method, id, () => ({
        ...(body as unknown as CustomTool),
        id: id ?? nextId('tool'),
      }));
      return {
        builtin: [
          { name: 'crm.lookup_customer', description: 'Look up a sample customer.', example: true },
          { name: 'kb.search', description: 'Search the sample help articles.', example: true },
          { name: 'deploys.recent', description: 'List sample deploys.', example: true },
        ],
        tools,
      };
    case 'mcp':
      if (part === 'sync') return { item: find(servers, id) };
      servers = listDemo(servers, method, id, () => ({
        id: nextId('mcp'),
        name: String(body.name),
        url: String(body.url),
        connectionId: body.connectionId ? String(body.connectionId) : null,
        status: 'error' as const,
        error: 'The demo does not connect to servers.',
        tools: [],
        syncedAt: null,
      }));
      return { servers };
    case 'api-keys':
      apiKeys = listDemo(apiKeys, method, id, () => ({
        id: nextId('key'),
        name: String(body.name),
        hint: 'sy_····demo',
        createdAt: ago(0),
        lastUsedAt: null,
      }));
      return method === 'POST'
        ? { item: apiKeys.at(-1), key: 'sy_demo-only-not-a-real-key' }
        : { keys: apiKeys };
    case 'webhooks': {
      if (method === 'GET') return { webhooks };
      webhooks = webhooks.filter((hook) => hook.workflowId !== id);
      if (method === 'DELETE') return { ok: true };
      const workflow = find(workflows, id);
      const item: Webhook = {
        workflowId: workflow.id,
        workflowName: workflow.name,
        scheme: body.scheme as Webhook['scheme'],
        hint: '····demo',
        path: `/switchyard/api/v1/hooks/${workflow.id}`,
        lastReceivedAt: null,
      };
      webhooks.push(item);
      return body.secret ? { item } : { item, secret: 'demo-only-not-a-real-secret' };
    }
    case 'activity':
      return { entries: activity };
    default:
      return { ok: true };
  }
}

function listDemo<T extends { id: string }>(
  items: T[],
  method: string,
  id: string | undefined,
  make: (old?: T) => T,
): T[] {
  if (method === 'POST') return [...items, make()];
  if (method === 'PUT') return items.map((item) => (item.id === id ? make(item) : item));
  if (method === 'DELETE') return items.filter((item) => item.id !== id);
  return items;
}

function workflowsDemo(
  method: string,
  id: string | undefined,
  part: string | undefined,
  extra: string | undefined,
  body: Body,
): unknown {
  if (!id) {
    if (method === 'GET') return { workflows: workflows.map(workflowRow) };
    const template = templates.find((item) => item.slug === body.template);
    const file = body.import as { name?: string; description?: string; graph?: WorkflowGraph };
    const graph = template?.graph ?? file?.graph ?? blankGraph;
    const [problem] = graphProblems(graph);
    if (problem) throw new DemoError(problem);
    const made = addWorkflow({
      id: nextId('workflow'),
      name: template?.name ?? file?.name ?? String(body.name ?? 'New workflow'),
      description: template?.description ?? file?.description ?? '',
      app: 'switchyard',
      example: template !== undefined || graph.nodes.some((node) => simulatedModelUse(node)),
      graph,
      sample: template?.sampleInput.text ?? '',
      texts: exampleTexts,
    });
    log('workflow.created', made.name);
    return { workflow: workflowDetail(made) };
  }
  const item = find(workflows, id);
  if (part === 'duplicate') {
    const copy = addWorkflow({ ...item, id: nextId('workflow'), name: `${item.name} copy` });
    log('workflow.created', copy.name);
    return { workflow: workflowDetail(copy) };
  }
  if (part === 'export') {
    return {
      format: 'switchyard.workflow/v1',
      name: item.name,
      description: item.description,
      graph: item.graph,
    };
  }
  if (part === 'versions') {
    if (extra) return item.versions.find((entry) => String(entry.version) === extra);
    return {
      versions: [...item.versions].reverse().map(({ version, createdAt, graph }) => ({
        version,
        createdAt,
        nodes: graph.nodes.length,
      })),
    };
  }
  if (part === 'runs' && method === 'POST') {
    const input = body.input as { text?: string } | undefined;
    const run = addRun(item, 0, { text: input?.text, live: true });
    log('run.started', item.name);
    return { run: runSummary(run) };
  }
  if (method === 'DELETE') {
    workflows = workflows.filter((entry) => entry !== item);
    runs = runs.filter((run) => run.workflowId !== id);
    log('workflow.deleted', item.name);
    return { ok: true };
  }
  if (method === 'PATCH') {
    Object.assign(item, body);
    return { workflow: workflowDetail(item) };
  }
  if (method === 'PUT') {
    item.graph = body.graph as WorkflowGraph;
    item.versions.push({
      version: item.versions.length + 1,
      createdAt: ago(0),
      graph: item.graph,
    });
    log('workflow.version_saved', item.name, { version: item.versions.length });
    return { workflow: workflowDetail(item), warnings: [] };
  }
  return { workflow: workflowDetail(item) };
}

function runsDemo(
  params: URLSearchParams,
  method: string,
  id: string | undefined,
  part: string | undefined,
  body: Body,
): unknown {
  if (!id) {
    const status = params.get('status');
    const workflow = params.get('workflow');
    return {
      runs: runs
        .map(runSummary)
        .filter(
          (run) => (!status || run.status === status) && (!workflow || run.workflowId === workflow),
        ),
    };
  }
  const run = find(runs, id);
  if (part === 'cancel') {
    run.cancelled = true;
    run.live = false;
    run.finishedAt = ago(0);
    emit(run.id);
  } else if (part === 'approvals') {
    const nodeId = String(body.nodeId);
    const decision = body.decision as 'approved' | 'rejected';
    const before = run.script.events.length;
    run.decisions.push({
      nodeId,
      decision,
      comment: body.comment ? String(body.comment) : null,
      createdAt: ago(0),
    });
    const texts = workflows.find((item) => item.id === run.workflowId)?.texts;
    const next = scriptRun(run.graph, { texts, decisions: { [nodeId]: decision } });
    const from = next.events.findIndex(
      (event) => event.type === 'node.completed' && event.nodeId === nodeId,
    );
    const start = run.script.events.at(-1)?.t ?? 0;
    const offset = start - (next.events[from]?.t ?? 0);
    next.events = [
      ...run.script.events,
      ...next.events
        .slice(from)
        .map((event, index) => ({ ...event, t: event.t + offset, id: before + index + 1 })),
    ];
    run.script = next;
    run.finishedAt = ago(0);
    log(`approval.${decision}`, runSummary(run).workflowName);
    emit(run.id);
  } else if (method === 'DELETE') {
    runs = runs.filter((entry) => entry !== run);
    return { ok: true };
  }
  return { run: runDetail(run) };
}

export function demoRunEvents(
  runId: string,
  dispatch: (events: StoredRunEvent[]) => void,
): () => void {
  let sent = 0;
  const timers = new Set<ReturnType<typeof setTimeout>>();
  const run = runs.find((entry) => entry.id === runId);
  if (!run) return () => undefined;

  function deliver(): void {
    if (!run) return;
    if (run.cancelled) {
      for (const timer of timers) clearTimeout(timer);
      timers.clear();
      return;
    }
    const events = run.script.events.slice(sent);
    sent = run.script.events.length;
    if (!run.live) {
      dispatch(events);
      return;
    }
    for (const event of events) {
      const timer = setTimeout(() => {
        timers.delete(timer);
        if (event.type === 'run.completed') run.live = false;
        dispatch([event]);
      }, event.t);
      timers.add(timer);
    }
  }

  const set = listeners.get(runId) ?? new Set();
  set.add(deliver);
  listeners.set(runId, set);
  deliver();
  return () => {
    set.delete(deliver);
    for (const timer of timers) clearTimeout(timer);
    if (timers.size > 0) run.live = false;
  };
}

resetSwitchyardDemo();
