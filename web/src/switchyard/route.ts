export type SwitchyardRoute =
  | { page: 'workflows' }
  | { page: 'workflow'; id: string }
  | { page: 'runs' }
  | { page: 'run'; id: string }
  | { page: 'connectors' }
  | { page: 'variables' }
  | { page: 'api' }
  | { page: 'activity' };

export function isSwitchyardPath(pathname: string): boolean {
  return pathname === '/switchyard' || pathname.startsWith('/switchyard/');
}

export function switchyardRoute(pathname: string): SwitchyardRoute {
  const [section, raw] = pathname.slice('/switchyard'.length).split('/').filter(Boolean);
  const id = raw ? decode(raw) : '';
  if (section === 'workflows' && id) return { page: 'workflow', id };
  if (section === 'runs') return id ? { page: 'run', id } : { page: 'runs' };
  if (section === 'connectors') return { page: 'connectors' };
  if (section === 'variables') return { page: 'variables' };
  if (section === 'api') return { page: 'api' };
  if (section === 'activity') return { page: 'activity' };
  return { page: 'workflows' };
}

function decode(value: string): string {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}
