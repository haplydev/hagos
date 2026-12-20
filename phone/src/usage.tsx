import { ProgressBar } from '@devmoods/ui';
import { type CSSProperties } from 'react';
import { LuGauge } from 'react-icons/lu';

import { api, type RequestError, usePoll } from './api';

// GET /api/usage: this machine's plan limits, as hagos usage and the Mac
// app show them.
export interface Usage {
  plans: UsagePlan[];
  hint: string;
}
export interface UsagePlan {
  tool: string;
  title: string;
  status: string;
  limited: boolean;
  seen?: number;
  windows: UsageWindow[];
}
export interface UsageWindow {
  name: string;
  title: string;
  used: number;
  resetsAt?: number;
}

const str = (v: unknown) => (typeof v === 'string' ? v : '');
// Go writes a time it does not have as year 1.
function time(v: unknown) {
  const t = Date.parse(str(v));
  return Number.isFinite(t) && t > Date.UTC(2000, 0) ? t : undefined;
}
const list = (v: unknown): Record<string, unknown>[] =>
  Array.isArray(v) ? v.filter((x) => x && typeof x === 'object') : [];

// An older or broken hub must not break the dashboard: take only what has
// the right shape.
export function parseUsage(data: unknown): Usage {
  const d = (data && typeof data === 'object' ? data : {}) as Record<
    string,
    unknown
  >;
  return {
    plans: list(d.plans).map((p) => ({
      tool: str(p.tool),
      title: str(p.title) || str(p.tool),
      status: str(p.status),
      limited: p.limited === true,
      seen: time(p.seen),
      windows: list(p.windows).map((w) => ({
        name: str(w.name),
        title: str(w.title) || str(w.name),
        used:
          typeof w.used === 'number' && Number.isFinite(w.used) ? w.used : 0,
        resetsAt: time(w.resetsAt),
      })),
    })),
    hint: str(d.hint),
  };
}

async function readUsage(signal: AbortSignal) {
  return parseUsage(await api<unknown>('api/usage', undefined, 10000, signal));
}

// The hub keeps the limits for 30 seconds: reading them takes about a
// second. A hub from before /api/usage answers 404: then stop asking.
export function usageDelay(eink: boolean) {
  return (_: Usage | undefined, err?: RequestError) =>
    err?.status === 404 ? undefined : eink || err ? 60000 : 30000;
}

export function useUsage(active: boolean, eink: boolean) {
  return usePoll(active, readUsage, usageDelay(eink));
}

// When a limit resets, short, as hagos usage writes it: 16:00 today,
// Thu 12:00 within a week, else 2 Dec, 14:05.
export function shortWhen(t: number, now = Date.now()) {
  const d = new Date(t);
  const hm = { hour: '2-digit', minute: '2-digit' } as const;
  if (d.toDateString() === new Date(now).toDateString()) {
    return d.toLocaleTimeString('en-GB', hm);
  }
  if (Math.abs(t - now) < 6 * 864e5) {
    return d.toLocaleString('en-GB', { weekday: 'short', ...hm });
  }
  return d.toLocaleString('en-GB', { month: 'short', day: 'numeric', ...hm });
}

// What is used now, in percent, 0 to 999: a window that started over since
// the limits were seen has nothing used yet.
function usedNow(w: UsageWindow, now: number) {
  if (w.resetsAt !== undefined && w.resetsAt < now) {
    return 0;
  }
  return Math.min(Math.max(w.used, 0), 999);
}

// Green, then yellow from 70%, red from 90%, as in hagos usage.
const level = (used: number) =>
  used >= 90 ? 'full' : used >= 70 ? 'high' : 'ok';

// The length of a window named like 5h or 7d, for sorting. Names it does
// not know go last.
function minutes(name: string) {
  const m = /^(\d+)([dhm])$/.exec(name);
  if (!m) {
    return Infinity;
  }
  return Number(m[1]) * { d: 1440, h: 60, m: 1 }[m[2] as 'd' | 'h' | 'm'];
}

// The windows of all plans, shortest first: the columns, as in the Mac app.
// A plan without one of them shows a dash there.
export function usageColumns(plans: UsagePlan[]) {
  const seen = new Map<string, string>();
  for (const p of plans) {
    for (const w of p.windows) {
      if (!seen.has(w.name)) {
        seen.set(w.name, w.title);
      }
    }
  }
  return [...seen]
    .map(([name, title]) => ({ name, title }))
    .sort(
      (a, b) =>
        minutes(a.name) - minutes(b.name) ||
        (a.name < b.name ? -1 : a.name > b.name ? 1 : 0),
    );
}

export function UsageSection({ usage }: { usage?: Usage }) {
  if (!usage || (!usage.plans.length && !usage.hint)) {
    return null;
  }
  const now = Date.now();
  const columns = usageColumns(usage.plans);
  return (
    <section id="usage">
      <h2 className="sectionTitle">
        <LuGauge />
        Usage
      </h2>
      {!!usage.plans.length && (
        <div className="list card">
          {usage.plans.map((p) => (
            <div className="plan" key={`${p.tool}\0${p.title}`}>
              <div className="line">
                <strong className="fill truncate" title={p.title}>
                  {p.title}
                </strong>
                {p.status ? (
                  <small className={p.limited ? 'bad' : 'blocked'}>
                    {p.status}
                  </small>
                ) : (
                  p.seen !== undefined && (
                    <small>seen {shortWhen(p.seen, now)}</small>
                  )
                )}
              </div>
              {!!p.windows.length && (
                <div
                  className="windows"
                  style={{ '--columns': columns.length } as CSSProperties}
                >
                  {columns.map((c) => {
                    const w = p.windows.find((x) => x.name === c.name);
                    if (!w) {
                      return (
                        <div
                          className="window none"
                          key={c.name}
                          aria-label={`No ${c.title} limit`}
                        >
                          –
                        </div>
                      );
                    }
                    const used = usedNow(w, now);
                    const reset = w.resetsAt !== undefined && w.resetsAt < now;
                    return (
                      <div
                        className="window"
                        data-level={level(used)}
                        key={c.name}
                      >
                        <div className="line">
                          <span className="fill truncate">{w.title}</span>
                          <strong>{Math.round(used)}%</strong>
                        </div>
                        <ProgressBar
                          value={Math.min(used, 100) / 100}
                          aria-label={`${w.title} limit`}
                        />
                        <small>
                          {reset
                            ? 'reset since'
                            : w.resetsAt !== undefined
                              ? `resets ${shortWhen(w.resetsAt, now)}`
                              : '\u00a0'}
                        </small>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          ))}
        </div>
      )}
      {usage.hint && <small className="usageHint">{usage.hint}</small>}
    </section>
  );
}
