import { useMemo, useState } from 'react';
import { Link } from 'react-router';
import { api } from '../../api';
import { ErrorText, Modal, QueryState } from '../bits';
import { Builder } from '../builder/Builder';
import { formatMoment } from '../format';
import {
  BASE,
  useAction,
  useConnections,
  useMcpServers,
  useModels,
  useSwitchyardSettings,
  useSwitchyardSummary,
  useTools,
  useWorkflow,
  useWorkflows,
} from '../queries';
import { modelOptions, toolOptions } from '../tool-options';
import type { WorkflowDetail } from '../types';
import { WorkflowDetails } from './Workflows';

export function WorkflowPage({ id }: { id: string }) {
  const workflow = useWorkflow(id);
  const data = workflow.data?.workflow;
  if (!data) {
    return (
      <section className="page-pad">
        <QueryState loading={workflow.isLoading} error={workflow.error} what="the workflow" />
        {workflow.error ? <Link to="/switchyard/workflows">Go to the workflows</Link> : null}
      </section>
    );
  }
  return <WorkflowBuilder key={data.id} workflow={data} />;
}

export function useBuilderOptions(example: boolean, id: string) {
  const tools = useTools();
  const servers = useMcpServers();
  const models = useModels();
  const connections = useConnections();
  const workflows = useWorkflows();
  const settings = useSwitchyardSettings();
  const summary = useSwitchyardSummary();
  return useMemo(
    () => ({
      tools: toolOptions(
        example,
        tools.data?.builtin ?? [],
        tools.data?.tools ?? [],
        servers.data?.servers ?? [],
      ),
      models: example ? [] : modelOptions(models.data?.models ?? []),
      connections: (connections.data?.connections ?? []).map(({ id: key, name, host }) => ({
        id: key,
        name,
        host,
      })),
      workflows: (workflows.data?.workflows ?? [])
        .filter((item) => item.id !== id && item.example === example)
        .map((item) => ({ id: item.id, name: item.name })),
      codeNodes: !example && settings.data?.codeNodes === true,
      engine: summary.data?.engine,
    }),
    [
      connections.data,
      example,
      id,
      models.data,
      servers.data,
      settings.data,
      summary.data,
      tools.data,
      workflows.data,
    ],
  );
}

function WorkflowBuilder({ workflow }: { workflow: WorkflowDetail }) {
  const options = useBuilderOptions(workflow.example, workflow.id);
  const action = useAction();
  const [details, setDetails] = useState(false);

  async function exportFile() {
    await action.run(async () => {
      const body = await api<Record<string, unknown>>(`${BASE}/workflows/${workflow.id}/export`);
      const url = URL.createObjectURL(
        new Blob([`${JSON.stringify(body, null, 2)}\n`], { type: 'application/json' }),
      );
      const link = document.createElement('a');
      link.href = url;
      link.download = `${fileName(workflow.name)}.json`;
      link.click();
      URL.revokeObjectURL(url);
    });
  }

  function close() {
    setDetails(false);
    action.clear();
  }

  return (
    <div className="builder-page">
      <div className="builder-head">
        <Link className="back-link" to="/switchyard/workflows">
          Workflows
        </Link>
        <span className="hint">
          v{workflow.version} · app {workflow.app}
          {workflow.example ? ' · example with a simulated model' : ''}
          {workflow.nextRunAt ? ` · next run ${formatMoment(workflow.nextRunAt)}` : ''}
        </span>
        <div className="top-spacer" />
        <Link className="btn-ghost btn-sm" to={`/switchyard/runs?workflow=${workflow.id}`}>
          All runs
        </Link>
        <button type="button" className="btn-ghost btn-sm" onClick={() => setDetails(true)}>
          Details
        </button>
        <button
          type="button"
          className="btn-ghost btn-sm"
          disabled={action.busy}
          onClick={() => void exportFile()}
        >
          Export JSON
        </button>
      </div>
      {details ? null : <ErrorText message={action.error} />}
      <Builder
        workflowId={workflow.id}
        graph={workflow.graph}
        version={workflow.version}
        sampleInput={workflow.sampleInput ?? { text: '' }}
        latestRunId={workflow.lastRun?.id ?? null}
        canEdit
        demo={workflow.example}
        {...options}
      />
      <Modal open={details} title="Workflow details" onClose={close}>
        <WorkflowDetails item={workflow} action={action} onDone={close} />
      </Modal>
    </div>
  );
}

export function fileName(name: string): string {
  return (
    name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '') || 'workflow'
  );
}
