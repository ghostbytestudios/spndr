import { useEffect, useReducer } from 'react';
import { demoRunEvents } from '../demo-data';
import { BASE } from './queries';
import { applyEvent, emptyRun, isTerminal, type RunView } from './run-state';
import type { StoredRunEvent } from './shared';

type Action = { type: 'reset' } | { type: 'events'; events: StoredRunEvent[] };

function reducer(state: RunView, action: Action): RunView {
  return action.type === 'reset' ? emptyRun() : action.events.reduce(applyEvent, state);
}

const demo = import.meta.env.VITE_SPNDR_DEMO === 'true';

export function useRun(runId: string | null): RunView {
  const [view, dispatch] = useReducer(reducer, undefined, emptyRun);

  useEffect(() => {
    dispatch({ type: 'reset' });
    if (!runId) return;
    if (demo) {
      return demoRunEvents(runId, (events) => dispatch({ type: 'events', events }));
    }
    const source = new EventSource(`${BASE}/runs/${runId}/events`, { withCredentials: true });
    source.onmessage = (message) => {
      const event = JSON.parse(message.data as string) as StoredRunEvent;
      dispatch({ type: 'events', events: [event] });
      if (event.type === 'run.completed' && isTerminal(event.status)) source.close();
    };
    return () => source.close();
  }, [runId]);

  return view;
}
