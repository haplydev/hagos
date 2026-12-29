import { Button, Modal, Select } from '@devmoods/ui';
import { useEffect, useState } from 'react';
import {
  LuChevronDown,
  LuFileText,
  LuGitPullRequest,
  LuSettings2,
} from 'react-icons/lu';

import { api, isOlder, useAction, type RequestError } from './api';
import { options } from './composer';
import { Failure, Sheet, useHub, useUI } from './ui';

type Values = Record<string, string>;

interface Settings {
  version: string;
  file: string;
  table?: string;
  mine: Values;
  inherited: Values;
  localFile?: string;
  local?: Values;
}

const toggle = { true: 'On', false: 'Off' };
const ship = { true: 'Ready PR', draft: 'Draft PR', false: 'Off' };
const gates = { off: 'Off', unattended: 'Loops and plugins', all: 'All work' };
const levels = {
  local: 'Local only',
  draft: 'Draft PRs',
  pr: 'Ready PRs',
  automerge: 'Auto-merge',
};

export function ConfigSheet({ close }: { close: () => void }) {
  const { state, refresh } = useHub();
  const { ask, toast } = useUI();
  const [repo, setRepo] = useState('');
  const [reload, setReload] = useState(0);
  const [settings, setSettings] = useState<Settings>();
  const [error, setError] = useState<RequestError>();
  const [changes, setChanges] = useState<Record<string, string | null>>({});
  const path = repo
    ? `api/config?repo=${encodeURIComponent(repo)}`
    : 'api/config';
  const action = useAction((e) => setError(e as RequestError));

  // Read once per selection. A reconnect must not replace unsaved edits
  // or advance the version we send with them.
  useEffect(() => {
    const ctl = new AbortController();
    void api<Settings>(path, undefined, 20000, ctl.signal).then(
      (s) => {
        if (!ctl.signal.aborted) {
          setSettings(s);
        }
      },
      (e) => {
        if (!ctl.signal.aborted) {
          setError(e);
        }
      },
    );
    return () => ctl.abort();
  }, [path, reload]);

  const dirty = Object.keys(changes).length > 0;

  async function leave(next?: string) {
    if (
      dirty &&
      !(await ask(
        'Discard changes?',
        'Reloading or leaving will discard your edits.',
        'Discard',
        true,
      ))
    ) {
      return;
    }
    if (next === undefined) {
      close();
      return;
    }
    setError(undefined);
    setSettings(undefined);
    setChanges({});
    setRepo(next);
    setReload((n) => n + 1);
  }

  async function save() {
    if (!settings || !dirty) {
      return;
    }
    setError(undefined);
    const result = await api(
      path,
      { version: settings.version, changes },
      20000,
    );
    close();
    toast(result.message);
    void refresh();
  }

  function field(key: string, label: string, items: Values | null = toggle) {
    const original = settings?.mine[key] ?? null;
    const value = Object.hasOwn(changes, key) ? changes[key] : original;
    const inherited = settings?.inherited[key] || 'Auto';
    const local = settings?.local?.[key];
    function set(next: string | null) {
      const draft = { ...changes, [key]: next };
      if (next === original) {
        delete draft[key];
      }
      setChanges(draft);
    }
    // A repo can explicitly let Hagos pick the reviewer (review_harness = "")
    // over the hub's choice. Only Default takes the key out.
    const inherit = '/default';
    const id = `config-${key}`;
    const describe = (v: string) =>
      items && Object.hasOwn(items, v) ? items[v] : v || 'Auto';
    const fallback = `Default (${describe(inherited)})`;
    return (
      <div>
        <label className="configRow" htmlFor={id}>
          <span>{label}</span>
          {items ? (
            <>
              <span aria-hidden="true" className="configChoice">
                <span>{value === null ? fallback : describe(value)}</span>
                <LuChevronDown />
              </span>
              <select
                id={id}
                value={value ?? inherit}
                onChange={(e) =>
                  set(e.target.value === inherit ? null : e.target.value)
                }
              >
                <option value={inherit}>{fallback}</option>
                {Object.entries(items).map(([v, text]) => (
                  <option key={v} value={v}>
                    {text}
                  </option>
                ))}
                {value !== null && !Object.hasOwn(items, value) && (
                  <option value={value}>{describe(value)}</option>
                )}
              </select>
            </>
          ) : (
            <input
              type="number"
              min="0"
              max="2147483647"
              inputMode="numeric"
              id={id}
              value={value ?? ''}
              placeholder={fallback}
              onChange={(e) => set(e.target.value || null)}
            />
          )}
        </label>
        {local !== undefined && (
          <small>
            {settings?.localFile} sets {describe(local)}
            {key === 'autonomy'
              ? ' as the most allowed'
              : key === 'plan_gate'
                ? ' as the minimum'
                : ' and takes priority'}
            .
          </small>
        )}
      </div>
    );
  }

  const harnesses = Object.fromEntries(state.kinds.map((h) => [h, h]));
  const counts = new Map<string, number>();

  for (const checkout of state.repos) {
    const name = checkout.split('/').at(-1)!;
    counts.set(name, (counts.get(name) ?? 0) + 1);
  }
  const defaults = Object.fromEntries(
    [...counts].filter(([, n]) => n === 1).map(([name]) => [name, name]),
  );

  const name = repo.split('/').at(-1)!;

  return (
    <Sheet
      id="configSheet"
      title="Config"
      onClose={() => void leave()}
      busy={action.busy}
    >
      <form
        id="configForm"
        onSubmit={(e) => {
          e.preventDefault();
          void action.run(save);
        }}
      >
        <fieldset disabled={action.busy}>
          <Select
            id="configRepo"
            label="Edit settings for"
            value={repo}
            onChange={(e) => void leave(e.target.value)}
          >
            <option value="">Hub defaults</option>
            {options(state.repos)}
            {repo && !state.repos.includes(repo) && (
              <option value={repo}>{repo}</option>
            )}
          </Select>
          {settings ? (
            <>
              <small className="line configFile">
                <LuFileText />
                {settings.file}
                {settings.table && ` [${settings.table}]`}
              </small>
              {repo && (counts.get(name) ?? 0) > 1 && (
                <small>
                  These settings apply to every checkout named {name}.
                </small>
              )}
              <h2 className="sectionTitle">
                <LuSettings2 />
                New work
              </h2>
              <div className="configGroup">
                {!repo && field('default_repo', 'Default repo', defaults)}
                {field('harness', 'Harness', harnesses)}
                {field('plan_gate', 'Plan approval', gates)}
                {field('max_children', 'Child agent limit', null)}
                {field('autonomy', 'Autonomy', levels)}
              </div>
              <small>
                Autonomy limits what unattended work can do, even with
                automation on.
              </small>
              <h2 className="sectionTitle">
                <LuGitPullRequest />
                Pull requests
              </h2>
              <div className="configGroup">
                {field('auto_ship', 'Open a PR', ship)}
                {field('pr_description', 'PR text', {
                  agent: 'Agent',
                  commits: 'Commits',
                })}
                {field('self_review', 'Self-review')}
                {field('auto_review', 'Auto-review')}
                {field('review_harness', 'Review harness', {
                  '': 'Auto',
                  ...harnesses,
                })}
                {field('auto_review_rounds', 'Review rounds', null)}
                {field('auto_pr_feedback', 'Send PR comments')}
                {field('auto_fix_checks', 'Send failed checks')}
                {field('auto_fix_main', 'Fix a broken main')}
                {field('auto_merge', 'Auto-merge')}
                {field('pull_on_merge', 'Pull after merge')}
                {field('auto_gc', 'Clean up worktrees')}
              </div>
              <small>
                Choose Default or clear a number to remove that setting. Changes
                apply on this hub.
              </small>
            </>
          ) : (
            !error && <p role="status">Loading settings…</p>
          )}
          <Modal.Footer>
            {error && (
              <Failure
                text={
                  isOlder(error)
                    ? 'Update this hub to edit its config.'
                    : error.message
                }
                retry={!settings ? () => leave(repo) : undefined}
              />
            )}
            {settings && (
              <div className="line configActions">
                <button
                  type="button"
                  className="link"
                  onClick={() => void leave(repo)}
                >
                  Reload
                </button>
                <Button
                  id="configSave"
                  type="submit"
                  className="primary"
                  disabled={!dirty}
                  isPending={action.busy}
                >
                  Save changes
                </Button>
              </div>
            )}
          </Modal.Footer>
        </fieldset>
      </form>
    </Sheet>
  );
}
