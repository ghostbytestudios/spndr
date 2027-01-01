import { ErrorText } from './bits';
import type { SwitchyardSettings } from './types';

export type SwitchyardDraft = Partial<
  Pick<SwitchyardSettings, 'enabled' | 'codeNodes' | 'privateHosts' | 'retentionDays'>
>;

const keys = ['enabled', 'codeNodes', 'privateHosts', 'retentionDays'] as const;

export function settingsPatch(
  settings: SwitchyardSettings | undefined,
  draft: SwitchyardDraft,
): SwitchyardDraft | null {
  if (!settings) return null;
  const entries = keys
    .filter((key) => draft[key] !== undefined && draft[key] !== settings[key])
    .map((key) => [key, draft[key]] as const);
  return entries.length > 0 ? (Object.fromEntries(entries) as SwitchyardDraft) : null;
}

const retention: readonly { days: number; label: string }[] = [
  { days: 7, label: '7 days' },
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 365, label: '1 year' },
  { days: 0, label: 'Always' },
];

const languageName = { python: 'Python', javascript: 'JavaScript', typescript: 'TypeScript' };

export function SwitchyardSettingsPanel({
  settings,
  error,
  draft,
  onChange,
}: {
  settings: SwitchyardSettings | undefined;
  error: Error | null;
  draft: SwitchyardDraft;
  onChange: (next: SwitchyardDraft) => void;
}) {
  if (!settings) {
    return error ? <ErrorText message={error.message} /> : <p className="hint">Loading…</p>;
  }
  const value = { ...settings, ...draft };
  const days = retention.some((item) => item.days === value.retentionDays)
    ? retention
    : [...retention, { days: value.retentionDays, label: `${value.retentionDays} days` }];
  return (
    <>
      <ToggleRow
        id="sy-enabled"
        title="Switchyard"
        on={value.enabled}
        onToggle={(enabled) => onChange({ ...draft, enabled })}
      >
        Build and run workflows that call models through Spndr. When this is off, no workflow,
        schedule or webhook runs.
      </ToggleRow>
      <ToggleRow
        id="sy-code"
        title="Code nodes"
        on={value.codeNodes}
        onToggle={(codeNodes) => onChange({ ...draft, codeNodes })}
      >
        Let a workflow run Python, JavaScript or TypeScript code. The code runs on this computer as
        you. It can read your files and use the network. Turn this on only for code that you trust.
      </ToggleRow>
      {value.codeNodes ? (
        <ul className="language-list" aria-label="Languages for code nodes">
          {settings.languages.map((language) => (
            <li key={language.id}>
              <span className={language.ok ? 'pill ok' : 'pill off'}>
                {languageName[language.id]} {language.ok ? 'ready' : 'not found'}
              </span>
              {language.message ? <span className="hint">{language.message}</span> : null}
            </li>
          ))}
        </ul>
      ) : null}
      <ToggleRow
        id="sy-private"
        title="Private hosts"
        on={value.privateHosts}
        onToggle={(privateHosts) => onChange({ ...draft, privateHosts })}
      >
        Let HTTP requests, tools and MCP servers reach this computer and your home or office
        network. Keep this off unless a workflow needs a local service.
      </ToggleRow>
      <div className="settings-row">
        <div>
          <h3 id="sy-retention">Keep runs</h3>
          <p>
            A run keeps its input, its output and its events on this computer. Spndr deletes older
            runs. The cost stays in the audit log.
          </p>
        </div>
        <select
          className="app-filter"
          aria-labelledby="sy-retention"
          value={value.retentionDays}
          onChange={(event) => onChange({ ...draft, retentionDays: Number(event.target.value) })}
        >
          {days.map((item) => (
            <option key={item.days} value={item.days}>
              {item.label}
            </option>
          ))}
        </select>
      </div>
    </>
  );
}

function ToggleRow({
  id,
  title,
  on,
  onToggle,
  children,
}: {
  id: string;
  title: string;
  on: boolean;
  onToggle: (next: boolean) => void;
  children: React.ReactNode;
}) {
  return (
    <div className="settings-row">
      <div>
        <h3 id={id}>{title}</h3>
        <p id={`${id}-hint`}>{children}</p>
      </div>
      <button
        type="button"
        className={on ? 'toggle on' : 'toggle'}
        aria-pressed={on}
        aria-labelledby={id}
        aria-describedby={`${id}-hint`}
        onClick={() => onToggle(!on)}
      >
        <i />
      </button>
    </div>
  );
}
