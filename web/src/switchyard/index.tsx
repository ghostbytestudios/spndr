import { ErrorText, QueryState } from './bits';
import { ActivityPage } from './pages/Activity';
import { ApiPage } from './pages/Api';
import { ConnectorsPage } from './pages/Connectors';
import { RunPage } from './pages/Run';
import { RunsPage } from './pages/Runs';
import { VariablesPage } from './pages/Variables';
import { WorkflowPage } from './pages/Workflow';
import { WorkflowsPage } from './pages/Workflows';
import { send, useAction, useSwitchyardSummary } from './queries';
import { switchyardRoute } from './route';
import './switchyard.css';

export default function Switchyard({ path }: { path: string }) {
  const summary = useSwitchyardSummary();
  const route = switchyardRoute(path);
  if (!summary.data) {
    return (
      <section className="page-pad">
        <QueryState loading={summary.isLoading} error={summary.error} what="Switchyard" />
      </section>
    );
  }
  if (!summary.data.enabled) return <SwitchyardOff />;
  const engine = summary.data.engine;
  return (
    <>
      {engine.ok || route.page === 'workflow' ? null : (
        <div className="notice" role="status">
          <strong>Workflows cannot run now.</strong>{' '}
          {engine.message ?? 'Spndr did not find the workflow engine.'} You can still look at them
          and edit them. The rest of Spndr works as usual.
        </div>
      )}
      <RoutePage path={path} />
    </>
  );
}

function RoutePage({ path }: { path: string }) {
  const route = switchyardRoute(path);
  switch (route.page) {
    case 'workflow':
      return <WorkflowPage key={route.id} id={route.id} />;
    case 'run':
      return <RunPage key={route.id} id={route.id} />;
    case 'runs':
      return <RunsPage />;
    case 'connectors':
      return <ConnectorsPage />;
    case 'variables':
      return <VariablesPage />;
    case 'api':
      return <ApiPage />;
    case 'activity':
      return <ActivityPage />;
    default:
      return <WorkflowsPage />;
  }
}

function SwitchyardOff() {
  const action = useAction();
  return (
    <section className="page-pad">
      <div className="card empty-card">
        <p className="empty-title">Switchyard is off.</p>
        <p className="muted">
          Switchyard lets you build workflows that call models through Spndr. While it is off, no
          workflow, schedule or webhook runs. Your workflows stay on this computer.
        </p>
        <ErrorText message={action.error} />
        <button
          type="button"
          className="btn allow"
          disabled={action.busy}
          onClick={() => void action.run(() => send('PATCH', '/settings', { enabled: true }))}
        >
          {action.busy ? 'Turning on…' : 'Turn on Switchyard'}
        </button>
      </div>
    </section>
  );
}
