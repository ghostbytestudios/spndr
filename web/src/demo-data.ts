import { switchyardDemo } from './switchyard/demo';

export { demoRunEvents } from './switchyard/demo';

interface DemoApproval {
  id: string;
  app: string;
  provider: string;
  model: string;
  estimateUsd: number;
  status: string;
  createdAt: string;
  expiresAt: string;
  known?: boolean;
}

interface DemoEntry {
  id: string;
  createdAt: string;
  app: string;
  provider: string;
  model: string;
  inputTokens: number;
  outputTokens: number;
  costMicros: number;
  costUsd: number;
  costSource: string;
  status: string;
  httpStatus: number;
  requestId: string;
  known?: boolean;
}

function seedApprovals(): DemoApproval[] {
  return [
    {
      id: 'demo-approval',
      app: 'cursor',
      provider: 'openai',
      model: 'gpt-4o-mini',
      estimateUsd: 0.42,
      status: 'pending',
      createdAt: '2026-11-30T12:00:00.000Z',
      expiresAt: '2026-11-30T12:02:00.000Z',
    },
    {
      id: 'demo-approval-2',
      app: 'scripts',
      provider: 'anthropic',
      model: 'claude-3-5-haiku',
      estimateUsd: 0.18,
      status: 'pending',
      known: false,
      createdAt: '2026-11-30T12:04:00.000Z',
      expiresAt: '2026-11-30T12:06:00.000Z',
    },
  ];
}

const entries: DemoEntry[] = [
  entry('demo-1', '2026-11-30T15:04:00.000Z', 'cursor', 'openai', 'gpt-4o-mini', 120, 40, 0.018),
  entry('demo-2', '2026-11-30T14:40:00.000Z', 'scripts', 'openai', 'gpt-4o-mini', 80, 20, 0.006),
  entry(
    'demo-3',
    '2026-11-30T13:12:00.000Z',
    'cursor',
    'openrouter',
    'openai/gpt-4o-mini',
    200,
    90,
    0.031,
  ),
  entry(
    'demo-4',
    '2026-11-29T18:02:00.000Z',
    'cursor',
    'anthropic',
    'claude-3-5-haiku',
    60,
    30,
    0.011,
  ),
  {
    ...entry(
      'demo-5',
      '2026-11-30T15:10:00.000Z',
      'cursor',
      'openai',
      'gpt-unlisted',
      10,
      4,
      0.0042,
    ),
    status: 'error',
    httpStatus: 499,
    costSource: 'estimate',
    known: false,
  },
];

let approvals = seedApprovals();

export function resetDemoData(): void {
  approvals = seedApprovals();
}

function entry(
  id: string,
  createdAt: string,
  app: string,
  provider: string,
  model: string,
  inputTokens: number,
  outputTokens: number,
  costUsd: number,
): DemoEntry {
  return {
    id,
    createdAt,
    app,
    provider,
    model,
    inputTokens,
    outputTokens,
    costMicros: Math.round(costUsd * 1_000_000),
    costUsd,
    costSource: 'usage',
    status: 'ok',
    httpStatus: 200,
    requestId: id,
  };
}

function appGroupsForDays(days: readonly { costMicros: number }[]): {
  bucket: string;
  requests: number;
  inputTokens: number;
  outputTokens: number;
  costMicros: number;
}[] {
  const total = days.reduce((sum, day) => sum + day.costMicros, 0);
  const cursor = Math.round((total * 980_000) / 1_240_000);
  const scripts = total - cursor;
  return [
    { bucket: 'cursor', requests: 0, inputTokens: 0, outputTokens: 0, costMicros: cursor },
    { bucket: 'scripts', requests: 0, inputTokens: 0, outputTokens: 0, costMicros: scripts },
  ].filter((group) => group.costMicros > 0);
}

function query(path: string): URLSearchParams {
  const index = path.indexOf('?');
  return new URLSearchParams(index === -1 ? '' : path.slice(index + 1));
}

const ANCHOR_DAY = '2026-11-30';
const DAY_MS = 86_400_000;
const dated = /^\d{4}-\d{2}-\d{2}(T[\d:.]+Z)?$/;

let offsetDays = daysFromAnchor(new Date());

function daysFromAnchor(now: Date): number {
  const day = Date.parse(`${now.toISOString().slice(0, 10)}T00:00:00.000Z`);
  return Math.round((day - Date.parse(`${ANCHOR_DAY}T00:00:00.000Z`)) / DAY_MS);
}

export function setDemoClock(now: Date): void {
  offsetDays = daysFromAnchor(now);
}

function shiftDate(value: string, days: number): string {
  if (!dated.test(value)) return value;
  const moved = new Date(Date.parse(value) + days * DAY_MS).toISOString();
  return value.length === 10 ? moved.slice(0, 10) : moved;
}

function shiftDates(value: unknown, days: number): unknown {
  if (typeof value === 'string') return shiftDate(value, days);
  if (Array.isArray(value)) return value.map((item) => shiftDates(item, days));
  if (value && typeof value === 'object') {
    return Object.fromEntries(
      Object.entries(value).map(([key, item]) => [key, shiftDates(item, days)]),
    );
  }
  return value;
}

export function demoResponse(path: string, method: string, body?: unknown): unknown {
  if (path.startsWith('/api/v1/switchyard')) {
    return switchyardDemo(path, method, (body ?? {}) as Record<string, unknown>);
  }
  const moved = path.replace(/(since|until)=([^&]+)/g, (_, key: string, value: string) => {
    const date = shiftDate(decodeURIComponent(value), -offsetDays);
    return `${key}=${encodeURIComponent(date)}`;
  });
  return shiftDates(spndrResponse(moved, method), offsetDays);
}

