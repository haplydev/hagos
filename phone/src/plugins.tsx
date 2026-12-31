import {
  Input,
  LinkOverlay,
  ListGroup,
  ListGroupItem,
  Select,
  Switch,
} from '@devmoods/ui';
import { LuChevronLeft, LuX } from 'react-icons/lu';

import { DayPicker } from './loopedit';
import { Tag } from './ui';

interface Field {
  key: string;
  label: string;
  kind: 'times' | 'days' | 'percent' | 'cost' | 'repos' | 'toggle';
  default: string;
  value?: string;
  choices?: Record<string, string>;
  unavailable?: boolean;
}

export interface Plugin {
  name: string;
  about?: string;
  state: string;
  invalid?: boolean;
  badFields?: boolean;
  installed: boolean;
  on?: boolean;
  version?: string;
  fields?: Field[];
}

function Status({ plugin: p }: { plugin: Plugin }) {
  const text = p.invalid || p.badFields ? 'Check config' : p.state;
  const color =
    p.invalid || p.badFields || text === 'broken' || text === 'not installed'
      ? 'danger'
      : text === 'on'
        ? 'approved'
        : 'idle';
  return <Tag className={color}>{text}</Tag>;
}

export function PluginList({
  list,
  open,
}: {
  list: Plugin[];
  open: (p: Plugin) => void;
}) {
  function group(title: string, rows: Plugin[]) {
    return rows.length ? (
      <>
        <h2 className="sectionTitle">
          {title} <span>{rows.length}</span>
        </h2>
        <ListGroup>
          {rows.map((p) => (
            <ListGroupItem key={p.name} chevron end={<Status plugin={p} />}>
              <LinkOverlay
                as="button"
                type="button"
                data-plugin={p.name}
                onClick={() => open(p)}
              >
                <strong>{p.name}</strong>
                <small>{p.about || 'Custom plugin'}</small>
              </LinkOverlay>
            </ListGroupItem>
          ))}
        </ListGroup>
      </>
    ) : null;
  }

  return (
    <div id="pluginList">
      {group(
        'Configured on this hub',
        list.filter((p) => p.on !== undefined || p.invalid),
      )}
      {group(
        'Ready to set up',
        list.filter((p) => p.on === undefined && p.version && !p.invalid),
      )}
      {group(
        'Other bundled plugins',
        list.filter((p) => p.on === undefined && !p.version && !p.invalid),
      )}
    </div>
  );
}

type Changes = Record<string, string | null>;

function enabled(p: Plugin, changes: Changes) {
  return changes.on === undefined ? !!p.on : changes.on === 'true';
}

function fieldValue(f: Field, changes: Changes) {
  return (Object.hasOwn(changes, f.key) ? changes[f.key] : f.value) ?? '';
}

export function needsRepos(p: Plugin, changes: Changes) {
  return (
    enabled(p, changes) &&
    p.fields?.some((f) => f.kind === 'repos' && !fieldValue(f, changes))
  );
}

function PluginRepos({
  field,
  value,
  set,
}: {
  field: Field;
  value: string;
  set: (value: string) => void;
}) {
  const choices = field.choices ?? {};
  const picked = new Set(value ? value.split(', ') : []);
  const remaining = Object.entries(choices).filter(
    ([name]) => !picked.has(name),
  );

  return (
    <div className="streamRepos">
      <Select
        id="plugin-repos"
        label={field.label}
        value=""
        disabled={!remaining.length}
        onChange={(e) => set([...picked, e.target.value].join(', '))}
      >
        <option value="" disabled>
          {remaining.length
            ? 'Add a repo…'
            : picked.size
              ? 'All repos selected'
              : 'No repos available'}
        </option>
        {remaining.map(([name, label]) => (
          <option key={name} value={name}>
            {label}
          </option>
        ))}
      </Select>
      {picked.size > 0 && (
        <div className="repoChips">
          {[...picked].map((name) => (
            <button
              type="button"
              key={name}
              className="repoChip"
              aria-label={`Remove ${choices[name]}`}
              onClick={() =>
                set([...picked].filter((item) => item !== name).join(', '))
              }
            >
              <span>{choices[name]}</span>
              <LuX />
            </button>
          ))}
        </div>
      )}
      {field.unavailable && (
        <small>
          Some saved repos are unavailable. Picking repos replaces the entire
          list.
        </small>
      )}
      <p className="hint">
        {!picked.size && 'Choose at least one repo to enable Renovate. '}
        Only unique repo names on this hub are listed.
      </p>
    </div>
  );
}

