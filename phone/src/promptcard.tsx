import { useState, type ReactNode } from 'react';
import { type IconType } from 'react-icons';
import {
  LuChevronRight,
  LuCircleX,
  LuFileDiff,
  LuGitPullRequest,
  LuListChecks,
  LuMessageSquareText,
  LuMousePointerClick,
  LuSearchCheck,
} from 'react-icons/lu';

import { int, webURL } from './model';
import { richText } from './richtext';
import { atEnd } from './ui';

// A prompt Hagos wrote, as a card in the Chat tab: what it is about (the
// comments on the PR, the reviewer's findings, ...) comes first, and the
// instructions to the agent are folded under it. The hub reads the file the
// prompt names (cmd/hagos/chatcard.go).

export interface Card {
  kind: string;
  // A task: what you asked for. A review: the verdict.
  text?: string;
  url?: string;
  // The branch the PR has merge conflicts with.
  base?: string;
  items?: Item[];
  // How many items the hub left out.
  more?: number;
}
interface Item {
  title: string;
  severity?: string;
  where?: string;
  text?: string;
  truncated?: boolean;
  url?: string;
}

const icons: Record<string, IconType> = {
  feedback: LuMessageSquareText,
  checks: LuCircleX,
  review: LuSearchCheck,
  self_review: LuListChecks,
  pr_text: LuGitPullRequest,
  picks: LuMousePointerClick,
  comments: LuFileDiff,
};

const str = (v: unknown) => (typeof v === 'string' ? v : '');

// The card of a message, or undefined when it has none this app can show
// (a newer Hagos on another machine may send other kinds). It is untrusted,
// also from the cache: only strings pass, and links are checked where they
// are shown.
export function cardOf(card: unknown): Card | undefined {
  if (!card || typeof card !== 'object') {
    return undefined;
  }
  const c = card as Card;
  const kind = str(c.kind);
  if (kind !== 'task' && !Object.hasOwn(icons, kind)) {
    return undefined;
  }

  const items = (Array.isArray(c.items) ? c.items : [])
    .filter((it) => !!it && typeof it === 'object')
    .map((it) => ({
      title: str(it.title),
      severity: str(it.severity),
      where: str(it.where),
      text: str(it.text),
      truncated: it.truncated === true,
      url: str(it.url),
    }));
  return {
    kind,
    text: str(c.text),
    url: str(c.url),
    base: str(c.base),
    items,
    more: Math.max(0, int(c.more ?? 0)),
  };
}

const count = (n: number, one: string, many = `${one}s`) =>
  `${n} ${n === 1 ? one : many}`;

function title({ kind, base, items = [], more = 0 }: Card) {
  const n = items.length + more;
  switch (kind) {
    case 'checks':
      return n ? count(n, 'failed check') : 'Failed checks';
    case 'review':
      return n ? count(n, 'review finding') : 'Review';
    case 'self_review':
      return 'Self review';
    case 'pr_text':
      return 'Pull request text';
    case 'picks':
      return n ? `${count(n, 'note')} on the app` : 'Notes on the app';
    case 'comments':
      return n ? `${count(n, 'comment')} on the diff` : 'Comments on the diff';
    default: {
      const comments = n ? count(n, 'PR comment') : '';
      if (!base) {
        return comments || 'About the pull request';
      }
      return comments
        ? `${comments} and merge conflicts with ${base}`
        : `Merge conflicts with ${base}`;
    }
  }
}

function lead({ kind, text }: Card) {
  switch (kind) {
    case 'self_review':
      return 'Hagos asked the agent to check its own change before the PR opens.';
    case 'pr_text':
      return 'Hagos asked the agent to write the title and text of the PR.';
    default:
      return text;
  }
}

// Something to unfold in the thread. The summary stays in place while the
// thread grows.
export function Fold({
  label,
  className = '',
  setStick,
  children,
}: {
  label: string;
  className?: string;
  setStick: (stick: boolean) => void;
  children: ReactNode;
}) {
  return (
    <details
      className={`fold ${className}`.trim()}
      onToggle={(e) => {
        const view = e.currentTarget.closest<HTMLElement>('[role=log]');
        if (view) {
          setStick(atEnd(view));
        }
      }}
    >
      <summary onClick={() => setStick(false)}>
        <LuChevronRight />
        {label}
      </summary>
      {children}
    </details>
  );
}

// The text of an item. A long one shows its start until you tap.
function ItemText({
  item,
  setStick,
}: {
  item: Item;
  setStick: (stick: boolean) => void;
}) {
  const [open, setOpen] = useState(false);
  const text = item.text!;
  const long = text.length > 320 || text.split('\n').length > 7;

  return (
    <>
      <div className={`text${long && !open ? ' short' : ''}`}>
        {richText(text)}
      </div>
      {item.truncated && (open || !long) && (
        <div className="cut">Cut short.</div>
      )}
      {long && (
        <button
          className="link"
          aria-expanded={open}
          onClick={() => {
            setStick(false);
            setOpen(!open);
          }}
        >
          {open ? 'Show less' : 'Show all'}
        </button>
      )}
    </>
  );
}

function Link({ url, children }: { url?: string; children: ReactNode }) {
  const href = webURL(url);
  return href ? (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  ) : (
    children
  );
}

export function PromptCard({
  card,
  text,
  truncated,
  at,
  time,
  setStick,
}: {
  card: Card;
  // The prompt as the agent got it.
  text: string;
  truncated?: boolean;
  at?: string;
  time: string;
  setStick: (stick: boolean) => void;
}) {
  const Icon = icons[card.kind];
  const intro = lead(card);
  const pr = /\/pull\/(\d+)$/.exec(card.url ?? '')?.[1];

  return (
    <section className="promptCard">
      <header>
        <Icon aria-hidden />
        <h3>
          {title(card)}
          {pr && (
            <>
              {' · '}
              <Link url={card.url}>#{pr}</Link>
            </>
          )}
        </h3>
        {time && <time dateTime={at}>{time}</time>}
      </header>
      {intro && <div className="lead text">{richText(intro)}</div>}
      {!!card.items?.length && (
        <ol>
          {card.items.map((item, i) => (
            // oxlint-disable-next-line react/no-array-index-key -- The items of a prompt never change.
            <li key={i}>
              <h4>
                {item.severity && (
                  <span className={`severity ${item.severity}`}>
                    {item.severity}
                  </span>
                )}
                <Link url={item.url}>{item.title}</Link>
              </h4>
              {item.where && <div className="where">{item.where}</div>}
              {item.text && <ItemText item={item} setStick={setStick} />}
            </li>
          ))}
          {!!card.more && (
            <li className="cut">
              {card.more === 1
                ? '1 more is not shown.'
                : `${card.more} more are not shown.`}
            </li>
          )}
        </ol>
      )}
      {text && (
        <Fold label="Instructions to the agent" setStick={setStick}>
          <div className="text">{richText(text)}</div>
          {truncated && <div className="cut">Cut short.</div>}
        </Fold>
      )}
    </section>
  );
}
