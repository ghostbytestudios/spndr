import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';
import { replyWorkflow, Spndr } from './spndr.js';

const spndr = new Spndr();
const screens = process.env.SPNDR_SCREENS ?? 'screens';
let page: Page;
const problems: string[] = [];
const held: Promise<unknown>[] = [];

const nav = () => page.getByRole('complementary', { name: 'Sidebar' });
const product = (name: string) =>
  page.getByRole('navigation', { name: 'Product' }).getByRole('link', { name, exact: true });
const title = (name: string | RegExp) => page.getByRole('heading', { level: 1, name });

async function picture(name: string) {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await page.waitForTimeout(400);
  await page.screenshot({ path: join(screens, `${name}.png`), caret: 'hide' });
}

const steps: { name: string; run: () => Promise<void> }[] = [];
const step = (name: string, run: () => Promise<void>) => steps.push({ name, run });

test.beforeAll(async ({ browser }) => {
  await mkdir(screens, { recursive: true });
  await spndr.start();
  await spndr.cli('keys', 'add', 'openai', '--key', 'sk-browser-test-not-real');
  await spndr.cli('keys', 'add', 'anthropic', '--key', 'sk-ant-browser-test-not-real');
  const cursor = await spndr.addApp('cursor');
  const notes = await spndr.addApp('notes-bot');
  const scraper = await spndr.addApp('research-agent');
  await spndr.cli('caps', 'set', 'cursor', '--daily', '5', '--monthly', '60');
  await spndr.cli('caps', 'set', 'notes-bot', '--daily', '0.05');
  await spndr.cli('caps', 'set', 'research-agent', '--daily', '2', '--monthly', '20');
  for (let index = 0; index < 9; index += 1) {
    await spndr.chat(cursor, index % 3 ? 'gpt-4o' : 'gpt-4o-mini', 'Explain this function. '.repeat(40 * (index + 1)));
    await spndr.chat(scraper, 'gpt-4o', 'Summarize this page. '.repeat(30 * (index + 2)));
  }
  await spndr.chat(notes, 'gpt-4o', 'Tidy these notes.', 400);
  await spndr.chat(notes, 'o1-pro', 'Tidy these notes. '.repeat(120), 4000);
  await spndr.cli('approvals', 'set', 'research-agent', '--above', '0.01', '--timeout', '600');
  const context = await browser.newContext({ baseURL: spndr.origin, deviceScaleFactor: 1 });
  page = await context.newPage();
  page.on('pageerror', (error) => problems.push(error.message));
  page.on('console', (message) => {
    if (message.type() === 'error' && !/401|40[0-9] \(/.test(message.text())) problems.push(message.text());
  });
});

test.afterAll(async () => {
  await page?.context().close();
  await spndr.stop();
  await Promise.allSettled(held);
});

step('pairs the browser and opens Spndr first', async () => {
  await page.goto('/ui');
  await expect(title('Pair this browser')).toBeVisible();
  await picture('00-pair');
  await page.getByRole('textbox', { name: 'Pairing code' }).fill(await spndr.pairingCode());
  await page.getByRole('button', { name: 'Pair this browser' }).click();
  await expect(title('Overview')).toBeVisible();
  await expect(product('Spndr')).toHaveAttribute('aria-current', 'true');
  await expect(page.getByRole('meter').first()).toBeVisible();
  await picture('01-spndr-overview');
});

step('shows a held request in the queue', async () => {
  const scraper = await spndr.addApp('deep-research');
  await spndr.cli('approvals', 'set', 'deep-research', '--above', '0.01', '--timeout', '600');
  held.push(spndr.chat(scraper, 'gpt-4o', 'Read these papers.', 6000));
  await nav().getByRole('link', { name: /Queue/ }).click();
  await expect(page.getByRole('button', { name: /^Allow/ }).first()).toBeVisible();
  await picture('02-spndr-queue');
  await page.getByRole('button', { name: /^Allow/ }).first().click();
  await expect(page.getByRole('button', { name: /^Allow/ })).toHaveCount(0);
});

step('keeps every Spndr screen', async () => {
  for (const [link, heading, file] of [
    [/Apps/, /Apps/, '03-spndr-apps'],
    [/Providers/, /Providers/, '04-spndr-providers'],
    [/Audit log/, /Audit log/, '05-spndr-log'],
  ] as const) {
    await nav().getByRole('link', { name: link }).click();
    await expect(title(heading)).toBeVisible();
    await picture(file);
  }
});

step('creates a workflow on the canvas', async () => {
  await product('Switchyard').click();
  await expect(title('Workflows')).toBeVisible();
  await spndr.api('POST', '/switchyard/workflows', { import: replyWorkflow });
  await page.getByRole('button', { name: 'Use the example Support ticket triage' }).click();
  await expect(page.getByRole('region', { name: 'Workflow graph' })).toBeVisible();
  await page.getByRole('button', { name: 'Run workflow' }).click();
  await expect(page.getByRole('button', { name: 'Approve' })).toBeVisible({ timeout: 40_000 });
  await picture('12-switchyard-example-run');
  await page.getByRole('button', { name: 'Approve' }).click();
  await expect(page.getByText('Final output')).toBeVisible({ timeout: 30_000 });

  await nav().getByRole('link', { name: /Workflows/ }).click();
  await page.getByRole('button', { name: 'New workflow' }).click();
  await page.getByLabel('Name', { exact: true }).fill('Short summary');
  await page.getByRole('button', { name: 'Create workflow' }).click();
  await expect(page.getByRole('region', { name: 'Workflow graph' })).toBeVisible();
  if (!(await page.getByPlaceholder(/search/i).nth(1).isVisible())) {
    await page.getByRole('button', { name: 'Add node' }).click();
  }
  await picture('11-switchyard-palette');
});

step('runs a workflow through the spend caps', async () => {
  await nav().getByRole('link', { name: /Workflows/ }).click();
  await page.getByRole('link', { name: 'Customer reply', exact: true }).click();
  await expect(page.getByRole('region', { name: 'Workflow graph' })).toBeVisible();
  await page.getByText('Write a reply', { exact: true }).first().click();
  await expect(page.getByRole('tab', { name: 'Node settings' })).toHaveAttribute('aria-selected', 'true');
  await picture('10-switchyard-builder');
  await page.getByLabel('Test input').fill('I was charged twice for invoice INV-2291. Can you refund one?');
  await page.getByRole('button', { name: 'Run workflow' }).click();
  await expect(page.getByRole('button', { name: 'Approve' })).toBeVisible({ timeout: 30_000 });
  await picture('13-switchyard-waiting');

  await product('Spndr').click();
  await nav().getByRole('link', { name: /Queue/ }).click();
  await expect(page.getByText('Is this reply good to send?')).toBeVisible();
  await picture('14-spndr-queue-with-workflow');
  await page.getByRole('button', { name: /^Approve/ }).first().click();
  await expect(page.getByText('Is this reply good to send?')).toHaveCount(0);

  await nav().getByRole('link', { name: /Audit log/ }).click();
  await expect(page.getByText('switchyard').first()).toBeVisible();

  await product('Switchyard').click();
  await nav().getByRole('link', { name: /^Runs/ }).click();
  await expect(title('Runs')).toBeVisible();
  await expect(page.getByText('Customer reply').first()).toBeVisible();
  await picture('15-switchyard-runs');
});

step('opens every Switchyard screen', async () => {
  await spndr.api('POST', '/switchyard/variables', { name: 'support_name', value: 'The support team' });
  await spndr.api('POST', '/switchyard/api-keys', { name: 'Website' });
  await spndr.api('POST', '/switchyard/connections', { name: 'help_desk', kind: 'bearer', host: 'api.example.com', secret: 'not-a-real-secret' });
  await nav().getByRole('link', { name: /Workflows/ }).click();
  await expect(title('Workflows')).toBeVisible();
  await picture('09-switchyard-workflows');
  for (const [link, file] of [
    [/Connectors/, '16-switchyard-connectors'],
    [/Variables/, '17-switchyard-variables'],
    [/API/, '18-switchyard-api'],
    [/Activity/, '19-switchyard-activity'],
  ] as const) {
    await nav().getByRole('link', { name: link }).click();
    await page.waitForLoadState('networkidle', { timeout: 1500 }).catch(() => undefined);
    await picture(file);
  }
});

step('turns Switchyard off and on in the settings', async () => {
  await page.goto('/ui/settings');
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('tab', { name: 'Switchyard' }).or(dialog.getByRole('button', { name: 'Switchyard', exact: true })).first().click();
  await picture('20-settings-switchyard');
  await spndr.cli('switchyard', 'off');
  await page.goto('/ui/switchyard');
  await expect(page.getByText(/Switchyard is off/).first()).toBeVisible();
  await picture('21-switchyard-off');
  await spndr.cli('switchyard', 'on');
});

step('fits a phone and a light theme', async () => {
  await page.setViewportSize({ width: 390, height: 844 });
  for (const [path, file] of [
    ['/ui', '30-phone-overview'],
    ['/ui/switchyard', '31-phone-workflows'],
    ['/ui/queue', '32-phone-queue'],
  ] as const) {
    await page.goto(path);
    await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(wide, `${path} scrolls sideways`).toBeLessThanOrEqual(1);
    await picture(file);
  }
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.evaluate(() => localStorage.setItem('spndr.console', JSON.stringify({ openQueue: false, theme: 'light' })));
  await page.goto('/ui');
  await expect(title('Overview')).toBeVisible();
  await picture('40-light-overview');
  await page.goto('/ui/switchyard');
  await page.getByRole('link', { name: 'Customer reply', exact: true }).click();
  await expect(page.getByRole('region', { name: 'Workflow graph' })).toBeVisible();
  await picture('41-light-builder');
});

test('the real app works in a browser', async () => {
  test.setTimeout(300_000);
  for (const { name, run } of steps) {
    await test.step(name, async () => {
      try {
        await run();
      } catch (error) {
        await picture(`failed-${steps.findIndex((item) => item.name === name)}`).catch(() => undefined);
        expect.soft(String(error), name).toBe('');
      }
    });
  }
  expect.soft(problems, 'page errors').toEqual([]);
});
