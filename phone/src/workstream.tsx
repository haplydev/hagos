import { Button } from '@devmoods/ui';
import { useMemo, useState } from 'react';
import {
  LuArrowUpRight,
  LuChevronRight,
  LuFolderGit2,
  LuHardDrive,
  LuLoaderCircle,
  LuPlay,
} from 'react-icons/lu';

import { AgentRow, PRTag, Status, StreamStatus } from './agents';
import { api, einkPollMs, RequestError, useAction, usePoll } from './api';
import { MediaContext } from './media';
import {
  agentLink,
  int,
  statuses,
  webURL,
  type Agent,
  type Piece,
  type WorkstreamPlan,
} from './model';
import { Page } from './navigation';
import { StreamReposSheet } from './newstream';
import { useVisible } from './platform';
import { Zoom, type Picture } from './reader';
import { richText } from './richtext';
import { Failure, RefreshButton, useHub, useUI } from './ui';

const prNumber = (url?: string) =>
  Number(/\/pull\/(\d+)/.exec(url ?? '')?.[1] ?? 0);

// One piece. It opens its agent, and once that is gone its PR.
function PieceRow({ piece: p, agent }: { piece: Piece; agent?: Agent }) {
  const pr = webURL(p.pr);
  const status = agent?.status ?? p.status;
  const failed = p.status === 'failed';
  const body = (
    <div className="fill">
      <strong>{p.name || `Queued #${int(p.queue ?? 0)}`}</strong>
      {p.task && <div className="desc clamp">{p.task}</div>}
      <div className="meta">
        {statuses.has(status) ? (
          <Status status={status} />
        ) : (
          <span className={`tag ${failed ? 'danger' : ''}`}>{status}</span>
        )}
        <PRTag
          number={agent?.prNumber || prNumber(p.pr)}
          status={agent?.prStatus || p.prState}
        />
      </div>
      {p.waits && <div className="why">{p.waits}</div>}
      <small className="branch">
        <span>
          <LuFolderGit2 />
          {p.repo}
        </span>
        {p.machine && (
          <span>
            <LuHardDrive />
            {p.machine}
          </span>
        )}
      </small>
    </div>
  );

  if (agent) {
    return (
      <a className="row piece" href={agentLink(agent.pane)}>
        {body}
        <LuChevronRight className="chevron" />
      </a>
    );
  }
  if (pr) {
    return (
      <a
        className="row piece"
        href={pr}
        target="_blank"
        rel="noopener noreferrer"
      >
        {body}
        <LuArrowUpRight className="chevron" />
      </a>
    );
  }
  return <div className="row piece">{body}</div>;
}

