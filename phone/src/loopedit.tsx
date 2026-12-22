import { Button, Input, Select } from '@devmoods/ui';
import { useState } from 'react';
import { LuTrash2 } from 'react-icons/lu';

import { api, useAction, usePoll, type RequestError } from './api';
import { type Loop, type LoopSettings } from './model';
import { Failure, Sheet, useHub, useUI } from './ui';

// The loop editor changes a repo's loop (its table in your home config)
// or a template (for every repo that uses it). A repo's loop shows what
// it has without your keys as the default, and an empty field takes
// your key out again.

type Values = Record<string, unknown>;

const weekdays = [
  ['mon', 'Mon'],
  ['tue', 'Tue'],
  ['wed', 'Wed'],
  ['thu', 'Thu'],
  ['fri', 'Fri'],
  ['sat', 'Sat'],
  ['sun', 'Sun'],
];

// The keys with one field each, as text.
const plain = [
  'prompt',
  'harness',
  'model',
  'effort',
  'machine',
  'ship',
  'free_at',
  'max_open',
  'max_waiting',
  'backoff',
  'check',
] as const;
type Plain = (typeof plain)[number];

interface Form extends Record<Plain, string> {
  mode: '' | 'every' | 'at'; // "": the default schedule
  every: string;
  at: string; // "09:00, 14:00"
  days: string[];
}

const ships: Record<string, string> = {
  true: 'Open a PR',
  draft: 'Open a draft PR',
  false: 'Write a report, no PR',
};
const frees: Record<string, string> = {
  pr: 'Its PR is out',
  idle: 'Its first turn ends',
  gone: 'Its worktree is gone',
};

const list = (v: unknown) => (Array.isArray(v) ? v.map(String) : []);
const text = (v: unknown) =>
  v === undefined || v === null ? '' : list(v).join(', ') || String(v);
const times = (s: string) => s.split(/[\s,]+/).filter(Boolean);
const inWeek = (days: string[]) =>
  weekdays.map(([d]) => d).filter((d) => days.includes(d));

// formOf is the form for your keys. With times of your own and no days,
// the loop runs on the days it inherits: they show as picked.
function formOf(mine: Values, inherited: Values, template: boolean): Form {
  const at = list(mine.at);
  return {
    ...(Object.fromEntries(plain.map((k) => [k, text(mine[k])])) as Record<
      Plain,
      string
    >),
    mode: mine.every ? 'every' : at.length ? 'at' : template ? 'every' : '',
    every: text(mine.every),
    at: at.join(', '),
    days: inWeek(list(mine.days ?? (at.length ? inherited.days : []))),
  };
}

// scheduleText is how a schedule reads, like the hub's Schedule.
function scheduleText(v: Values) {
  const at = list(v.at);
  const days = list(v.days);
  if (v.every) {
    return `every ${text(v.every)}`;
  }
  if (at.length) {
    return `at ${at.join(', ')}${days.length ? ` on ${days.join(', ')}` : ''}`;
  }
  return 'none';
}

// changes are the keys the form changed, as the hub takes them: null
// takes a key out. The schedule goes as a whole.
function changes(start: Form, form: Form): Values {
  const out: Values = {};
  const when = (f: Form) =>
    JSON.stringify([
      f.mode,
      f.mode === 'every' ? f.every.trim() : '',
      f.mode === 'at' ? times(f.at) : [],
      f.mode === 'at' ? f.days : [],
    ]);
  if (when(start) !== when(form)) {
    out.every = form.mode === 'every' ? form.every.trim() || null : null;
    out.at = form.mode === 'at' ? times(form.at) : null;
    out.days = form.mode === 'at' ? form.days : null;
  }
  for (const k of plain) {
    const v = form[k].trim();
    if (form[k] === start[k]) {
      continue;
    }
    if (k === 'prompt') {
      out[k] = form[k];
    } else if (!v) {
      out[k] = null;
    } else if (k === 'max_open' || k === 'max_waiting') {
      const n = Number(v);
      if (!Number.isInteger(n) || n < 0) {
        throw new Error(`${v} is not a whole number, like 1`);
      }
      out[k] = n;
    } else if (k === 'backoff') {
      out[k] = v === 'true';
    } else {
      out[k] = v;
    }
  }
  return out;
}

// older tells an error from a hub that has no loop editor yet.
const older = (e: RequestError) =>
  e.status === 405 || e.message === '404 page not found'
    ? 'Your Mac runs an older Hagos. Update it to change loops here.'
    : e.message;

