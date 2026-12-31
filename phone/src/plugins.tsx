import {
  Input,
  LinkOverlay,
  ListGroup,
  ListGroupItem,
  Switch,
} from '@devmoods/ui';
import { LuChevronLeft } from 'react-icons/lu';

import { DayPicker } from './loopedit';
import { Tag } from './ui';

interface Field {
  key: string;
  label: string;
  kind: 'times' | 'days' | 'percent' | 'cost';
  default: string;
  value?: string;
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
        'Other bundled plugins',
        list.filter((p) => p.on === undefined && !p.invalid),
      )}
    </div>
  );
}

type Changes = Record<string, string | null>;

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
  const on = changes.on === undefined ? p.on : changes.on === 'true';

  function change(key: string, original: string | undefined, value: string) {
    const next = { ...changes, [key]: value || null };
    if (value === (original ?? '')) {
      delete next[key];
    }
    setChanges(next);
  }

  function field(f: Field) {
    const value =
      (Object.hasOwn(changes, f.key) ? changes[f.key] : f.value) ?? '';
    const set = (v: string) => change(f.key, f.value, v);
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
        <small>{p.about || 'Custom plugin'}</small>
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
          {p.on === undefined ? (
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
                checked={!!on}
                disabled={(!p.installed || p.badFields) && !p.on}
                onChange={(e) =>
                  change('on', String(p.on), String(e.currentTarget.checked))
                }
              >
                Enabled on this hub
              </Switch>
              {p.name === 'budget' && p.installed && p.fields && !on && (
                <small>
                  Turning Budget off leaves loops it paused on hold. Run{' '}
                  <code>hagos plugin budget resume</code> on the hub to resume
                  them.
                </small>
              )}
              {p.fields?.map(field)}
              <small>
                {p.fields?.length ? 'Clear a field to use its default. ' : ''}
                Edit other settings in <code>[plugins.{p.name}]</code> with{' '}
                <code>hagos config edit</code> on the hub.
              </small>
            </>
          )}
        </>
      )}
    </div>
  );
}