export function PluginForm({
  plugin: p,
  changes,
  setChanges,
  back,
}: {
  plugin: Plugin;
  changes: Changes;
  setChanges: (changes: Changes) => void;
  back: () => void;
}) {
  const on = enabled(p, changes);
  const renovate = p.name === 'renovate' && !!p.fields?.length;

  function change(key: string, original: string | undefined, value: string) {
    const next = { ...changes, [key]: value || null };
    if (value === (original ?? '')) {
      delete next[key];
    }
    setChanges(next);
  }

  function field(f: Field) {
    const value = fieldValue(f, changes);
    const set = (v: string) => change(f.key, f.value, v);
    if (f.kind === 'repos') {
      return <PluginRepos key={f.key} field={f} value={value} set={set} />;
    }
    if (f.kind === 'toggle') {
      return (
        <Switch
          key={f.key}
          id={`plugin-${f.key}`}
          labelPosition="start"
          checked={(value || f.default) === 'true'}
          onChange={(e) =>
            change(f.key, f.value ?? f.default, String(e.currentTarget.checked))
          }
        >
          {f.label}
        </Switch>
      );
    }
    if (f.kind === 'days') {
      return (
        <div key={f.key}>
          <DayPicker
            days={value.split(', ')}
            change={(days) => set(days.join(', '))}
          />
          <small className="hint">
            Leave all days unselected for every day.
          </small>
        </div>
      );
    }

    const times = f.kind === 'times';
    return (
      <div key={f.key}>
        <Input
          id={`plugin-${f.key}`}
          label={f.label}
          placeholder={`Default (${f.default})`}
          type={times ? 'text' : 'number'}
          inputMode={times ? 'text' : 'decimal'}
          min={times ? undefined : 0}
          max={f.kind === 'percent' ? 100 : undefined}
          step={times ? undefined : 'any'}
          value={value}
          onChange={(e) => set(e.currentTarget.value)}
        />
        <small className="hint">
          {times
            ? 'Use hub time, for example 07:00, 14:30.'
            : f.kind === 'cost'
              ? 'Zero turns alerts off.'
              : 'Zero uses the default of 80%.'}
        </small>
      </div>
    );
  }

  return (
    <div id="pluginForm" className="fields">
      <button type="button" className="link" onClick={back}>
        <LuChevronLeft /> All plugins
      </button>
      <div>
        <h2 className="line">
          {p.name} {changes.on === undefined && <Status plugin={p} />}
        </h2>
        <small>
          {renovate
            ? 'Starts agents to fix failing checks on Renovate PRs in the repos you choose. Fixes need Ready PRs or higher.'
            : p.about || 'Custom plugin'}
        </small>
      </div>
      {p.invalid ? (
        <p>Check the plugin name and settings in config.toml on the hub.</p>
      ) : (
        <>
          {!p.installed && (
            <p>
              Install this plugin on the hub or check its program with{' '}
              <code>hagos plugin</code>.
            </p>
          )}
          {p.badFields && (
            <p>
              Check this plugin’s settings in config.toml on the hub before
              turning it on.
            </p>
          )}
          {p.state === 'broken' && (
            <p>
              Run <code>hagos doctor</code> on the hub to check the plugin and
              its settings.
            </p>
          )}
          {!p.version ? (
            <p>
              Set up <code>[plugins.{p.name}]</code> with{' '}
              <code>hagos config edit</code> on the hub. Add{' '}
              <code>on = false</code> to start with it off.
            </p>
          ) : (
            <>
              <Switch
                id="plugin-on"
                labelPosition="start"
                checked={on}
                disabled={(!p.installed || p.badFields) && !p.on}
                onChange={(e) =>
                  change('on', String(!!p.on), String(e.currentTarget.checked))
                }
              >
                Enabled on this hub
              </Switch>
              {p.name === 'budget' &&
                p.on !== undefined &&
                p.installed &&
                p.fields &&
                !on && (
                  <small>
                    Turning Budget off leaves loops it paused on hold. Run{' '}
                    <code>hagos plugin budget resume</code> on the hub to resume
                    them.
                  </small>
                )}
              {p.fields?.map(field)}
              {renovate && (
                <small>
                  Approvals and comments use your GitHub account and need Draft
                  PRs or higher. An approval can let a PR merge. Review agents
                  skip forks and Renovate’s own PRs.
                </small>
              )}
              {!renovate && (
                <small>
                  {p.fields?.length ? 'Clear a field to use its default. ' : ''}
                  Edit other settings in <code>
                    [plugins.{p.name}]
                  </code> with{' '}
                  <code>hagos config edit</code> on the hub.
                </small>
              )}
            </>
          )}
        </>
      )}
    </div>
  );
}
