import { describe, expect, it } from 'vitest';
import { pageTitle, visibleSwitchyardNav } from '../console';
import { overviewProviders, providerName, providerState } from '../providers';
import { scriptRun } from './demo-run';
import { templates } from './demo-templates';
import { activityLabel, formatDuration, formatMicros, isActive, outputText } from './format';
import { parseObject } from './json';
import { activityDetail } from './pages/Activity';
import { exampleCall } from './pages/Api';
import { fileName } from './pages/Workflow';
import { isSwitchyardPath, switchyardRoute } from './route';
import { applyEvent, emptyRun, isTerminal } from './run-state';
import { settingsPatch } from './SettingsPanel';
import type { StoredRunEvent } from './shared';
import { modelOptions, toolOptions } from './tool-options';
import type { SwitchyardSettings } from './types';

describe('run state', () => {
  const at = (id: number, t: number, body: object) =>
    ({ id, seq: id, t, ...body }) as StoredRunEvent;

  it('builds the view of a run from its events', () => {
    const view = [
      at(1, 0, { type: 'run.started', resumed: false }),
      at(2, 5, { type: 'node.started', nodeId: 'writer', attempt: 1 }),
      at(3, 10, { type: 'node.token', nodeId: 'writer', text: 'Hel' }),
      at(4, 12, { type: 'node.token', nodeId: 'writer', text: 'lo' }),
      at(5, 20, {
        type: 'node.completed',
        nodeId: 'writer',
        output: { text: 'Hello' },
        tokens: 30,
        ms: 15,
      }),
      at(6, 21, { type: 'state.updated', key: 'draft', value: 'Hello' }),
      at(7, 30, {
        type: 'run.completed',
        status: 'succeeded',
        output: 'Hello',
        tokens: 30,
        costMicros: 450,
      }),
    ].reduce(applyEvent, emptyRun());
    expect(view).toMatchObject({
      status: 'succeeded',
      tokens: 30,
      costMicros: 450,
      output: 'Hello',
      state: { draft: 'Hello' },
      nodes: { writer: { status: 'done', text: 'Hello', attempts: [{ start: 5, end: 20 }] } },
    });
  });

  it('ignores an event that it already has', () => {
    const token = at(3, 10, { type: 'node.token', nodeId: 'a', text: 'x' });
    const view = [token, token].reduce(applyEvent, emptyRun());
    expect(view.nodes.a?.text).toBe('x');
  });

  it('drops the text of a failed attempt and keeps the failure', () => {
    const view = [
      at(1, 0, { type: 'node.started', nodeId: 'a', attempt: 1 }),
      at(2, 1, { type: 'node.token', nodeId: 'a', text: 'half' }),
      at(3, 2, { type: 'node.retrying', nodeId: 'a', attempt: 1, error: 'busy', delayMs: 10 }),
      at(4, 12, { type: 'node.started', nodeId: 'a', attempt: 2 }),
    ].reduce(applyEvent, emptyRun());
    expect(view.nodes.a).toMatchObject({
      text: '',
      status: 'running',
      attempts: [{ failed: true, error: 'busy' }, { start: 12 }],
    });
  });

  it('continues the clock after an approval', () => {
    const view = [
      at(1, 0, { type: 'run.started', resumed: false }),
      at(2, 900, { type: 'node.waiting', nodeId: 'check', message: 'Look' }),
      at(3, 900, { type: 'run.completed', status: 'waiting', tokens: 1, costMicros: 2 }),
      at(4, 0, { type: 'run.started', resumed: true }),
      at(5, 50, { type: 'node.started', nodeId: 'send', attempt: 1 }),
    ].reduce(applyEvent, emptyRun());
    expect(view.t).toBe(950);
    expect(isTerminal('waiting')).toBe(false);
  });
});

describe('demo runs', () => {
  it('stops at an approval and ends after the decision', () => {
    const graph = templates[0]!.graph;
    const held = scriptRun(graph);
    expect(held).toMatchObject({ status: 'waiting', waitingNode: 'approve' });
    const done = scriptRun(graph, { decisions: { approve: 'approved' } });
    expect(done.status).toBe('succeeded');
    const skipped = done.events.flatMap((e) => (e.type === 'node.skipped' ? [e.nodeId] : []));
    expect(skipped).toEqual(['kb_search']);
  });

  it('runs every template', () => {
    for (const item of templates) {
      expect(['succeeded', 'waiting']).toContain(scriptRun(item.graph).status);
    }
  });
});