function spndrResponse(path: string, method: string): unknown {
  const params = query(path);
  const app = params.get('app') ?? '';
  if (path.startsWith('/api/v1/session') && method === 'GET') {
    return { ok: true, csrfToken: 'demo-csrf' };
  }
  if (path.startsWith('/api/v1/status') || path.startsWith('/api/v1/health')) {
    return {
      ok: true,
      service: 'spndr',
      version: '2.0.0',
      apiVersion: 1,
      pricingVersion: 2,
      port: 8787,
      uptimeSeconds: 3600,
    };
  }
  if (path.startsWith('/api/v1/pricing')) {
    return { ok: true, version: 2, updated: '2026-11-30', source: 'demo' };
  }
  if (path.startsWith('/api/v1/providers/custom') && method === 'GET') {
    return { ok: true, custom: null };
  }
  if (path.startsWith('/api/v1/keys') && method === 'GET') {
    return {
      ok: true,
      keys: [
        { provider: 'openai', label: 'OpenAI', required: true, set: true, configured: true },
        { provider: 'anthropic', label: 'Anthropic', required: true, set: false, configured: true },
        {
          provider: 'openrouter',
          label: 'OpenRouter',
          required: true,
          set: true,
          configured: true,
        },
        { provider: 'ollama', label: 'Ollama', required: false, set: false, configured: true },
        {
          provider: 'gemini',
          label: 'Google Gemini',
          required: true,
          set: false,
          configured: true,
        },
        { provider: 'groq', label: 'Groq', required: true, set: false, configured: true },
        { provider: 'mistral', label: 'Mistral', required: true, set: false, configured: true },
        {
          provider: 'together',
          label: 'Together AI',
          required: true,
          set: false,
          configured: true,
        },
        { provider: 'deepseek', label: 'DeepSeek', required: true, set: false, configured: true },
        { provider: 'xai', label: 'xAI', required: true, set: false, configured: true },
        { provider: 'custom', label: 'Custom', required: false, set: false, configured: false },
      ],
    };
  }
  if (path.startsWith('/api/v1/apps') && method === 'GET') {
    const apps = [
      {
        name: 'cursor',
        tokenHint: 'spndr_····demo',
        dailyUsd: 5,
        monthlyUsd: 40,
        createdAt: '2026-11-01T00:00:00.000Z',
      },
      {
        name: 'scripts',
        tokenHint: 'spndr_····demo',
        dailyUsd: 1,
        monthlyUsd: null,
        createdAt: '2026-11-12T00:00:00.000Z',
      },
    ];
    apps.push({
      name: 'switchyard',
      tokenHint: 'spndr_····demo',
      dailyUsd: 2,
      monthlyUsd: 20,
      createdAt: '2026-11-20T00:00:00.000Z',
    });
    return { ok: true, apps: app ? apps.filter((item) => item.name === app) : apps };
  }
  const approvalWrite = /^\/api\/v1\/approvals\/([^/?]+)/.exec(path);
  if (approvalWrite && method === 'POST') {
    const id = decodeURIComponent(approvalWrite[1] ?? '');
    approvals = approvals.filter((row) => row.id !== id);
    return { ok: true, id };
  }
  if (path.startsWith('/api/v1/approvals') && method === 'GET') {
    const status = params.get('status');
    const rows = approvals.filter(
      (row) => (!status || row.status === status) && (!app || row.app === app),
    );
    return { ok: true, approvals: rows };
  }
  if (path.startsWith('/api/v1/usage')) {
    const byDay = path.includes('by=day');
    const since = params.get('since') ?? '';
    const sinceDay = since.slice(0, 10);
    const days = [
      {
        bucket: '2026-11-26',
        requests: 4,
        inputTokens: 800,
        outputTokens: 300,
        costMicros: 120000,
      },
      {
        bucket: '2026-11-27',
        requests: 9,
        inputTokens: 2100,
        outputTokens: 900,
        costMicros: 340000,
      },
      {
        bucket: '2026-11-28',
        requests: 6,
        inputTokens: 1500,
        outputTokens: 400,
        costMicros: 210000,
      },
      {
        bucket: '2026-11-29',
        requests: 11,
        inputTokens: 3200,
        outputTokens: 1100,
        costMicros: 480000,
      },
      { bucket: '2026-11-30', requests: 3, inputTokens: 600, outputTokens: 200, costMicros: 90000 },
    ].filter((group) => !sinceDay || group.bucket >= sinceDay);
    const byApp = since
      ? appGroupsForDays(days)
      : [
          {
            bucket: 'cursor',
            requests: 28,
            inputTokens: 7000,
            outputTokens: 2500,
            costMicros: 980000,
          },
          {
            bucket: 'scripts',
            requests: 5,
            inputTokens: 1200,
            outputTokens: 400,
            costMicros: 260000,
          },
        ];
    const scale = !byDay || !app ? 1 : app === 'scripts' ? 0.25 : 0.75;
    const groups = (byDay ? days : byApp)
      .filter((group) => !app || byDay || group.bucket === app)
      .map((group) => ({ ...group, costMicros: Math.round(group.costMicros * scale) }));
    return { ok: true, by: byDay ? 'day' : 'app', groups };
  }
  if (path.startsWith('/api/v1/log')) {
    const provider = params.get('provider');
    const status = params.get('status');
    const since = params.get('since') ?? '';
    const rows = entries.filter(
      (row) =>
        (!app || row.app === app) &&
        (!provider || row.provider === provider) &&
        (!status || row.status === status) &&
        (!since || row.createdAt >= since),
    );
    return { ok: true, entries: rows };
  }
  return { ok: true };
}
