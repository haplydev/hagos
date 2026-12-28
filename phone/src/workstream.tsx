import {
  Button,
  ListGroup,
  ListGroupItem,
  MobilePage,
  type MobilePageProps,
  Segment,
  SegmentedControl,
  useHaptic,
  useStickToEnd,
} from '@devmoods/ui';
import {
  useCallback,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type Ref,
} from 'react';
import {
  LuArrowUpRight,
  LuFolderGit2,
  LuHardDrive,
  LuListChecks,
  LuLoaderCircle,
  LuMessagesSquare,
  LuPlay,
} from 'react-icons/lu';

import { useAgentActions } from './agentactions';
import { AgentRow, PRTag, Status, StreamStatus } from './agents';
import { api, einkPollMs, RequestError, useAction, usePoll } from './api';
import { ChatView } from './chat';
import { useGone } from './laststate';
import { MediaContext } from './media';
import {
  agentLink,
  int,
  needsYou,
  statuses,
  webURL,
  type Agent,
  type Piece,
  type Workstream,
  type WorkstreamPlan,
} from './model';
import { StreamReposSheet } from './newstream';
import { useOutbox, type Sent } from './outbox';
import { useVisible } from './platform';
import { Zoom, type Picture } from './reader';
import { richText } from './richtext';
import { openTerminal, Reply, useChat, type Writer } from './terminal';
import {
  Failure,
  RefreshButton,
  SheetSlot,
  Tag,
  useHub,
  usePage,
  useUI,
} from './ui';

const prNumber = (url?: string) =>
  Number(/\/pull\/(\d+)/.exec(url ?? '')?.[1] ?? 0);

