import type { ModelOption, ToolOption } from './graph-edit';
import type { BuiltinTool, CustomTool, McpServer, ModelChoice } from './types';

export function toolOptions(
  example: boolean,
  builtin: readonly BuiltinTool[],
  custom: readonly CustomTool[],
  servers: readonly McpServer[],
): ToolOption[] {
  const base = builtin
    .filter((tool) => example || !tool.example)
    .map(({ name, description }) => ({ name, description }));
  if (example) return base;
  return [
    ...base,
    ...custom.map(({ name, description }) => ({ name, description })),
    ...servers.flatMap((server) =>
      server.tools.map((tool) => ({
        name: `${server.name}.${tool.name}`,
        description: tool.description,
      })),
    ),
  ];
}

export function modelOptions(models: readonly ModelChoice[]): ModelOption[] {
  return [...models]
    .sort((left, right) => Number(right.ready) - Number(left.ready))
    .map((model) => ({
      id: model.provider,
      label: model.label,
      provider: model.provider,
      model: model.defaultModel || null,
      hint: model.modelHint,
      ready: model.ready,
      reason: model.reason,
    }));
}
