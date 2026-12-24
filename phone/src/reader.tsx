import { useLayoutEffect, useRef, useState } from 'react';
import { LuArrowUpRight, LuFileDiff, LuX } from 'react-icons/lu';

import { PRTag } from './agents';
import { api, usePoll } from './api';
import { MergeBox } from './merge';
import { agentPath, diffLink, int, webURL, type PR } from './model';
import { Page } from './navigation';
import { calm, useVisible } from './platform';
import { Failure } from './ui';

export interface Picture {
  src: string;
  alt: string;
}
const identity = { scale: 1, x: 0, y: 0 };
interface Point {
  x: number;
  y: number;
}
function position(t: React.TouchList) {
  const a = t[0],
    b = t[1] || a;
  return {
    x: (a.clientX + b.clientX - innerWidth) / 2,
    y: (a.clientY + b.clientY - innerHeight) / 2,
    d: Math.max(1, Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)),
  };
}

// Keep the point under the fingers fixed as their separation changes.
// Write transforms directly during a gesture, without rerendering the page.
export function Zoom({
  picture,
  close,
}: {
  picture: Picture;
  close: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const img = useRef<HTMLImageElement>(null);
  const z = useRef(identity);
  const gesture = useRef<{
    origin: ReturnType<typeof position>;
    from: typeof identity;
  } | null>(null);
  const tap = useRef(0);
  useLayoutEffect(() => {
    const el = dialog.current!;
    el.showModal();
    return () => el.close();
  }, []);
  function draw(
    scale: number,
    p: Point,
    from = z.current,
    origin = p,
    smooth = false,
  ) {
    const el = img.current!;
    const mx = Math.max(0, (el.offsetWidth * scale - innerWidth) / 2);
    const my = Math.max(0, (el.offsetHeight * scale - innerHeight) / 2);
    const x = Math.min(
      mx,
      Math.max(-mx, p.x - ((origin.x - from.x) * scale) / from.scale),
    );
    let y = p.y - ((origin.y - from.y) * scale) / from.scale;
    if (scale !== 1 || from.scale !== 1 || smooth) {
      y = Math.min(my, Math.max(-my, y));
    }
    z.current = { x, y, scale };
    el.style.transition = smooth && !calm() ? 'transform .24s ease-out' : '';
    el.style.transform = `translate(${x}px,${y}px) scale(${scale})`;
    dialog.current!.style.backgroundColor = `rgba(0,0,0,${scale === 1 ? Math.max(0.35, 1 - Math.abs(y) / 300) : 1})`;
  }

  function begin(e: React.TouchEvent) {
    gesture.current = { origin: position(e.touches), from: z.current };
  }

  function move(e: React.TouchEvent) {
    if (!gesture.current) {
      return;
    }
    const { origin, from } = gesture.current;
    const p = position(e.touches);
    const scale = Math.min(6, Math.max(1, (from.scale * p.d) / origin.d));
    draw(scale, p, from, origin);
  }

  function end(e: React.TouchEvent) {
    if (e.touches.length) {
      begin(e);
      return;
    }
    gesture.current = null;
    if (z.current.scale !== 1) {
      return;
    }
    if (e.type !== 'touchcancel' && Math.abs(z.current.y) > 90) {
      close();
    } else {
      draw(1, identity, identity, identity, true);
    }
  }
  return (
    // oxlint-disable-next-line jsx-a11y/click-events-have-key-events -- Tap gestures supplement Escape and the Close button.
    <dialog
      id="zoom"
      aria-label="Image"
      ref={dialog}
      onCancel={close}
      onTouchStart={begin}
      onTouchMove={move}
      onTouchEnd={end}
      onTouchCancel={end}
      onClick={(e) => {
        if (e.target !== img.current) {
          close();
          return;
        }
        const now = Date.now();
        if (now - tap.current > 300) {
          tap.current = now;
          return;
        }
        tap.current = 0;
        const p = {
          x: e.clientX - innerWidth / 2,
          y: e.clientY - innerHeight / 2,
        };
        draw(z.current.scale > 1 ? 1 : 2.5, p, z.current, p, true);
      }}
    >
      <img ref={img} src={picture.src} alt={picture.alt} />
      <button className="icon" aria-label="Close image">
        <LuX />
      </button>
    </dialog>
  );
}

// PR HTML can come from another machine. Parse in an inert template (no
// image or iframe requests), then keep only GitHub prose and media. Never
// reparse the result, and keep IDs and class names out of the app itself.
const tags = new Set(
  'a b blockquote br code dd del details div dl dt em h1 h2 h3 h4 h5 h6 hr i img input ins kbd li mark markdown-accessiblity-table ol p picture pre s samp small source span strong sub summary sup table tbody td tfoot th thead tr ul video'.split(
    ' ',
  ),
);
function clean(html: string) {
  const tpl = document.createElement('template');
  tpl.innerHTML = html;
  for (const el of tpl.content.querySelectorAll('*')) {
    const tag = el.localName;
    if (
      !tags.has(tag) ||
      el.namespaceURI !== 'http://www.w3.org/1999/xhtml' ||
      (tag === 'input' && el.getAttribute('type') !== 'checkbox')
    ) {
      el.remove();
      continue;
    }
    const attrs = new Map([...el.attributes].map((a) => [a.name, a.value]));

    for (const a of [...el.attributes]) {
      el.removeAttributeNode(a);
    }
    for (const name of [
      'alt',
      'title',
      'colspan',
      'rowspan',
      'start',
      'open',
    ]) {
      if (attrs.has(name)) {
        el.setAttribute(name, attrs.get(name)!);
      }
    }
    if (attrs.has('id')) {
      el.setAttribute('data-anchor', attrs.get('id')!);
    }
    const classes = attrs
      .get('class')
      ?.split(/\s+/)
      .filter((c) => /^pl-\w+$|^contains-task-list$/.test(c));
    if (classes?.length) {
      el.setAttribute('class', classes.join(' '));
    }
    if (tag === 'input') {
      el.setAttribute('type', 'checkbox');
      el.setAttribute('disabled', '');
      if (attrs.has('checked')) {
        el.setAttribute('checked', '');
      }
    }
    if (tag === 'video') {
      el.setAttribute('controls', '');
      el.setAttribute('playsinline', '');
    }
    if (tag === 'img') {
      el.setAttribute('loading', 'lazy');
    }
    const attr = tag === 'a' ? 'href' : 'src',
      url = attrs.get(attr);
    if (!url) {
      continue;
    }
    if (tag === 'a' && url.startsWith('#')) {
      el.setAttribute('href', url);
    } else if (webURL(url) || /^api\/agents\/[^/?#]+\/pr\/file\?/.test(url)) {
      el.setAttribute(attr, url);
      if (tag === 'a') {
        el.setAttribute('target', '_blank');
        el.setAttribute('rel', 'noopener noreferrer');
      }
    } else if (
      tag === 'img' &&
      /^data:image\/(?:png|jpeg|gif|webp);base64,/i.test(url)
    ) {
      el.setAttribute(attr, url);
    }
  }
  return tpl.content;
}
const prs = new Map<string, PR>();
export function Reader({ pane }: { pane: string }) {
  const [zoom, setZoom] = useState<Picture>();
  const body = useRef<HTMLElement>(null);
  const {
    data: pr,
    error,
    refresh,
  } = usePoll(
    useVisible(),
    async (signal) => {
      const data = await api<PR>(
        `${agentPath(pane)}/pr`,
        undefined,
        25000,
        signal,
      );
      if (!signal.aborted) {
        prs.delete(pane);
        prs.set(pane, data);
        if (prs.size > 12) {
          prs.delete(prs.keys().next().value!);
        }
      }
      return data;
    },
    undefined,
    prs.get(pane),
  );
  const html = pr ? pr.html || '<p><em>No description.</em></p>' : '';
  useLayoutEffect(() => {
    body.current!.replaceChildren(clean(html));
  }, [html]);
  return (
    <Page
      id="prView"
      title="Pull request"
      sub={
        pr && (
          <>
            <PRTag number={pr.number} status={pr.status} />
            {pr.draft && <span>Draft</span>}
            <span className="approved">+{int(pr.additions)}</span>
            <span className="danger">−{int(pr.deletions)}</span>
            <span>
              {int(pr.changedFiles)} {pr.changedFiles === 1 ? 'file' : 'files'}
            </span>
          </>
        )
      }
      actions={
        <div className="links">
          <a className="link" href={diffLink(pane)} aria-label="Show the diff">
            <LuFileDiff />
            Diff
          </a>
          {webURL(pr?.url) && (
            <a
              className="link"
              href={webURL(pr?.url)}
              target="_blank"
              rel="noopener noreferrer"
            >
              GitHub
              <LuArrowUpRight />
            </a>
          )}
        </div>
      }
    >
      <div className="scroll" id="prBody">
        <div className="wrap">
          <Failure text={error?.message} retry={() => refresh()} />
          {pr ? (
            <h2 className="prTitle">{String(pr.title)}</h2>
          ) : (
            !error && 'Loading…'
          )}
          {pr && pr.status !== 'merged' && pr.status !== 'closed' && (
            <MergeBox pane={pane} refresh={refresh} />
          )}
          {/* oxlint-disable-next-line jsx-a11y/click-events-have-key-events -- Delegate clicks from links and images in the sanitized PR. */}
          <article
            className="md"
            id="prText"
            ref={body}
            onClick={(e) => {
              const target = e.target as Element;
              if (
                target instanceof HTMLImageElement &&
                target.hasAttribute('src')
              ) {
                e.preventDefault();
                setZoom({
                  src: target.currentSrc || target.src,
                  alt: target.alt,
                });
                return;
              }
              const link = target.closest('a')?.getAttribute('href');
              if (!link?.startsWith('#')) {
                return;
              }
              e.preventDefault();
              let id;
              try {
                id = decodeURIComponent(link.slice(1));
              } catch {
                return;
              }
              const found = [
                ...e.currentTarget.querySelectorAll<HTMLElement>(
                  '[data-anchor]',
                ),
              ].find(
                (el) =>
                  el.dataset.anchor === id ||
                  el.dataset.anchor === `user-content-${id}`,
              );
              found?.scrollIntoView({ behavior: calm() ? 'auto' : 'smooth' });
            }}
          />
        </div>
      </div>
      {zoom && <Zoom picture={zoom} close={() => setZoom(undefined)} />}
    </Page>
  );
}
