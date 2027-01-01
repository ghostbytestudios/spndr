export function routerBasename(baseUrl?: string): string {
  const value = (baseUrl ?? viteBaseUrl()).trim();
  if (value === '' || value === '/') return '';
  return value.endsWith('/') ? value.slice(0, -1) : value;
}

function viteBaseUrl(): string {
  return import.meta.env.BASE_URL;
}
