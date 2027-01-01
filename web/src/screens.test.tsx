import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { prerender } from 'react-dom/static';
import { MemoryRouter } from 'react-router';
import { beforeEach, describe, expect, it } from 'vitest';
import { DashboardProvider } from './dashboard';
import { resetDemoData } from './demo-data';
import { Shell } from './shell';
import { resetSwitchyardDemo, switchyardDemo } from './switchyard/demo';

async function html(client: QueryClient, path: string): Promise<string> {
  const result = await prerender(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <DashboardProvider>
          <Shell />
        </DashboardProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return new Response(result.prelude as unknown as BodyInit).text();
}

async function screen(path: string): Promise<string> {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let text = '';
  for (let round = 0; round < 6; round += 1) {
    text = await html(client, path);
    const waiting = client
      .getQueryCache()
      .getAll()
      .filter((query) => query.state.status === 'pending' && !query.isDisabled());
    const idle = client
      .getQueryCache()
      .getAll()
      .filter(
        (query) =>
          query.state.status === 'pending' &&
          query.options.queryFn &&
          !query.queryKey.includes(null),
      );
    if (waiting.length === 0 && idle.length === 0) break;
    await Promise.all(idle.map((query) => query.fetch().catch(() => undefined)));
  }
  client.clear();
  return text;
}

beforeEach(() => {
  resetDemoData();
  resetSwitchyardDemo();
});

describe('screens', () => {
  it.each([
    ['/', 'Spend recorded'],
    ['/queue', 'Workflows that wait for you'],
    ['/log', 'Apply filters'],
    ['/providers', 'Google Gemini'],
    ['/apps', 'Add an app'],
    ['/switchyard', 'Support reply'],
    ['/switchyard/workflows', 'Use example'],
    ['/switchyard/workflows/demo-workflow-support', 'Run workflow'],
    ['/switchyard/workflows/demo-workflow-example', 'Fault injection'],
    ['/switchyard/runs', 'Waiting for you'],
    ['/switchyard/runs/demo-run-6', 'Started by a webhook'],
    ['/switchyard/connectors', 'billing_api'],
    ['/switchyard/variables', 'company_name'],
    ['/switchyard/api', 'Signed webhooks'],
    ['/switchyard/activity', 'Workflow created'],
  ])('renders %s', async (path, text) => {
    const page = await screen(path);
    expect(page).toContain(text);
    expect(page).toContain('aria-label="Product"');
  });

  it('opens on Spndr and marks the active side of the switch', async () => {
    expect(await screen('/')).toMatch(/aria-current="true"[^>]*>Spndr</);
    expect(await screen('/switchyard/runs')).toMatch(/aria-current="true"[^>]*>Switchyard</);
  });

  it('says that Switchyard is off and hides its waiting steps', async () => {
    switchyardDemo('/api/v1/switchyard/settings', 'PATCH', { enabled: false });
    expect(await screen('/switchyard/runs')).toContain('Switchyard is off.');
    expect(await screen('/queue')).not.toContain('Workflows that wait for you');
  });

  it('offers fault injection only for an example', async () => {
    const page = await screen('/switchyard/workflows/demo-workflow-support');
    expect(page).not.toContain('Fault injection');
  });
});