export function LoopEditSheet({
  target,
  close,
}: {
  target: Loop | string;
  close: () => void;
}) {
  const template = typeof target === 'string';
  const name = template ? target : target.name;
  const path = template
    ? `api/loop-templates/${encodeURIComponent(target)}`
    : `api/loops/${target.key.split('/').map(encodeURIComponent).join('/')}/settings`;
  const { data, error, busy, refresh } = usePoll(true, (signal) =>
    api<LoopSettings>(path, undefined, 10000, signal),
  );
  return (
    <Sheet
      id="editSheet"
      title={template ? `Template ${name}` : `Edit ${name}`}
      description={
        template
          ? data &&
            (data.used_by?.length
              ? `For every repo · used by ${data.used_by.join(', ')}`
              : 'For every repo · no loop uses it')
          : `${target.repo}${data ? ` · saved in ${data.file}` : ''}`
      }
      onClose={close}
    >
      {data?.read_only ? (
        <p className="hint" id="editReadOnly">
          {data.read_only}
        </p>
      ) : data ? (
        // A reload that fails (back online) keeps what you typed.
        <EditForm
          settings={data}
          path={path}
          name={name}
          template={template}
          close={close}
        />
      ) : busy ? (
        <div role="status">Loading settings…</div>
      ) : (
        error && <Failure text={older(error)} retry={refresh} />
      )}
    </Sheet>
  );
}

