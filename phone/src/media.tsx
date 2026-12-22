import {
  createContext,
  useContext,
  useEffect,
  useState,
  type ReactNode,
} from 'react';
import { LuImage, LuPlay } from 'react-icons/lu';

import { agentPath, webURL } from './model';
import { type Picture } from './reader';

// Pictures, video and sound in the Chat tab. What a message links to is
// untrusted. The hub sends files in the worktree and on GitHub, and only
// real media. A file on another site loads after a tap: else a link to it
// in a comment could tell that site what the agent knows, just by being on
// your screen.

export const MediaContext = createContext<{
  pane: string;
  zoom: (picture: Picture) => void;
}>({ pane: '', zoom: () => {} });

const attachment =
  /^https:\/\/github\.com\/user-attachments\/assets\/[0-9a-f-]+$/i;
const repoFile =
  /^https:\/\/(?:github\.com\/[\w.-]+\/[\w.-]+\/(?:blob|raw)|raw\.githubusercontent\.com\/[\w.-]+\/[\w.-]+)\/[^?#]+(?:\?raw=true)?$/;
const github = /^https:\/\/[\w-]+\.githubusercontent\.com\//;
const playable = /\.(?:mp4|m4v|mov|webm|mp3|wav)(?:\?[^#]*)?$/i;
const mediaFile = /\.(?:png|jpe?g|gif|webp|mp4|m4v|mov|webm|mp3|wav)$/i;

export const isAttachment = (url: string) => attachment.test(url);

// Whether a Markdown picture can be one: a web link, or a file by its name.
export const isMedia = (src: string) =>
  !!webURL(src) || (mediaFile.test(src) && !/^[a-z][a-z\d+.-]*:/i.test(src));

// A file from the hub, or undefined for one the hub does not fetch.
function hubPath(pane: string, src: string) {
  return !webURL(src) || attachment.test(src) || repoFile.test(src)
    ? `${agentPath(pane)}/media?src=${encodeURIComponent(src)}`
    : undefined;
}

function hostOf(src: string) {
  try {
    return new URL(src).host;
  } catch {
    return '';
  }
}

function Player({ src, type }: { src: string; type: string }) {
  if (type.startsWith('audio/')) {
    // oxlint-disable-next-line jsx-a11y/media-has-caption -- Nobody wrote captions for these.
    return <audio controls src={src} />;
  }
  // oxlint-disable-next-line jsx-a11y/media-has-caption -- Nobody wrote captions for these.
  return <video controls playsInline src={src} />;
}

// What a failed file shows: its name, as a link when it is on the web.
function Missing({ src, alt }: { src: string; alt: string }) {
  const href = webURL(src);
  return (
    <span className="noMedia">
      Can’t show{' '}
      {href ? (
        <a href={href} target="_blank" rel="noopener noreferrer">
          {alt || href}
        </a>
      ) : (
        alt || src
      )}
    </span>
  );
}

function Image({ src, alt, failed }: Picture & { failed: () => void }) {
  const { zoom } = useContext(MediaContext);
  return (
    <button
      className="media"
      aria-label={`View ${alt || 'image'}`}
      onClick={() => zoom({ src, alt })}
    >
      <img
        alt={alt}
        loading="lazy"
        referrerPolicy="no-referrer"
        src={src}
        onError={failed}
      />
    </button>
  );
}

// A file whose kind only the hub knows (an attachment has no extension), or
// one to play. It is fetched whole after a tap: Safari plays a video only
// from a server that sends parts of it, which other machines can not.
function Fetched({
  path,
  src,
  alt,
}: {
  path: string;
  src: string;
  alt: string;
}) {
  const [state, setState] = useState<'idle' | 'loading' | 'failed'>('idle');
  const [file, setFile] = useState<{ url: string; type: string }>();
  useEffect(() => () => URL.revokeObjectURL(file?.url ?? ''), [file]);

  async function load() {
    setState('loading');
    try {
      const r = await fetch(path, { signal: AbortSignal.timeout(120_000) });
      if (!r.ok) {
        throw new Error(r.statusText);
      }
      const blob = await r.blob();
      setFile({ url: URL.createObjectURL(blob), type: blob.type });
    } catch {
      setState('failed');
    }
  }

  if (state === 'failed') {
    return <Missing src={src} alt={alt} />;
  }
  if (!file) {
    return (
      <button
        className="showMedia"
        disabled={state === 'loading'}
        onClick={() => void load()}
      >
        <LuPlay />
        {state === 'loading' ? 'Loading…' : `Show ${alt || 'attachment'}`}
      </button>
    );
  }
  return file.type.startsWith('image/') ? (
    <Image src={file.url} alt={alt} failed={() => setState('failed')} />
  ) : (
    <Player src={file.url} type={file.type} />
  );
}

export function Media({
  src,
  alt = '',
  picture = true,
}: {
  src: string;
  alt?: string;
  // False for a bare link to an attachment: most often a video.
  picture?: boolean;
}): ReactNode {
  const { pane } = useContext(MediaContext);
  const path = hubPath(pane, src);
  // From the hub, or from the web: at once, after a tap, or not at all.
  const [from, setFrom] = useState<'hub' | 'ask' | 'web' | 'none'>(
    path ? 'hub' : github.test(src) ? 'web' : 'ask',
  );
  const plays = playable.test(src);

  if (from === 'hub') {
    if (plays || !picture) {
      return <Fetched path={path!} src={src} alt={alt} />;
    }
    // The hub only gets files of the agent's own repo. Another repo's may
    // be public.
    return (
      <Image
        src={path!}
        alt={alt}
        failed={() => setFrom(repoFile.test(src) ? 'ask' : 'none')}
      />
    );
  }
  if (from === 'ask') {
    return (
      <button className="showMedia" onClick={() => setFrom('web')}>
        {plays ? <LuPlay /> : <LuImage />}
        Show {alt || (plays ? 'video' : 'image')} from {hostOf(src)}
      </button>
    );
  }
  if (from === 'none') {
    return <Missing src={src} alt={alt} />;
  }
  return plays ? (
    <Player src={src} type={/\.(?:mp3|wav)/i.test(src) ? 'audio/' : 'video/'} />
  ) : (
    <Image src={src} alt={alt} failed={() => setFrom('none')} />
  );
}