// One piece. It opens its agent, and once that is gone its PR.
function PieceRow({ piece: p, agent }: { piece: Piece; agent?: Agent }) {
  const actions = useAgentActions(agent, true);
  const pr = webURL(p.pr);
  const status = agent?.status ?? p.status;
  const failed = p.status === 'failed';

  const content = {
    className: 'piece',
    title: <strong>{p.name || `Queued #${int(p.queue ?? 0)}`}</strong>,
    description: p.task && <div className="desc clamp">{p.task}</div>,
    children: (
      <>
        <div className="meta">
          {statuses.has(status) ? (
            <Status status={status} />
          ) : (
            <Tag className={failed ? 'danger' : ''}>{status}</Tag>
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
      </>
    ),
  };

  if (agent) {
    return (
      <ListGroupItem
        as="a"
        href={agentLink(agent.pane)}
        marker={needsYou(agent) ? 'warning' : undefined}
        chevron
        actions={actions}
        {...content}
      />
    );
  }
  if (pr) {
    return (
      <ListGroupItem
        as="a"
        href={pr}
        target="_blank"
        rel="noopener noreferrer"
        end={<LuArrowUpRight className="chevron" />}
        {...content}
      />
    );
  }
  return <ListGroupItem as="div" {...content} />;
}

// The two tabs of the page: the chat with the lead, and the work.
type View = 'chat' | 'work';

// Loads the chat again, for the page's Refresh button (e-ink).
interface Refresher {
  refresh: () => Promise<void>;
}

// The page while the lead runs: its chat, with the rest of the page (children)
// as the other tab. page is what MobilePage gets, with or without a lead. The
// box to write to the lead is under both, so you can read the plan while you
// write what to change.
function WithLead({
  ref,
  page,
  lead,
  stream,
  planning,
  active,
  view,
  setView,
  zoom,
  children,
}: {
  ref: Ref<Refresher>;
  page: MobilePageProps;
  lead: Agent;
  stream: Workstream;
  planning: boolean;
  active: boolean;
  view: View;
  setView: (view: View) => void;
  zoom: (picture: Picture) => void;
  children: ReactNode;
}) {
  const { eink } = useHub();
  const output = useRef<HTMLDivElement>(null);
  const { atEnd, scrollToEnd } = useStickToEnd(output, {
    behavior: eink ? 'instant' : 'smooth',
  });
  const haptic = useHaptic();
  const { pane } = lead;
  const talking = view === 'chat';
  const chat = useChat(pane, useVisible() && active && talking, !active);
  const load = chat.refresh;
  const outbox = useOutbox(pane, lead.name);
  const reply = useRef<Writer>(null);
  const edit = useCallback((e: Sent) => reply.current?.putBack(e), []);
  useImperativeHandle(ref, () => ({ refresh: () => load() }), [load]);
  const status = (talking && chat.data?.status) || lead.status;

  return (
    <MobilePage
      {...page}
      toolbar={
        <Reply
          ref={reply}
          pane={pane}
          agent={lead}
          stopped={false}
          status={status}
          stream={stream.name}
          under={!active}
          bubbles={talking}
          wrote={() => {
            setView('chat');
            scrollToEnd();
          }}
          // From the other tab the chat starts to load first.
          sent={() => void window.setTimeout(() => void load(), 500)}
        />
      }
    >
      <div className="modes">
        <SegmentedControl
          aria-label="Show"
          size="s"
          fullWidth
          value={view}
          onChange={(v) => {
            setView(v as View);
            haptic('selection');
          }}
        >
          <Segment value="chat" className="chatMode">
            <span className="mode">
              <LuMessagesSquare />
              Chat
            </span>
          </Segment>
          <Segment value="work" className="workMode">
            <span className="mode">
              <LuListChecks />
              {planning ? 'Plan' : 'Work'}
            </span>
          </Segment>
        </SegmentedControl>
      </div>
      {talking ? (
        <ChatView
          id="leadMessages"
          pane={pane}
          chat={chat.data}
          outbox={outbox}
          missing={chat.missing}
          machine={lead.machine}
          loading
          status={status}
          view={output}
          atEnd={atEnd}
          scrollToEnd={scrollToEnd}
          zoom={zoom}
          terminal={() => openTerminal(pane)}
          edit={edit}
        />
      ) : (
        children
      )}
      {talking && stream.go && (
        <button className="goNote" onClick={() => setView('work')}>
          The plan waits for your go. <b>Show the plan</b>
        </button>
      )}
      {talking && chat.error && chat.missing === undefined && (
        <button className="pollNote" onClick={() => chat.refresh()}>
          {chat.error.message} · Retrying
        </button>
      )}
    </MobilePage>
  );
}

// The page of a workstream: the chat with the lead first, as that is what you
// use, and its plan with your go, the pieces and the repos.
export function WorkstreamPage({
  name,
  active,
  complete,
}: {
  name: string;
  active: boolean;
  // The state is new, so what is not in it is not there. Else the lead can be
  // missing from it and still run.
  complete: boolean;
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
  const noStream = useGone(!!stream, complete);
  const noLead = useGone(!!lead, complete && !!stream);
  const chat = useRef<Refresher>(null);
  // Set once we know the workstream, so a new plan or a new lead does not
  // change the tab while you read.
  const [view, setView] = useState<View>();
  if (stream && (lead || noLead) && (!view || (view === 'chat' && !lead))) {
    setView(lead && !stream.go ? 'chat' : 'work');
  }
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
            ? 'Nothing starts before you say go. To change the plan, write to the lead.'
            : lead.status === 'working'
              ? 'The lead still works on it.'
              : 'The lead asks you something first.'}
        </p>
        <div className="planActions">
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

  const work = (
    <div className="scroll">
      <MediaContext value={media}>
        <div className="wrap">
          <Failure text={error?.message} retry={() => look.refresh()} />
          {stream && <p className="goal">{stream.goal}</p>}
          {stream?.waits && <p className="hint">Waits for {stream.waits}</p>}

          {stream && (
            <>
              <h2 className="sectionTitle">Lead</h2>
              <ListGroup as="div">
                {leads.map((a) => (
                  <AgentRow key={a.pane} agent={a} inPage />
                ))}
                {!lead && !noLead && (
                  <ListGroupItem as="p">Loading…</ListGroupItem>
                )}
                {noLead && (
                  <ListGroupItem as="p" className="noLead">
                    The lead’s agent has stopped.{' '}
                    {stream.leadFull
                      ? 'The Mac is full. Hagos starts it again when there is room. '
                      : stream.leadReturns &&
                        'Hagos starts it again when something happens to a piece. '}
                    To start it {stream.leadReturns ? 'now' : 'again'}, run this
                    on the Mac:{' '}
                    <code>
                      {stream.leadCommand ??
                        `hagos --repo workstreams -b ${name}`}
                    </code>
                  </ListGroupItem>
                )}
              </ListGroup>
            </>
          )}

          {planning && plan}

          {stream && stream.pieces.length > 0 && (
            <>
              <h2 className="sectionTitle">
                Pieces <span>{stream.pieces.length}</span>
              </h2>
              <ListGroup as="div" id="pieces">
                {stream.pieces.map((p) => (
                  <PieceRow
                    key={`${p.machine ?? ''}|${p.repo}|${p.name ?? ''}|${p.queue ?? ''}`}
                    piece={p}
                    agent={agents.find((a) => a.pane === p.pane)}
                  />
                ))}
              </ListGroup>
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
  );

  const page = {
    ...usePage(),
    id: 'workstreamView',
    scroll: 'content',
    title: name,
    subtitle: (
      <div className="sub">
        {stream ? (
          <StreamStatus stream={stream} />
        ) : status === 'ended' ? (
          'This workstream has ended.'
        ) : (
          !noStream && 'Loading…'
        )}
      </div>
    ),
    end: eink && (
      <RefreshButton
        label="Refresh workstream"
        refresh={async () => {
          await Promise.all([
            look.refresh(),
            refresh(),
            chat.current?.refresh(),
          ]);
        }}
      />
    ),
  } as const;

  return (
    <>
      {lead && stream && view ? (
        <WithLead
          key={lead.pane}
          ref={chat}
          page={page}
          lead={lead}
          stream={stream}
          planning={planning}
          active={active}
          view={view}
          setView={setView}
          zoom={setZoom}
        >
          {work}
        </WithLead>
      ) : (
        <MobilePage {...page}>{work}</MobilePage>
      )}
      <SheetSlot value={repos}>
        {() => (
          <StreamReposSheet
            name={name}
            close={() => setRepos(false)}
            changed={() => void refresh()}
          />
        )}
      </SheetSlot>
      <Zoom picture={zoom} close={() => setZoom(undefined)} />
    </>
  );
}