describe('switchyard routes', () => {
  it('reads the page and the id', () => {
    expect(isSwitchyardPath('/switchyard')).toBe(true);
    expect(isSwitchyardPath('/switchyards')).toBe(false);
    expect(switchyardRoute('/switchyard')).toEqual({ page: 'workflows' });
    expect(switchyardRoute('/switchyard/workflows/a%20b')).toEqual({ page: 'workflow', id: 'a b' });
    expect(switchyardRoute('/switchyard/runs/7')).toEqual({ page: 'run', id: '7' });
    expect(switchyardRoute('/switchyard/%')).toEqual({ page: 'workflows' });
    expect(pageTitle('/switchyard/workflows/1')).toBe('Workflows');
    expect(pageTitle('/switchyard/api')).toBe('API & webhooks');
  });

  it('filters its own side of the sidebar', () => {
    expect(visibleSwitchyardNav('run').build.map((item) => item.label)).toEqual(['Runs']);
    expect(visibleSwitchyardNav('connect').connect).toHaveLength(3);
  });
});

describe('switchyard settings', () => {
  const settings: SwitchyardSettings = {
    enabled: true,
    codeNodes: false,
    privateHosts: false,
    retentionDays: 30,
    languages: [],
  };

  it('sends only what changed', () => {
    expect(settingsPatch(undefined, { enabled: false })).toBeNull();
    expect(settingsPatch(settings, {})).toBeNull();
    expect(settingsPatch(settings, { codeNodes: false })).toBeNull();
    expect(settingsPatch(settings, { codeNodes: true, retentionDays: 30 })).toEqual({
      codeNodes: true,
    });
  });
});

describe('builder options', () => {
  it('keeps the sample tools for examples', () => {
    const builtin = [{ name: 'kb.search', description: '', example: true }];
    const custom = [{ name: 'tickets.create', description: 'Make one' }] as never;
    const servers = [{ name: 'docs', tools: [{ name: 'search', description: 'Find' }] }] as never;
    expect(toolOptions(true, builtin, custom, servers).map((t) => t.name)).toEqual(['kb.search']);
    expect(toolOptions(false, builtin, custom, servers).map((t) => t.name)).toEqual([
      'tickets.create',
      'docs.search',
    ]);
  });

  it('puts the providers that are ready first', () => {
    const model = (provider: string, ready: boolean) => ({
      provider,
      label: provider,
      ready,
      reason: null,
      defaultModel: '',
      modelHint: 'x',
      models: [],
    });
    const options = modelOptions([model('anthropic', false), model('openai', true)]);
    expect(options.map((item) => item.id)).toEqual(['openai', 'anthropic']);
    expect(options[0]?.model).toBeNull();
  });
});

describe('words and numbers', () => {
  it('formats runs', () => {
    expect(formatMicros(1234)).toBe('$0.0012');
    const startedAt = '2027-01-01T00:00:00.000Z';
    expect(formatDuration({ startedAt, finishedAt: '2027-01-01T00:00:02.500Z' })).toBe('2.5s');
    expect(formatDuration({ startedAt, finishedAt: '2027-01-01T01:05:00.000Z' })).toBe('1h 5m');
    expect(formatDuration({ startedAt, finishedAt: null })).toBe('');
    expect(isActive('waiting')).toBe(true);
    expect(outputText({ a: 1 })).toBe('{\n  "a": 1\n}');
    expect(outputText(null)).toBe('');
  });

  it('names activity that it does not know', () => {
    expect(activityLabel('approval.approved')).toBe('Step approved');
    expect(activityLabel('mystery_item.synced')).toBe('Mystery item synced');
    expect(activityDetail({ target: 'x', data: { host: 'a', empty: '' } })).toBe('host: a · x');
  });

  it('accepts only a JSON object', () => {
    expect(parseObject('', 'headers')).toEqual({});
    expect(() => parseObject('[1]', 'headers')).toThrow('The headers must be a JSON object.');
    expect(() => parseObject('{', 'headers')).toThrow('The headers must be valid JSON.');
  });

  it('makes a safe file name and an example call', () => {
    expect(fileName('  Support: reply!  ')).toBe('support-reply');
    expect(fileName('!!')).toBe('workflow');
    expect(exampleCall('http://127.0.0.1:8787')).toContain('/switchyard/api/v1/workflows/');
  });
});

describe('providers', () => {
  const row = (provider: string, set: boolean, required = true, configured = true) => ({
    provider,
    label: provider.toUpperCase(),
    required,
    set,
    configured,
  });

  it('describes the state of each key', () => {
    expect(providerState(row('openai', true)).text).toBe('key stored');
    expect(providerState(row('openai', false)).text).toBe('not set');
    expect(providerState(row('ollama', false, false)).text).toBe('key not required');
    expect(providerState(row('custom', false, false, false)).text).toBe('not set up');
    expect(providerName([row('xai', false)], 'xai')).toBe('XAI');
    expect(providerName([], 'xai')).toBe('xai');
  });

  it('shows the first four providers and those with a key on the overview', () => {
    const rows = [row('openai', false), row('groq', false), row('xai', true)];
    expect(overviewProviders(rows).map((item) => item.provider)).toEqual(['openai', 'xai']);
  });
});