// The page of a workstream: the lead, its plan with your go, the pieces and
// the repos. You talk to the lead on its own page, one tap away.
export function WorkstreamPage({
  name,
  active,
  ready,
}: {
  name: string;
  active: boolean;
  // The hub has answered, so what is not in the state is not there.
  ready: boolean;
}) {
  const { state, eink, refresh } = useHub();
  const { ask, toast, fail } = useUI();
  const action = useAction(fail);
  const base = `api/workstreams/${encodeURIComponent(name)}`;
  const look = usePoll(
    useVisible() && active,
    async (signal) => {
      const data = await api<WorkstreamPlan>(base, undefined, 10000, signal);
      if (!data || typeof data !== 'object') {
        throw new RequestError('Invalid response from your Mac');
      }
      return data;
    },
    eink ? einkPollMs : 4000,
  );
  const { data: wrote, error } = look;

  const stream = state.workstreams.find((w) => w.name === name);
  const agents = state.agents.filter((a) => a.workstream === name);
  const leads = agents.filter((a) => a.lead);
  const lead = leads[0];
  // The plan can show pictures from the lead's folder.
  const [zoom, setZoom] = useState<Picture>();
  const [repos, setRepos] = useState(false);
  const pane = lead?.pane ?? '';
  const media = useMemo(() => ({ pane, zoom: setZoom }), [pane]);
  const status = wrote?.status ?? stream?.status;
  const planning = status === 'planning';
  const busy = lead?.status === 'working' || lead?.status === 'blocked';

  async function go() {
    if (
      !wrote?.at ||
      !(await ask(
        'Say go to the plan?',
        'The lead starts an agent for each piece, in the repos of the plan.',
        'Go',
      ))
    ) {
      return;
    }

    try {
      const done = await api(`${base}/go`, { plan: wrote.at }, 45000);
      toast(done.message);
    } finally {
      void look.refresh();
      void refresh();
    }
  }

  // Before your go the plan is what you came for. After it, it is folded
  // under the pieces.
  const planText = wrote?.plan && (
    <>
      <div className="planText">{richText(wrote.plan)}</div>
      {wrote.truncated && (
        <p className="hint">Cut short. The lead’s folder has the rest.</p>
      )}
    </>
  );
  const plan = !planText ? (
    wrote && planning && <p className="hint">The lead has no plan yet.</p>
  ) : planning ? (
    <>
      <h2 className="sectionTitle">Plan</h2>
      <div className="card plan">
        {planText}
        <p className="hint" id="goWhy">
          {!busy
            ? 'Nothing starts before you say go. To change the plan, tell the lead.'
            : lead.status === 'working'
              ? 'The lead still works on it.'
              : 'The lead asks you something first.'}
        </p>
        <div className="planActions">
          {lead && (
            <a className="link" href={agentLink(lead.pane)}>
              Tell the lead
            </a>
          )}
          <Button
            id="go"
            className="primary"
            aria-describedby="goWhy"
            disabled={busy || !!error || action.busy}
            onClick={() => action.run(go)}
          >
            {action.busy ? <LuLoaderCircle className="spin" /> : <LuPlay />}
            Go
          </Button>
        </div>
      </div>
    </>
  ) : (
    <details className="card plan planFold">
      <summary>Plan</summary>
      {planText}
    </details>
  );

  return (
    <Page
      id="workstreamView"
      title={name}
      sub={
        stream ? (
          <StreamStatus stream={stream} />
        ) : status === 'ended' ? (
          'This workstream has ended.'
        ) : (
          !ready && 'Loading…'
        )
      }
      actions={
        eink && (
          <RefreshButton
            label="Refresh workstream"
            refresh={async () => {
              await Promise.all([look.refresh(), refresh()]);
            }}
          />
        )
      }
    >
      <div className="scroll">
        <MediaContext value={media}>
          <div className="wrap">
            <Failure text={error?.message} retry={() => look.refresh()} />
            {stream && <p className="goal">{stream.goal}</p>}
            {stream?.waits && <p className="hint">Waits for {stream.waits}</p>}

            {stream && (
              <>
                <h2 className="sectionTitle">Lead</h2>
                <div className="card list">
                  {leads.map((a) => (
                    <AgentRow key={a.pane} agent={a} />
                  ))}
                  {!lead && (
                    <p className="row noLead">
                      The lead’s agent has stopped.{' '}
                      {stream.leadFull
                        ? 'The Mac is full. Hagos starts it again when there is room. '
                        : stream.leadReturns &&
                          'Hagos starts it again when something happens to a piece. '}
                      To start it {stream.leadReturns ? 'now' : 'again'}, run
                      this on the Mac:{' '}
                      <code>
                        {stream.leadCommand ??
                          `hagos --repo workstreams -b ${name}`}
                      </code>
                    </p>
                  )}
                </div>
              </>
            )}

            {planning && plan}

            {stream && stream.pieces.length > 0 && (
              <>
                <h2 className="sectionTitle">
                  Pieces <span>{stream.pieces.length}</span>
                </h2>
                <div className="card list" id="pieces">
                  {stream.pieces.map((p) => (
                    <PieceRow
                      key={`${p.machine ?? ''}|${p.repo}|${p.name ?? ''}|${p.queue ?? ''}`}
                      piece={p}
                      agent={agents.find((a) => a.pane === p.pane)}
                    />
                  ))}
                </div>
              </>
            )}

            {stream && (stream.repos.length > 0 || state.changeRepos) && (
              <>
                <h2 className="sectionTitle">
                  Repos
                  {state.changeRepos && (
                    <button
                      type="button"
                      id="changeRepos"
                      className="link"
                      aria-label="Change the repos"
                      onClick={() => setRepos(true)}
                    >
                      Change
                    </button>
                  )}
                </h2>
                <p className="goal">{stream.repos.join(', ') || 'None yet.'}</p>
              </>
            )}

            {!planning && plan}

            {wrote?.notes && (
              <>
                <h2 className="sectionTitle">Notes of the lead</h2>
                <div className="card plan">
                  <div className="planText">{richText(wrote.notes)}</div>
                </div>
              </>
            )}
          </div>
        </MediaContext>
      </div>
      {repos && (
        <StreamReposSheet
          name={name}
          close={() => setRepos(false)}
          changed={() => void refresh()}
        />
      )}
      {zoom && <Zoom picture={zoom} close={() => setZoom(undefined)} />}
    </Page>
  );
}
