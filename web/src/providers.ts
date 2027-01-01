export interface KeyStatus {
  provider: string;
  label?: string;
  required: boolean;
  set: boolean;
  configured?: boolean;
}

export function providerName(rows: readonly KeyStatus[], id: string): string {
  return rows.find((item) => item.provider === id)?.label ?? id;
}

export function providerState(item: KeyStatus): { text: string; tone: 'ok' | 'off' | 'na' } {
  if (item.configured === false) return { text: 'not set up', tone: 'na' };
  if (item.set) return { text: 'key stored', tone: 'ok' };
  if (!item.required) return { text: 'key not required', tone: 'na' };
  return { text: 'not set', tone: 'na' };
}

const coreProviders = new Set(['openai', 'anthropic', 'openrouter', 'ollama']);

export function overviewProviders(rows: readonly KeyStatus[]): KeyStatus[] {
  return rows.filter((item) => item.set || coreProviders.has(item.provider));
}