function EditForm({
  settings: s,
  path,
  name,
  template,
  close,
}: {
  settings: LoopSettings;
  path: string;
  name: string;
  template: boolean;
  close: () => void;
}) {
  const { state, refresh, editLoop } = useHub();
  const { ask, toast } = useUI();
  const [start] = useState(() =>
    formOf(
      template ? { ...s.mine, prompt: s.prompt } : s.mine,
      s.inherited ?? {},
      template,
    ),
  );
  const [form, setForm] = useState(start);
  const action = useAction();
  const inh = s.inherited ?? {};
  const set = (k: keyof Form, v: string | string[]) =>
    setForm((f) => ({ ...f, [k]: v }));

  async function save() {
    const body = changes(start, form);
    if (!Object.keys(body).length) {
      close();
      return;
    }
    const r = await api(path, body);
    close();
    toast(r.message);
    void refresh();
  }

  async function remove() {
    if (
      !(await ask(
        `Remove template ${name}?`,
        `It deletes ${s.file}.`,
        'Remove',
        true,
      ))
    ) {
      return;
    }
    const r = await api(`${path}/remove`, {});
    close();
    toast(r.message);
    void refresh();
  }

  // The harness the loop runs with, for its models and efforts.
  const inhHarness = text(inh.harness) || s.repo_harness || state.harness;
  const harness = form.harness || inhHarness;
  const { models = [], efforts = [] } = state.choices?.[harness] || {};
  // A model or effort the new harness does not have would not work with
  // it: it goes.
  function pickHarness(_: Plain, value: string) {
    const c = state.choices?.[value || inhHarness];
    setForm((f) => ({
      ...f,
      harness: value,
      model: c?.models?.includes(f.model) ? f.model : '',
      effort: c?.efforts?.includes(f.effort) ? f.effort : '',
    }));
  }
  const pick = (
    k: Plain,
    label: string,
    none: string,
    items: [string, string][],
  ) => (
    <Select
      label={label}
      id={`edit-${k}`}
      value={form[k]}
      onChange={(e) => (k === 'harness' ? pickHarness : set)(k, e.target.value)}
    >
      <option value="">{none}</option>
      {items.map(([v, l]) => (
        <option key={v} value={v}>
          {l}
        </option>
      ))}
      {form[k] && !items.some(([v]) => v === form[k]) && (
        <option value={form[k]}>{form[k]}</option>
      )}
    </Select>
  );
  // What an empty model or effort comes to, as the hub saves it: picking
  // a harness of your own leaves the inherited ones out, and picking the
  // inherited one brings them back. Else an empty key in your table
  // (model = "") keeps them out.
  const inherits = (k: 'model' | 'effort') =>
    form.harness !== start.harness ? harness === inhHarness : s.mine[k] !== '';
  const same = (items: string[]) => items.map((i): [string, string] => [i, i]);
  const or = (v: unknown, none: string) =>
    text(v) ? `Default (${text(v)})` : none;
  const ship = text(inh.ship) || 'true';

  return (
    <form
      id="editForm"
      onSubmit={(e) => {
        e.preventDefault();
        void action.run(save);
      }}
    >
      <fieldset className="fields" disabled={action.busy}>
        <Select
          label="How often"
          id="editOften"
          value={form.mode}
          onChange={(e) => set('mode', e.target.value)}
        >
          {!template && <option value="">Default ({scheduleText(inh)})</option>}
          <option value="every">Every …</option>
          <option value="at">At times of day</option>
        </Select>
        {form.mode === 'every' && (
          <Input
            label="Every"
            id="editEvery"
            placeholder="30m, 2h or 24h"
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            value={form.every}
            onChange={(e) => set('every', e.target.value)}
          />
        )}
        {form.mode === 'at' && (
          <>
            <Input
              label="Times of day"
              id="editAt"
              placeholder="09:00, 14:00"
              inputMode="numeric"
              value={form.at}
              onChange={(e) => set('at', e.target.value)}
            />
            <div className="days" role="group" aria-label="Days">
              {weekdays.map(([d, label]) => (
                <button
                  type="button"
                  key={d}
                  data-day={d}
                  aria-pressed={form.days.includes(d)}
                  onClick={() =>
                    set(
                      'days',
                      inWeek(
                        form.days.includes(d)
                          ? form.days.filter((x) => x !== d)
                          : [...form.days, d],
                      ),
                    )
                  }
                >
                  {label}
                </button>
              ))}
            </div>
            <small className="hint">No day picked: every day.</small>
          </>
        )}
        {!!state.kinds.length &&
          pick(
            'harness',
            'Harness',
            or(
              inh.harness,
              `The repo's harness${s.repo_harness ? ` (${s.repo_harness})` : ''}`,
            ),
            same(state.kinds),
          )}
        {(!!models.length || !!form.model) &&
          pick(
            'model',
            'Model',
            or(inherits('model') ? inh.model : undefined, 'Default model'),
            same(models),
          )}
        {(!!efforts.length || !!form.effort) &&
          pick(
            'effort',
            'Effort',
            or(inherits('effort') ? inh.effort : undefined, 'Default effort'),
            same(efforts),
          )}
        {(!!state.machines.length || !!form.machine) &&
          pick(
            'machine',
            'Machine',
            or(inh.machine || s.default_machine, 'Default'),
            same(state.machines),
          )}
        {pick(
          'ship',
          'When a run is done',
          `Default (${ships[ship] ?? ship})`,
          Object.entries(ships),
        )}
        {pick(
          'free_at',
          'A run is busy until',
          `Default (${frees[text(inh.free_at) || (ship === 'false' ? 'idle' : 'pr')]})`,
          Object.entries(frees),
        )}
        <Input
          label="Busy runs, at most"
          id="editMaxOpen"
          inputMode="numeric"
          placeholder={text(inh.max_open) || '1'}
          value={form.max_open}
          onChange={(e) => set('max_open', e.target.value)}
        />
        <Input
          label="Open PRs and reports, at most"
          id="editMaxWaiting"
          inputMode="numeric"
          placeholder={text(inh.max_waiting) || '3'}
          value={form.max_waiting}
          onChange={(e) => set('max_waiting', e.target.value)}
        />
        {pick(
          'backoff',
          'While it finds nothing',
          `Default (${inh.backoff ? 'run less often' : 'keep to the schedule'})`,
          [
            ['true', 'Run less often'],
            ['false', 'Keep to the schedule'],
          ],
        )}
        <Input
          label="Check before each run"
          id="editCheck"
          placeholder={text(inh.check) || 'A shell command: exit 0 runs it'}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          value={form.check}
          onChange={(e) => set('check', e.target.value)}
        />
        {template || !s.prompt_file ? (
          <Input
            multiline
            autoGrow
            rows={4}
            label="Prompt"
            id="editPrompt"
            placeholder={text(inh.prompt)}
            value={form.prompt}
            onChange={(e) => set('prompt', e.target.value)}
          />
        ) : (
          <>
            <p className="hint" id="editPromptFile">
              {s.template
                ? `The prompt is in the template ${s.template}, for every repo that uses it.`
                : `The prompt is in ${s.prompt_file}.`}
            </p>
            {s.template && (
              <button
                type="button"
                className="link"
                id="editTemplate"
                onClick={() => editLoop(s.template!)}
              >
                Edit the template
              </button>
            )}
          </>
        )}
        <Failure text={action.error} />
        <Button
          type="submit"
          className="primary"
          id="editSave"
          isPending={action.busy}
        >
          Save
        </Button>
        {template &&
          (s.used_by?.length ? (
            <small className="hint">
              To remove it, first remove the loops that use it.
            </small>
          ) : (
            <button
              type="button"
              className="link danger"
              id="editRemove"
              onClick={() => void action.run(remove)}
            >
              <LuTrash2 />
              Remove template
            </button>
          ))}
      </fieldset>
    </form>
  );
}
