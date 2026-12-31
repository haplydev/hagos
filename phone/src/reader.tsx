import { ImageLightbox, MobilePage } from '@devmoods/ui';
import { useLayoutEffect, useRef, useState } from 'react';
import { LuArrowUpRight, LuFileDiff } from 'react-icons/lu';

import { PRTag } from './agents';
import { api, usePoll } from './api';
import { MergeBox } from './merge';
import { agentPath, diffLink, int, webURL, type PR } from './model';
import { calm, useVisible } from './platform';
import { Failure, usePage } from './ui';

export interface Picture {
  src: string;
  alt: string;
}

// The picture you tapped, over the whole screen, until you close it.
export function Zoom({
  picture,
  close,
}: {
  picture?: Picture;
  close: () => void;
}) {
  // It stays while the viewer fades out.
  const [shown, setShown] = useState(picture);
  if (picture && picture !== shown) {
    setShown(picture);
  }

  return (
    <ImageLightbox
      open={!!picture}
      onClose={close}
      images={shown ? [shown] : []}
      currentImage={0}
      onImageChange={() => {}}
      zoom
    />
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
    <MobilePage
      {...usePage()}
      id="prView"
      title="Pull request"
      subtitle={
        pr && (
          <div className="sub">
            <PRTag number={pr.number} status={pr.status} />
            {pr.draft && <span>Draft</span>}
            <span className="approved">+{int(pr.additions)}</span>
            <span className="danger">−{int(pr.deletions)}</span>
            <span>
              {int(pr.changedFiles)} {pr.changedFiles === 1 ? 'file' : 'files'}
            </span>
          </div>
        )
      }
      end={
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
      <div className="wrap" id="prBody">
        <Failure text={error?.message} retry={() => refresh()} />
        {pr ? (
          <h2 className="prTitle">{String(pr.title)}</h2>
        ) : (
          !error && 'Loading…'
        )}
        {pr && pr.status !== 'merged' && pr.status !== 'closed' && (
          <MergeBox
            key={pr.head}
            pane={pane}
            pr={error ? undefined : pr}
            refresh={refresh}
          />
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
              ...e.currentTarget.querySelectorAll<HTMLElement>('[data-anchor]'),
            ].find(
              (el) =>
                el.dataset.anchor === id ||
                el.dataset.anchor === `user-content-${id}`,
            );
            found?.scrollIntoView({ behavior: calm() ? 'auto' : 'smooth' });
          }}
        />
      </div>
      <Zoom picture={zoom} close={() => setZoom(undefined)} />
    </MobilePage>
  );
}
